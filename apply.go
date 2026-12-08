package apply

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// ExitError carries process exit status.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string {
	if e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

func (e *ExitError) Unwrap() error {
	return e.Err
}

// ExitCode returns process exit status.
func (e *ExitError) ExitCode() int {
	return e.Code
}

func exitErr(code int, format string, args ...any) error {
	return &ExitError{Code: code, Err: fmt.Errorf(format, args...)}
}

func wrapExitErr(code int, err error, format string, args ...any) error {
	prefix := fmt.Sprintf(format, args...)
	return &ExitError{Code: code, Err: fmt.Errorf("%s: %w", prefix, err)}
}

type watchFlagOptions struct {
	shouldWatch           bool
	shouldWatchFG         bool
	shouldStopWatch       bool
	shouldShowWatchStatus bool
	isWatchWorker         bool
	shouldEnsureWatch     bool
}

type applyCLIOptions struct {
	shouldUndo     bool
	shouldRedo     bool
	shouldUseStdin bool
	shouldShowHelp bool
	watch          watchFlagOptions
}

func parseApplyArgs(args []string) (applyCLIOptions, []string, error) {
	var opts applyCLIOptions
	var pos []string
	stopFlags := false

	for _, arg := range args {
		if stopFlags {
			pos = append(pos, arg)
			continue
		}
		if arg == "--" {
			stopFlags = true
			continue
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			pos = append(pos, arg)
			continue
		}
		switch arg {
		case "--undo":
			opts.shouldUndo = true
		case "--redo":
			opts.shouldRedo = true
		case "--stdin":
			opts.shouldUseStdin = true
		case "-w", "--watch":
			opts.watch.shouldWatch = true
		case "--watch-fg":
			opts.watch.shouldWatchFG = true
		case "--watch-stop":
			opts.watch.shouldStopWatch = true
		case "--watch-status":
			opts.watch.shouldShowWatchStatus = true
		case FlagWatchWorker:
			opts.watch.isWatchWorker = true
		case FlagWatchEnsure:
			opts.watch.shouldEnsureWatch = true
		case "-h", "--help":
			opts.shouldShowHelp = true
		default:
			return opts, nil, exitErr(2, "unknown flag: %s", arg)
		}
	}
	return opts, pos, nil
}

func printHelp() {
	fmt.Println("Usage: reta apply [FILE] [options]")
	fmt.Println("Alias: reta a")
	fmt.Println("")
	fmt.Println("Interactive web diff UI for applying AI code modifications.")
	fmt.Println("Reads from FILE, --stdin, or system clipboard when omitted.")
	fmt.Println("")
	fmt.Println("Options:")
	fmt.Println("  -w, --watch          Start background clipboard HUD watcher (requires config hud=on)")
	fmt.Println("      --watch-fg       Run clipboard HUD watcher in the foreground")
	fmt.Println("      --watch-stop     Stop background clipboard HUD watcher")
	fmt.Println("      --watch-status   Show clipboard HUD watcher status and log path")
	fmt.Println("      --undo           Revert files modified by latest apply (Web or HUD)")
	fmt.Println("      --redo           Re-apply files reverted by latest --undo")
	fmt.Println("      --stdin          Read Markdown content from stdin")
	fmt.Println("  -h, --help           Show this help message")
	fmt.Println("")
	fmt.Println("Editor links: reta config editor <code|cursor|zed>")
}

