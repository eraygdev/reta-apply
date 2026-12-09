package apply

import (
	"bytes"
	"context"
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

type editorRuntime struct {
	statFile         func(string) error
	lookPath         func(string) (string, error)
	isRunning        func(string) bool
	checkVSWorkspace func(editorBin, editor, resolvedRoot string) (workspaceState, int)
	runGoto          func(editorGotoRequest) error
}

func (rt editorRuntime) withDefaults() editorRuntime {
	if rt.statFile == nil {
		rt.statFile = func(path string) error {
			_, err := os.Stat(path)
			return err
		}
	}
	if rt.lookPath == nil {
		rt.lookPath = exec.LookPath
	}
	if rt.isRunning == nil {
		rt.isRunning = isEditorRunning
	}
	if rt.checkVSWorkspace == nil {
		rt.checkVSWorkspace = checkVSCodeWorkspace
	}
	if rt.runGoto == nil {
		rt.runGoto = runEditorGoto
	}
	return rt
}

type openEditorOutcome struct {
	OK      bool   `json:"ok"`
	Warning string `json:"warning,omitempty"`
	Message string `json:"message,omitempty"`
}

type vscodeOpenedWindow struct {
	Folder    string `json:"folder"`
	FolderURI struct {
		FSPath string `json:"fsPath"`
		Path   string `json:"path"`
	} `json:"folderUri"`
	WorkspaceIdentifier struct {
		ConfigPath string `json:"configPath"`
	} `json:"workspaceIdentifier"`
}

type vscodeStorage struct {
	WindowsState struct {
		OpenedWindows []vscodeOpenedWindow `json:"openedWindows"`
	} `json:"windowsState"`
}

func editorNotRunningOutcome(displayName, root string) openEditorOutcome {
	return openEditorOutcome{
		Warning: fmt.Sprintf("%s is not running. Open '%s' in %s first.", displayName, filepath.Base(root), displayName),
	}
}

func openFileInEditor(root, rawPath string, line int) (openEditorOutcome, error) {
	return openFileInEditorWithDeps(Deps{}, root, rawPath, line)
}

func openFileInEditorWithDeps(deps Deps, root, rawPath string, line int) (openEditorOutcome, error) {
	return openFileInEditorWithRuntime(deps, editorRuntime{}, root, rawPath, line)
}

func openFileInEditorWithRuntime(deps Deps, rt editorRuntime, root, rawPath string, line int) (openEditorOutcome, error) {
	rt = rt.withDefaults()
	resolvedRoot, resolvedTarget, relPosix, warnOut, err := validateEditorTarget(rt, root, rawPath)
	if err != nil {
		return openEditorOutcome{}, err
	}
	if warnOut != nil {
		return *warnOut, nil
	}

	editor, editorBin, cliWarn := resolveEditorCommand(deps, rt)
	if cliWarn != nil {
		return *cliWarn, nil
	}

	displayName := editorDisplayName(editor)
	if !rt.isRunning(editor) {
		return editorNotRunningOutcome(displayName, resolvedRoot), nil
	}

	winCount, wsWarn := resolveVSCodeOpenCount(rt, editorBin, editor, displayName, resolvedRoot)
	if wsWarn != nil {
		return *wsWarn, nil
	}

	if line < 1 {
		line = 1
	}
	gotoReq := editorGotoRequest{
		editorBin: editorBin,
		editor:    editor,
		absPath:   resolvedTarget,
		line:      line,
		winCount:  winCount,
	}
	if runErr := rt.runGoto(gotoReq); runErr != nil {
		return openEditorOutcome{}, fmt.Errorf("opening %s in %s: %w", relPosix, displayName, runErr)
	}
	return openEditorOutcome{
		OK:      true,
		Message: fmt.Sprintf("Moved cursor to %s:%d in %s.", relPosix, line, displayName),
	}, nil
}

func validateEditorTarget(rt editorRuntime, root, rawPath string) (resolvedRoot, resolvedTarget, relPosix string, warnOut *openEditorOutcome, err error) {
	cleanInput := filepath.Clean(strings.TrimSpace(rawPath))
	if cleanInput == "." {
		return "", "", "", &openEditorOutcome{Warning: "Target file path is empty."}, nil
	}
	resolvedRoot, resolvedTarget, relPosix, err = resolvePathWithinRoot(pathCheckRequest{
		root:             root,
		rawPath:          cleanInput,
		shouldAllowAbs:   true,
		shouldAllowEqual: true,
	})
	if err != nil {
		return "", "", "", nil, err
	}
	if statErr := rt.statFile(resolvedTarget); statErr != nil {
		return "", "", "", &openEditorOutcome{
			Warning: fmt.Sprintf("File does not exist on disk yet: %s", relPosix),
		}, nil
	}
	return resolvedRoot, resolvedTarget, relPosix, nil, nil
}

func resolveEditorCommand(deps Deps, rt editorRuntime) (editor, editorBin string, warnOut *openEditorOutcome) {
	editor = strings.TrimSpace(deps.editorName())
	if editor == "" {
		editor = DefaultEditor
	}
	editorBin, lookErr := rt.lookPath(editor)
	if lookErr != nil {
		return "", "", &openEditorOutcome{
			Warning: fmt.Sprintf("Editor CLI '%s' was not found on PATH.", editor),
		}
	}
	return editor, editorBin, nil
}

func resolveVSCodeOpenCount(rt editorRuntime, editorBin, editor, displayName, resolvedRoot string) (int, *openEditorOutcome) {
	if !isVSCodeLike(editor) {
		return 0, nil
	}
	wsState, count := rt.checkVSWorkspace(editorBin, editor, resolvedRoot)
	switch wsState {
	case stateNotRunning:
		out := editorNotRunningOutcome(displayName, resolvedRoot)
		return 0, &out
	case stateProjectNotOpen:
		return 0, &openEditorOutcome{
			Warning: fmt.Sprintf("Project '%s' is not open in %s. Open the project folder first.", filepath.Base(resolvedRoot), displayName),
		}
	default:
		return count, nil
	}
}

func buildEditorGotoArgs(editor, absPath string, line, winCount int) []string {
	target := fmt.Sprintf("%s:%d", absPath, line)
	base := strings.ToLower(filepath.Base(editor))
	switch {
	case isVSCodeLike(base):
		if winCount == 1 {
			return []string{"--reuse-window", "--goto", target}
		}
		return []string{"--goto", target}
	case base == editorZed || base == editorZeditor:
		return []string{"-e", target}
	default:
		return []string{absPath}
	}
}

func runEditorGoto(req editorGotoRequest) error {
	ctx, cancel := context.WithTimeout(context.Background(), editorExecTimeout)
	defer cancel()

	args := buildEditorGotoArgs(req.editor, req.absPath, req.line, req.winCount)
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
	case DefaultEditor, editorCodeInsiders:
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
	case DefaultEditor, editorCodeInsiders, editorCursor:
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
		var pattern string
		switch base {
		case DefaultEditor:
			pattern = "/Visual Studio Code.app/"
		case editorCodeInsiders:
			pattern = "/Visual Studio Code - Insiders.app/"
		case editorCursor:
			pattern = "/Cursor.app/"
		case editorZed, editorZeditor:
			pattern = "/Zed.app/"
		default:
			return exec.Command("pgrep", "-ix", base).Run() == nil
		}
		return exec.Command("pgrep", "-f", pattern).Run() == nil
	case "windows":
		exeName := base + ".exe"
		switch base {
		case DefaultEditor, editorCodeInsiders:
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
		if matchesLinuxEditor(base, comm, "") {
			return true
		}
		if !editorNeedsCmdlineCheck(base) {
			continue
		}
		if cmdBytes, cmdErr := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline")); cmdErr == nil {
			cmdline := strings.ToLower(string(bytes.ReplaceAll(cmdBytes, []byte{0}, []byte{' '})))
			if matchesLinuxEditor(base, comm, cmdline) {
				return true
			}
		}
	}
	return false
}

