package apply

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	editorStatusTimeout = 2 * time.Second
	editorExecTimeout   = 5 * time.Second
	editorCode          = "code"
	editorCodeInsiders  = "code-insiders"
	editorCursor        = "cursor"
	editorZed           = "zed"
	editorZeditor       = "zeditor"
)

type workspaceState int

const (
	stateUnknown workspaceState = iota
	stateNotRunning
	stateProjectNotOpen
	stateProjectOpen
)

type editorGotoRequest struct {
	editorBin string
	editor    string
	absPath   string
	line      int
	winCount  int
}

type openEditorOutcome struct {
	OK      bool   `json:"ok"`
	Warning string `json:"warning,omitempty"`
	Message string `json:"message,omitempty"`
}

type vscodeStorage struct {
	WindowsState struct {
		OpenedWindows []struct {
			Folder    string `json:"folder"`
			FolderURI struct {
				FSPath string `json:"fsPath"`
				Path   string `json:"path"`
			} `json:"folderUri"`
			WorkspaceIdentifier struct {
				ConfigPath string `json:"configPath"`
			} `json:"workspaceIdentifier"`
		} `json:"openedWindows"`
	} `json:"windowsState"`
}

func openFileInEditor(root, rawPath string, line int) (openEditorOutcome, error) {
	return openFileInEditorWithDeps(Deps{}, root, rawPath, line)
}

func openFileInEditorWithDeps(deps Deps, root, rawPath string, line int) (openEditorOutcome, error) {
	resolvedRoot := resolveAbs(root)
	cleanInput := filepath.Clean(strings.TrimSpace(rawPath))
	if cleanInput == "" || cleanInput == "." {
		return openEditorOutcome{Warning: "Target file path is empty."}, nil
	}
	if !filepath.IsAbs(cleanInput) {
		cleanInput = filepath.Join(resolvedRoot, cleanInput)
	}

	resolvedTarget, err := resolveExistingAncestor(cleanInput)
	if err != nil {
		return openEditorOutcome{}, fmt.Errorf("resolving path: %w", err)
	}
	if !isWithinDir(resolvedRoot, resolvedTarget, true) {
		return openEditorOutcome{}, fmt.Errorf("path escapes project root")
	}

	rel, relErr := filepath.Rel(resolvedRoot, resolvedTarget)
	if relErr != nil {
		return openEditorOutcome{}, fmt.Errorf("computing relative path for %s: %w", resolvedTarget, relErr)
	}
	relPosix := filepath.ToSlash(rel)
	if _, statErr := os.Stat(resolvedTarget); statErr != nil {
		return openEditorOutcome{
			Warning: fmt.Sprintf("File does not exist on disk yet: %s", relPosix),
		}, nil
	}

	if line < 1 {
		line = 1
	}

	editor := strings.TrimSpace(deps.editorName())
	if editor == "" {
		editor = DefaultEditor
	}
	editorBin, lookErr := exec.LookPath(editor)
	if lookErr != nil {
		return openEditorOutcome{
			Warning: fmt.Sprintf("Editor CLI '%s' was not found on PATH.", editor),
		}, nil
	}

	displayName := editorDisplayName(editor)
	if !isEditorRunning(editor) {
		return openEditorOutcome{
			Warning: fmt.Sprintf("%s is not running. Open '%s' in %s first.", displayName, filepath.Base(resolvedRoot), displayName),
		}, nil
	}

	winCount := 0
	if isVSCodeLike(editor) {
		wsState, count := checkVSCodeWorkspace(editorBin, editor, resolvedRoot)
		winCount = count
		switch wsState {
		case stateNotRunning:
			return openEditorOutcome{
				Warning: fmt.Sprintf("%s is not running. Open '%s' in %s first.", displayName, filepath.Base(resolvedRoot), displayName),
			}, nil
		case stateProjectNotOpen:
			return openEditorOutcome{
				Warning: fmt.Sprintf("Project '%s' is not open in %s. Open the project folder first.", filepath.Base(resolvedRoot), displayName),
			}, nil
		}
	}

	gotoReq := editorGotoRequest{
		editorBin: editorBin,
		editor:    editor,
		absPath:   resolvedTarget,
		line:      line,
		winCount:  winCount,
	}
	if runErr := runEditorGoto(gotoReq); runErr != nil {
		return openEditorOutcome{}, fmt.Errorf("opening %s in %s: %w", relPosix, displayName, runErr)
	}
	return openEditorOutcome{
		OK:      true,
		Message: fmt.Sprintf("Moved cursor to %s:%d in %s.", relPosix, line, displayName),
	}, nil
}