func handleWatchOptions(opts watchFlagOptions, hasNonWatchInput bool, deps Deps) (bool, error) {
	watchCount := 0
	for _, isSet := range []bool{
		opts.shouldWatch, opts.shouldWatchFG, opts.shouldStopWatch,
		opts.shouldShowWatchStatus, opts.isWatchWorker, opts.shouldEnsureWatch,
	} {
		if isSet {
			watchCount++
		}
	}
	if watchCount == 0 {
		return false, nil
	}
	if watchCount > 1 {
		return true, exitErr(2, "cannot combine multiple --watch* flags")
	}
	if hasNonWatchInput {
		return true, exitErr(2, "cannot combine --watch* with --undo, --redo, --stdin, or FILE")
	}
	rtCfg := deps.runtimeConfig()
	if opts.shouldEnsureWatch {
		if rtCfg.HUDEnabled && !IsWatcherRunningWithDeps(deps) {
			if _, _, startErr := StartBackgroundWatchWithDeps(false, deps); startErr != nil {
				fmt.Fprintf(os.Stderr, "Warning: starting background HUD watcher: %v\n", startErr)
			}
		}
		return true, nil
	}
	if opts.shouldShowWatchStatus {
		PrintWatchStatusWithDeps(deps)
		return true, nil
	}
	if opts.shouldStopWatch {
		isStopped, pid, stopErr := StopBackgroundWatchWithDeps(deps)
		if stopErr != nil {
			return true, wrapExitErr(1, stopErr, "stopping watcher")
		}
		if isStopped {
			deps.notifyOK(fmt.Sprintf("Stopped clipboard HUD watcher (PID %d).", pid))
		} else {
			deps.notifyDim("Clipboard HUD watcher is not running.")
		}
		if rtCfg.HUDEnabled {
			deps.notifyDim("Next: reta config hud off   Disable auto-start in new terminals")
		}
		return true, nil
	}
	if !rtCfg.HUDEnabled {
		return true, exitErr(1, "HUD clipboard watcher is disabled (enable with: reta config hud on)")
	}
	if opts.shouldWatchFG || opts.isWatchWorker {
		return true, RunWatchWithDeps(deps)
	}
	pid, isStarted, startErr := StartBackgroundWatchWithDeps(true, deps)
	if startErr != nil {
		return true, wrapExitErr(1, startErr, "starting background watcher")
	}
	if isStarted {
		deps.notifyOK(fmt.Sprintf("Clipboard HUD watcher started in background (PID %d, monitor: %d)", pid, rtCfg.HUDMonitor))
	} else {
		deps.notifyOK(fmt.Sprintf("Clipboard HUD watcher is already running (PID %d).", pid))
	}
	deps.notifyDim("reta apply --watch-status   Check watcher status and log path")
	deps.notifyDim("reta apply --watch-stop     Stop the background watcher")
	return true, nil
}

func readApplyMarkdown(shouldUseStdin bool, pos []string, deps Deps) (string, error) {
	if shouldUseStdin {
		rawBytes, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", wrapExitErr(1, err, "reading stdin")
		}
		return string(rawBytes), nil
	}
	if len(pos) == 1 {
		fileBytes, err := os.ReadFile(pos[0])
		if err != nil {
			return "", wrapExitErr(1, err, "reading %s", pos[0])
		}
		return string(fileBytes), nil
	}
	if len(pos) > 1 {
		return "", exitErr(2, "unexpected argument: %s", pos[1])
	}
	clipText, clipErr := deps.readClipboard()
	if clipErr != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not read clipboard: %v\n", clipErr)
		return "", nil
	}
	return clipText, nil
}

// Run executes apply command.
func Run(args []string) error {
	return RunWithDeps(args, Deps{})
}

// RunWithDeps executes apply command using deps.
func RunWithDeps(args []string, deps Deps) error {
	opts, pos, err := parseApplyArgs(args)
	if err != nil {
		return err
	}
	if opts.shouldShowHelp {
		printHelp()
		return nil
	}

	hasNonWatch := opts.shouldUndo || opts.shouldRedo || opts.shouldUseStdin || len(pos) > 0
	if isHandled, watchErr := handleWatchOptions(opts.watch, hasNonWatch, deps); isHandled {
		return watchErr
	}
	if opts.shouldUndo && opts.shouldRedo {
		return exitErr(2, "cannot combine --undo and --redo")
	}
	if (opts.shouldUndo || opts.shouldRedo) && (opts.shouldUseStdin || len(pos) > 0) {
		return exitErr(2, "cannot combine --undo/--redo with FILE or --stdin")
	}
	if opts.shouldUseStdin && len(pos) > 0 {
		return exitErr(2, "cannot combine --stdin with FILE")
	}

	cwd, err := os.Getwd()
	if err != nil {
		return wrapExitErr(1, err, "resolving working directory")
	}
	root := resolveAbs(cwd)
	if err := deps.requireProjectSigned(root); err != nil {
		return exitErr(1, "%s", err.Error())
	}

	if opts.shouldUndo {
		count, undoErr := UndoLatestWithDeps(root, deps)
		if undoErr != nil {
			var exit *ExitError
			if errors.As(undoErr, &exit) {
				return exit
			}
			return exitErr(1, "%s", undoErr.Error())
		}
		deps.notifyOK(fmt.Sprintf("Restored %d file(s) from latest undo backup", count))
		return nil
	}
	if opts.shouldRedo {
		count, redoErr := RedoLatestWithDeps(root, deps)
		if redoErr != nil {
			return exitErr(1, "%s", redoErr.Error())
		}
		deps.notifyOK(fmt.Sprintf("Re-applied %d file(s) from redo history", count))
		return nil
	}

	markdown, readErr := readApplyMarkdown(opts.shouldUseStdin, pos, deps)
	if readErr != nil {
		return readErr
	}
	deps.notifyOK("Starting interactive patch session...")
	if deps.runtimeConfig().HUDEnabled && !IsWatcherRunningWithDeps(deps) {
		deps.notifyDim("reta apply --watch   Watch clipboard for AI edits in open terminals")
	}
	return StartInteractiveUIWithDeps(root, markdown, deps)
}