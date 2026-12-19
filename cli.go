package apply

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"strings"
)

const (
	hudSettingOn  = "on"
	hudSettingOff = "off"
	exitUsageCode = 2
)

// ExitCoder exposes CLI exit codes.
type ExitCoder interface {
	error
	ExitCode() int
}

type exitError struct {
	code int
	msg  string
	err  error
}

func (e *exitError) Error() string {
	if e.msg != "" {
		return e.msg
	}
	if e.err != nil {
		return e.err.Error()
	}
	return fmt.Sprintf("exit code %d", e.code)
}

func (e *exitError) Unwrap() error {
	return e.err
}

func (e *exitError) ExitCode() int {
	return e.code
}

func cliExit(code int, format string, args ...any) error {
	msg := ""
	if format != "" || len(args) > 0 {
		msg = fmt.Sprintf(format, args...)
	}
	return &exitError{code: code, msg: msg}
}

func cliWrap(code int, err error, format string, args ...any) error {
	msg := ""
	if format != "" || len(args) > 0 {
		msg = fmt.Sprintf(format, args...)
	}
	return &exitError{code: code, msg: msg, err: err}
}

// ExecuteRequest carries subsystem CLI invocation.
type ExecuteRequest struct {
	Subcommand string
	Args       []string
}

// CompletionDirective guides shell completion fallback.
type CompletionDirective int

const (
	// CompletionDirectiveDefault returns explicit candidates only.
	CompletionDirectiveDefault CompletionDirective = iota
	// CompletionDirectiveFallbackFiles appends file completion.
	CompletionDirectiveFallbackFiles
	// CompletionDirectiveFallbackDirs appends directory completion.
	CompletionDirectiveFallbackDirs
	// CompletionDirectiveNoMatches suppresses completion candidates.
	CompletionDirectiveNoMatches
)

// CompletionResult holds shell completion output.
type CompletionResult struct {
	Candidates []string
	Directive  CompletionDirective
}

// DiagnosticStatus classifies doctor check result.
type DiagnosticStatus string

const (
	// DiagnosticOK marks passing health check.
	DiagnosticOK DiagnosticStatus = "ok"
	// DiagnosticWarn marks non-fatal warning.
	DiagnosticWarn DiagnosticStatus = "warn"
	// DiagnosticError marks failing health check.
	DiagnosticError DiagnosticStatus = "error"
	// DiagnosticDim marks informational note.
	DiagnosticDim DiagnosticStatus = "dim"
)

// DoctorContext provides root and home context.
type DoctorContext struct {
	Root    string
	HomeDir func() (string, error)
}

// Diagnostic represents one subsystem check item.
type Diagnostic struct {
	Name    string
	Status  DiagnosticStatus
	Message string
	Details []string
}

type applyCLIOptions struct {
	shouldUndo            bool
	shouldRedo            bool
	shouldUseStdin        bool
	shouldWatch           bool
	shouldWatchFG         bool
	shouldStopWatch       bool
	shouldShowWatchStatus bool
	isWatchWorker         bool
	shouldEnsureWatch     bool
	shouldShowHelp        bool
}

var applyFlagNames = []string{
	"--undo", "--redo", "--stdin", "--watch", "-w",
	"--watch-fg", "--watch-stop", "--watch-status",
	"-h", "--help",
}

func parseApplyArgs(args []string) (applyCLIOptions, []string, error) {
	var opts applyCLIOptions
	boolMap := map[string]*bool{
		"undo":         &opts.shouldUndo,
		"redo":         &opts.shouldRedo,
		"stdin":        &opts.shouldUseStdin,
		"watch":        &opts.shouldWatch,
		"watch-fg":     &opts.shouldWatchFG,
		"watch-stop":   &opts.shouldStopWatch,
		"watch-status": &opts.shouldShowWatchStatus,
		"watch-worker": &opts.isWatchWorker,
		"watch-ensure": &opts.shouldEnsureWatch,
		"help":         &opts.shouldShowHelp,
	}
	shortMap := map[string]string{
		"w": "watch",
		"h": "help",
	}

	var pos []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "--") {
			name := strings.TrimPrefix(arg, "--")
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				flagName := name[:eq]
				if _, ok := boolMap[flagName]; ok {
					return opts, nil, cliExit(exitUsageCode, "flag --%s does not take a value", flagName)
				}
				return opts, nil, cliExit(exitUsageCode, "unknown option: %s", arg)
			}
			target, ok := boolMap[name]
			if !ok {
				return opts, nil, cliExit(exitUsageCode, "unknown option: %s", arg)
			}
			*target = true
			continue
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			short := strings.TrimPrefix(arg, "-")
			canonical, ok := shortMap[short]
			if !ok {
				return opts, nil, cliExit(exitUsageCode, "unknown option: %s", arg)
			}
			*boolMap[canonical] = true
			continue
		}
		pos = append(pos, arg)
	}
	return opts, pos, nil
}