func editorNeedsCmdlineCheck(base string) bool {
	switch base {
	case DefaultEditor, editorCodeInsiders, editorCursor, editorZed, editorZeditor:
		return true
	default:
		return false
	}
}

func matchesLinuxEditor(base, comm, cmdline string) bool {
	if comm == base {
		return true
	}
	switch base {
	case DefaultEditor, editorCodeInsiders:
		return comm == DefaultEditor || comm == editorCodeInsiders ||
			strings.Contains(cmdline, "/share/code/") || strings.Contains(cmdline, "vscode")
	case editorCursor:
		return strings.Contains(cmdline, "/cursor/") || strings.Contains(cmdline, "cursor.appimage")
	case editorZed, editorZeditor:
		return comm == editorZed || comm == "zed-editor" || strings.Contains(cmdline, "/zed")
	default:
		return false
	}
}

func parseVSCodeStatusOutput(statusText, rootBase string) (isNotRunning, isStatusMatched bool, windowCount int) {
	if strings.Contains(strings.ToLower(statusText), "is not running") {
		return true, false, 0
	}
	for _, rawLine := range strings.Split(statusText, "\n") {
		if !strings.Contains(rawLine, "Window (") {
			continue
		}
		windowCount++
		if rootBase != "" && matchesVSCodeWindowTitle(rawLine, rootBase) {
			isStatusMatched = true
		}
	}
	return false, isStatusMatched, windowCount
}