func runEditorGoto(req editorGotoRequest) error {
	ctx, cancel := context.WithTimeout(context.Background(), editorExecTimeout)
	defer cancel()

	target := fmt.Sprintf("%s:%d", req.absPath, req.line)
	base := strings.ToLower(filepath.Base(req.editor))

	var args []string
	switch {
	case isVSCodeLike(base):
		if req.winCount == 1 {
			args = []string{"--reuse-window", "--goto", target}
		} else {
			args = []string{"--goto", target}
		}
	case base == editorZed || base == editorZeditor:
		args = []string{"-e", target}
	default:
		args = []string{req.absPath}
	}

	cmd := exec.CommandContext(ctx, req.editorBin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return fmt.Errorf("%w (%s)", err, msg)
		}
		return err
	}
	return nil
}

func editorDisplayName(editor string) string {
	switch strings.ToLower(filepath.Base(editor)) {
	case editorCode, editorCodeInsiders:
		return "VS Code"
	case editorCursor:
		return "Cursor"
	case editorZed, editorZeditor:
		return "Zed"
	default:
		return editor
	}
}

func isVSCodeLike(editor string) bool {
	switch strings.ToLower(filepath.Base(editor)) {
	case editorCode, editorCodeInsiders, editorCursor:
		return true
	default:
		return false
	}
}

func isEditorRunning(editor string) bool {
	base := strings.ToLower(filepath.Base(editor))
	switch runtime.GOOS {
	case "linux":
		return isLinuxProcessRunning(base)
	case "darwin":
		pattern := base
		switch base {
		case editorCode, editorCodeInsiders:
			pattern = "Visual Studio Code"
		case editorCursor:
			pattern = "Cursor"
		case editorZed, editorZeditor:
			pattern = "Zed"
		}
		return exec.Command("pgrep", "-if", pattern).Run() == nil
	case "windows":
		exeName := base + ".exe"
		switch base {
		case editorCode, editorCodeInsiders:
			exeName = "Code.exe"
		case editorCursor:
			exeName = "Cursor.exe"
		case editorZed, editorZeditor:
			exeName = "zed.exe"
		}
		out, err := exec.Command("tasklist", "/FI", "IMAGENAME eq "+exeName, "/FO", "CSV", "/NH").Output()
		return err == nil && strings.Contains(strings.ToLower(string(out)), strings.ToLower(exeName))
	default:
		return true
	}
}

func isLinuxProcessRunning(base string) bool {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return true
	}
	selfPID := os.Getpid()
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, convErr := strconv.Atoi(entry.Name())
		if convErr != nil || pid == selfPID {
			continue
		}
		commBytes, commErr := os.ReadFile(filepath.Join("/proc", entry.Name(), "comm"))
		if commErr != nil {
			continue
		}
		comm := strings.ToLower(strings.TrimSpace(string(commBytes)))
		cmdline := ""
		if cmdBytes, cmdErr := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline")); cmdErr == nil {
			cmdline = strings.ToLower(string(bytes.ReplaceAll(cmdBytes, []byte{0}, []byte{' '})))
		}

		if matchesLinuxEditor(base, comm, cmdline) {
			return true
		}
	}
	return false
}

func matchesLinuxEditor(base, comm, cmdline string) bool {
	if comm == base {
		return true
	}
	switch base {
	case editorCode, editorCodeInsiders:
		return comm == editorCode || comm == editorCodeInsiders ||
			strings.Contains(cmdline, "/share/code/") || strings.Contains(cmdline, "vscode")
	case editorCursor:
		return strings.Contains(cmdline, "/cursor/") || strings.Contains(cmdline, "cursor.appimage")
	case editorZed, editorZeditor:
		return comm == editorZed || comm == "zed-editor" || strings.Contains(cmdline, "/zed")
	default:
		return false
	}
}