func printApplyHelp(w io.Writer) {
	fmt.Fprintln(w, "Usage: reta apply [FILE] [options]")
	fmt.Fprintln(w, "Alias: reta a")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Interactive web diff UI for applying AI code modifications.")
	fmt.Fprintln(w, "Reads from FILE, --stdin, or system clipboard when omitted.")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Options:")
	fmt.Fprintln(w, "  -w, --watch          Start background clipboard HUD watcher (requires config hud=on)")
	fmt.Fprintln(w, "      --watch-fg       Run clipboard HUD watcher in the foreground")
	fmt.Fprintln(w, "      --watch-stop     Stop background clipboard HUD watcher")
	fmt.Fprintln(w, "      --watch-status   Show clipboard HUD watcher status and log path")
	fmt.Fprintln(w, "      --undo           Revert files modified by latest apply (Web or HUD)")
	fmt.Fprintln(w, "      --redo           Re-apply files reverted by latest --undo")
	fmt.Fprintln(w, "      --stdin          Read Markdown content from stdin")
	fmt.Fprintln(w, "  -h, --help           Show this help message")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Editor links: reta config editor <code|cursor|zed>")
}

func handleWatchCLI(opts applyCLIOptions, hasNonWatchInput bool, deps Deps) (bool, error) {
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
		return true, cliExit(exitUsageCode, "cannot combine multiple --watch* flags")
	}
	if hasNonWatchInput {
		return true, cliExit(exitUsageCode, "cannot combine --watch* with --undo, --redo, --stdin, or FILE")
	}

	rtCfg := deps.runtimeConfig()
	if opts.shouldEnsureWatch {
		if rtCfg.HUDEnabled && !IsWatcherRunningWithDeps(deps) {
			if _, _, startErr := StartBackgroundWatchWithDeps(false, deps); startErr != nil {
				deps.notifyWarn(fmt.Sprintf("starting background HUD watcher: %v", startErr))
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
			return true, cliWrap(1, stopErr, "stopping watcher")
		}
		if isStopped {
			deps.notifyOK(fmt.Sprintf("Stopped clipboard HUD watcher (PID %d).", pid))
		} else {
			deps.notifyDim("Clipboard HUD watcher is not running.")
		}
		if rtCfg.HUDEnabled {
			deps.nextSteps([]string{"reta config hud off   Disable auto-start in new terminals"})
		}
		return true, nil
	}
	if !rtCfg.HUDEnabled {
		return true, cliExit(1, "HUD clipboard watcher is disabled (enable with: reta config hud on)")
	}
	if opts.shouldWatchFG || opts.isWatchWorker {
		return true, RunWatchWithDeps(deps)
	}
	pid, isStarted, startErr := StartBackgroundWatchWithDeps(true, deps)
	if startErr != nil {
		return true, cliWrap(1, startErr, "starting background watcher")
	}
	if isStarted {
		deps.notifyOK(fmt.Sprintf("Clipboard HUD watcher started in background (PID %d, monitor: %d)", pid, rtCfg.HUDMonitor))
	} else {
		deps.notifyOK(fmt.Sprintf("Clipboard HUD watcher is already running (PID %d).", pid))
	}
	deps.nextSteps([]string{
		"reta apply --watch-status   Check watcher status and log path",
		"reta apply --watch-stop     Stop the background watcher",
	})
	return true, nil
}

func readApplyMarkdownInput(shouldUseStdin bool, pos []string, deps Deps) (string, error) {
	if shouldUseStdin {
		rawBytes, err := io.ReadAll(deps.stdin())
		if err != nil {
			return "", cliWrap(1, err, "reading stdin")
		}
		return string(rawBytes), nil
	}
	if len(pos) == 1 {
		fileBytes, err := os.ReadFile(pos[0])
		if err != nil {
			return "", cliWrap(1, err, "reading %s", pos[0])
		}
		return string(fileBytes), nil
	}
	if len(pos) > 1 {
		return "", cliExit(exitUsageCode, "unexpected argument: %s", pos[1])
	}
	clipText, clipErr := deps.readClipboard()
	if clipErr != nil {
		deps.notifyWarn(fmt.Sprintf("could not read clipboard: %v", clipErr))
		return "", nil
	}
	return clipText, nil
}