func classifyVSCodeWorkspace(isStatusMatched, isStorageMatched bool, windowCount, storageCount int) workspaceState {
	if isStatusMatched || isStorageMatched {
		return stateProjectOpen
	}
	if windowCount > 0 || storageCount > 0 {
		return stateProjectNotOpen
	}
	return stateUnknown
}

func checkVSCodeWorkspace(editorBin, editor, resolvedRoot string) (workspaceState, int) {
	ctx, cancel := context.WithTimeout(context.Background(), editorStatusTimeout)
	defer cancel()

	out, _ := exec.CommandContext(ctx, editorBin, "--status").CombinedOutput()
	rootBase := strings.ToLower(filepath.Base(resolvedRoot))
	isNotRunning, isStatusMatched, windowCount := parseVSCodeStatusOutput(string(out), rootBase)
	if isNotRunning {
		return stateNotRunning, 0
	}

	isStorageMatched, storageCount := hasStorageOpenedFolder(editor, resolvedRoot)
	return classifyVSCodeWorkspace(isStatusMatched, isStorageMatched, windowCount, storageCount), windowCount
}

func matchesVSCodeWindowTitle(rawLine, rootBase string) bool {
	idx := strings.Index(rawLine, "Window (")
	if idx < 0 {
		return false
	}
	title := strings.TrimSpace(rawLine[idx+len("Window ("):])
	title = strings.TrimSuffix(title, ")")
	for _, part := range strings.Split(title, " - ") {
		clean := strings.ToLower(strings.TrimSpace(part))
		clean = strings.TrimSuffix(clean, " (workspace)")
		if clean == rootBase {
			return true
		}
	}
	return false
}

func readVSCodeStorage(editor string) (vscodeStorage, bool) {
	cfgPath := vscodeStoragePath(editor)
	if cfgPath == "" {
		return vscodeStorage{}, false
	}
	var st vscodeStorage
	ok, err := readJSONFile(cfgPath, &st)
	return st, err == nil && ok
}

func openedWindowFolders(win vscodeOpenedWindow, includeConfig bool) []string {
	candidates := []string{win.Folder, win.FolderURI.FSPath, win.FolderURI.Path}
	if includeConfig {
		candidates = append(candidates, win.WorkspaceIdentifier.ConfigPath)
	}
	var folders []string
	for _, cand := range candidates {
		if cand == "" {
			continue
		}
		if decoded := decodeVSCodePath(cand); decoded != "" {
			folders = append(folders, resolveAbs(decoded))
		}
	}
	return folders
}

func hasStorageOpenedFolder(editor, resolvedRoot string) (isMatched bool, count int) {
	st, ok := readVSCodeStorage(editor)
	if !ok {
		return false, 0
	}
	opened := st.WindowsState.OpenedWindows
	for _, win := range opened {
		for _, folderPath := range openedWindowFolders(win, true) {
			if isWithinDir(folderPath, resolvedRoot, true) {
				return true, len(opened)
			}
		}
	}
	return false, len(opened)
}

func appendVSCodeStorageDirs(editor string, seen map[string]bool, dirs []string) []string {
	st, ok := readVSCodeStorage(editor)
	if !ok {
		return dirs
	}
	for _, win := range st.WindowsState.OpenedWindows {
		if folders := openedWindowFolders(win, false); len(folders) > 0 {
			d := folders[0]
			if d != "" && (seen == nil || !seen[d]) {
				if seen != nil {
					seen[d] = true
				}
				dirs = append(dirs, d)
			}
		}
	}
	return dirs
}

func openVSCodeWorkspaceDirs() []string {
	var dirs []string
	for _, ed := range []string{DefaultEditor, editorCodeInsiders, editorCursor} {
		if !isEditorRunning(ed) {
			continue
		}
		dirs = appendVSCodeStorageDirs(ed, nil, dirs)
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