func checkVSCodeWorkspace(editorBin, editor, resolvedRoot string) (workspaceState, int) {
	ctx, cancel := context.WithTimeout(context.Background(), editorStatusTimeout)
	defer cancel()

	out, _ := exec.CommandContext(ctx, editorBin, "--status").CombinedOutput()
	statusText := string(out)
	if strings.Contains(strings.ToLower(statusText), "is not running") {
		return stateNotRunning, 0
	}

	rootBase := strings.ToLower(filepath.Base(resolvedRoot))
	var windowLines []string
	isStatusMatched := false
	for _, rawLine := range strings.Split(statusText, "\n") {
		if strings.Contains(rawLine, "Window (") {
			windowLines = append(windowLines, rawLine)
			if rootBase != "" && strings.Contains(strings.ToLower(rawLine), rootBase) {
				isStatusMatched = true
			}
		}
	}

	isStorageMatched, storageCount := hasStorageOpenedFolder(editor, resolvedRoot)
	if isStatusMatched || isStorageMatched {
		return stateProjectOpen, len(windowLines)
	}
	if len(windowLines) > 0 || storageCount > 0 {
		return stateProjectNotOpen, len(windowLines)
	}
	return stateUnknown, len(windowLines)
}

func hasStorageOpenedFolder(editor, resolvedRoot string) (isMatched bool, count int) {
	cfgPath := vscodeStoragePath(editor)
	if cfgPath == "" {
		return false, 0
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return false, 0
	}
	var st vscodeStorage
	if err := json.Unmarshal(raw, &st); err != nil {
		return false, 0
	}

	opened := st.WindowsState.OpenedWindows
	for _, win := range opened {
		candidates := []string{win.Folder, win.FolderURI.FSPath, win.FolderURI.Path, win.WorkspaceIdentifier.ConfigPath}
		for _, cand := range candidates {
			if cand == "" {
				continue
			}
			folderPath := decodeVSCodePath(cand)
			if folderPath == "" {
				continue
			}
			folderAbs := resolveAbs(folderPath)
			if isWithinDir(folderAbs, resolvedRoot, true) {
				return true, len(opened)
			}
		}
	}
	return false, len(opened)
}

func openVSCodeWorkspaceDirs() []string {
	var dirs []string
	for _, ed := range []string{editorCode, editorCodeInsiders, editorCursor} {
		cfgPath := vscodeStoragePath(ed)
		if cfgPath == "" {
			continue
		}
		raw, err := os.ReadFile(cfgPath)
		if err != nil {
			continue
		}
		var st vscodeStorage
		if err := json.Unmarshal(raw, &st); err != nil {
			continue
		}
		for _, win := range st.WindowsState.OpenedWindows {
			for _, cand := range []string{win.Folder, win.FolderURI.FSPath, win.FolderURI.Path} {
				if cand == "" {
					continue
				}
				if decoded := decodeVSCodePath(cand); decoded != "" {
					dirs = append(dirs, resolveAbs(decoded))
					break
				}
			}
		}
	}
	return dirs
}

func vscodeStoragePath(editor string) string {
	appFolder := "Code"
	base := strings.ToLower(filepath.Base(editor))
	if base == editorCursor {
		appFolder = "Cursor"
	} else if base == editorCodeInsiders {
		appFolder = "Code - Insiders"
	}

	home, err := homeDir()
	if err != nil {
		return ""
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", appFolder, "User", "globalStorage", "storage.json")
	case "windows":
		appData := os.Getenv("APPDATA")
		if appData == "" {
			return ""
		}
		return filepath.Join(appData, appFolder, "User", "globalStorage", "storage.json")
	default:
		cfgDir, cfgErr := os.UserConfigDir()
		if cfgErr != nil || cfgDir == "" {
			cfgDir = filepath.Join(home, ".config")
		}
		return filepath.Join(cfgDir, appFolder, "User", "globalStorage", "storage.json")
	}
}

func decodeVSCodePath(raw string) string {
	if strings.HasPrefix(raw, "file://") {
		u, err := url.Parse(raw)
		if err != nil {
			return ""
		}
		p := u.Path
		// Strip leading Windows drive slash.
		if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:]
		}
		return filepath.FromSlash(p)
	}
	return filepath.Clean(raw)
}