// Execute runs the apply CLI command.
func Execute(req ExecuteRequest, deps Deps) error {
	opts, pos, err := parseApplyArgs(req.Args)
	if err != nil {
		return err
	}
	if opts.shouldShowHelp {
		printApplyHelp(deps.stdout())
		return nil
	}

	hasNonWatch := opts.shouldUndo || opts.shouldRedo || opts.shouldUseStdin || len(pos) > 0
	if isHandled, watchErr := handleWatchCLI(opts, hasNonWatch, deps); isHandled {
		return watchErr
	}
	if opts.shouldUndo && opts.shouldRedo {
		return cliExit(exitUsageCode, "cannot combine --undo and --redo")
	}
	if (opts.shouldUndo || opts.shouldRedo) && (opts.shouldUseStdin || len(pos) > 0) {
		return cliExit(exitUsageCode, "cannot combine --undo/--redo with FILE or --stdin")
	}
	if opts.shouldUseStdin && len(pos) > 0 {
		return cliExit(exitUsageCode, "cannot combine --stdin with FILE")
	}

	cwd, err := os.Getwd()
	if err != nil {
		return cliWrap(1, err, "resolving working directory")
	}
	root := resolveAbs(cwd)
	if err := deps.requireProjectSigned(root); err != nil {
		return cliExit(1, "%s", err.Error())
	}

	if opts.shouldUndo {
		count, undoErr := UndoLatestWithDeps(root, deps)
		if undoErr != nil {
			return cliExit(1, "%s", undoErr.Error())
		}
		deps.notifyOK(fmt.Sprintf("Restored %d file(s) from latest undo backup", count))
		return nil
	}
	if opts.shouldRedo {
		count, redoErr := RedoLatestWithDeps(root, deps)
		if redoErr != nil {
			return cliExit(1, "%s", redoErr.Error())
		}
		deps.notifyOK(fmt.Sprintf("Re-applied %d file(s) from redo history", count))
		return nil
	}

	markdown, readErr := readApplyMarkdownInput(opts.shouldUseStdin, pos, deps)
	if readErr != nil {
		return readErr
	}
	deps.notifyOK("Starting interactive patch session...")
	if deps.runtimeConfig().HUDEnabled && !IsWatcherRunningWithDeps(deps) {
		deps.nextSteps([]string{"reta apply --watch   Watch clipboard for AI edits in open terminals"})
	}
	return StartInteractiveUIWithDeps(root, markdown, deps)
}

// Run executes apply CLI with default deps.
func Run(args []string) error {
	return RunWithDeps(args, Deps{})
}

// RunWithDeps executes apply CLI with injected deps.
func RunWithDeps(args []string, deps Deps) error {
	return Execute(ExecuteRequest{Subcommand: "apply", Args: args}, deps)
}

// ShouldSkipTemplateNotice reports flags skipping template warnings.
func ShouldSkipTemplateNotice(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--help" || arg == "-h" || arg == FlagWatchWorker || arg == FlagWatchEnsure {
			return true
		}
	}
	return false
}

// RestartArgs returns CLI arguments for restarting HUD watcher.
func RestartArgs() []string {
	return []string{"apply", "--watch"}
}

// SetHUDWithDeps applies persistent HUD setting changes.
func SetHUDWithDeps(val string, deps Deps) {
	switch val {
	case hudSettingOn:
		pid, isStarted, err := StartBackgroundWatchWithDeps(true, deps)
		if err != nil {
			deps.notifyWarn(fmt.Sprintf("could not start background HUD watcher: %v", err))
			return
		}
		if isStarted {
			deps.notifyOK(fmt.Sprintf("Clipboard HUD watcher started in background (PID %d)", pid))
		} else {
			deps.notifyOK(fmt.Sprintf("Clipboard HUD watcher is running (PID %d)", pid))
		}
	case hudSettingOff:
		isStopped, pid, err := StopBackgroundWatchWithDeps(deps)
		if err != nil {
			deps.notifyWarn(fmt.Sprintf("could not stop HUD watcher: %v", err))
			return
		}
		if isStopped {
			deps.notifyOK(fmt.Sprintf("Stopped clipboard HUD watcher (PID %d)", pid))
		}
	}
}

// Complete resolves shell completion candidates for apply.
func Complete(_ context.Context, words []string, _ int) CompletionResult {
	for i, w := range words {
		if i == len(words)-1 {
			break
		}
		switch w {
		case "--undo", "--redo", "--watch", "-w", "--watch-fg", "--watch-stop", "--watch-status", "--stdin":
			return CompletionResult{
				Candidates: []string{"-h", "--help"},
				Directive:  CompletionDirectiveDefault,
			}
		}
	}
	return CompletionResult{
		Candidates: append([]string(nil), applyFlagNames...),
		Directive:  CompletionDirectiveFallbackFiles,
	}
}

func probeLoopbackListen() error {
	ln, err := net.Listen("tcp", loopbackBindAddr)
	if err != nil {
		return err
	}
	return ln.Close()
}

func diagnoseHUDBrowser(browserMode string) Diagnostic {
	switch browserMode {
	case HUDBrowserDefault:
		return Diagnostic{Name: "hud_browser", Status: DiagnosticOK, Message: "HUD browser mode set to system default (reta apply)"}
	case HUDBrowserChrome:
		if bin := findChromiumBrowser(); bin != "" {
			return Diagnostic{Name: "hud_browser", Status: DiagnosticOK, Message: fmt.Sprintf("Chromium HUD browser available (%s)", bin)}
		}
		return Diagnostic{Name: "hud_browser", Status: DiagnosticWarn, Message: "hud-browser=chrome configured, but no Chromium browser found (falls back to default)"}
	case HUDBrowserFirefox:
		if bin := findFirefoxBrowser(); bin != "" {
			return Diagnostic{Name: "hud_browser", Status: DiagnosticOK, Message: fmt.Sprintf("Firefox HUD browser available (%s)", bin)}
		}
		return Diagnostic{Name: "hud_browser", Status: DiagnosticWarn, Message: "hud-browser=firefox configured, but Firefox not found (falls back to default)"}
	case HUDBrowserSafari:
		if runtime.GOOS == "darwin" {
			return Diagnostic{Name: "hud_browser", Status: DiagnosticOK, Message: "Safari HUD mode available (reta apply)"}
		}
		return Diagnostic{Name: "hud_browser", Status: DiagnosticWarn, Message: "hud-browser=safari is only supported on macOS (falls back to default)"}
	default:
		if bin := findChromiumBrowser(); bin != "" {
			return Diagnostic{Name: "hud_browser", Status: DiagnosticOK, Message: fmt.Sprintf("HUD app browser available (%s)", bin)}
		}
		if runtime.GOOS == "darwin" {
			return Diagnostic{Name: "hud_browser", Status: DiagnosticOK, Message: "HUD browser available via Safari (reta apply)"}
		}
		if bin := findFirefoxBrowser(); bin != "" {
			return Diagnostic{Name: "hud_browser", Status: DiagnosticOK, Message: fmt.Sprintf("HUD browser available (%s)", bin)}
		}
		return Diagnostic{Name: "hud_browser", Status: DiagnosticWarn, Message: "no dedicated HUD app browser found; falling back to system default browser"}
	}
}

// Diagnose runs apply subsystem health checks.
func Diagnose(_ context.Context, _ DoctorContext, deps Deps) []Diagnostic {
	var diags []Diagnostic

	if err := probeLoopbackListen(); err != nil {
		diags = append(diags, Diagnostic{
			Name:    "web_ui",
			Status:  DiagnosticWarn,
			Message: fmt.Sprintf("Web UI loopback bind unavailable (%v)", err),
		})
	} else {
		diags = append(diags, Diagnostic{
			Name:    "web_ui",
			Status:  DiagnosticOK,
			Message: "Web UI loopback port binding available (reta apply)",
		})
	}

	rtCfg := deps.runtimeConfig()
	diags = append(diags, diagnoseHUDBrowser(rtCfg.HUDBrowser))

	if deps.CheckClipboard != nil {
		if tool, ok := deps.CheckClipboard(); ok {
			diags = append(diags, Diagnostic{
				Name:    "clipboard",
				Status:  DiagnosticOK,
				Message: fmt.Sprintf("clipboard available for reta apply (%s)", tool),
			})
		} else {
			diags = append(diags, Diagnostic{
				Name:    "clipboard",
				Status:  DiagnosticWarn,
				Message: "clipboard tool unavailable for reta apply (use FILE or --stdin)",
			})
		}
	}

	st := GetWatchStatusWithDeps(deps)
	if st.IsRunning {
		diags = append(diags, Diagnostic{
			Name:    "hud_watcher",
			Status:  DiagnosticOK,
			Message: fmt.Sprintf("clipboard HUD watcher running (PID %d)", st.PID),
		})
	} else if st.HUDEnabled {
		diags = append(diags, Diagnostic{
			Name:    "hud_watcher",
			Status:  DiagnosticDim,
			Message: "clipboard HUD watcher enabled (idle; run 'reta apply --watch' to start)",
		})
	}
	return diags
}

// IsExitCode reports matching ExitCoder status.
func IsExitCode(err error, code int) bool {
	var ec ExitCoder
	return errors.As(err, &ec) && ec.ExitCode() == code
}
