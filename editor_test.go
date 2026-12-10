package apply

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEditorHelpersAndDisplayNames(t *testing.T) {
	displayCases := []struct {
		editor string
		want   string
		vsLike bool
	}{
		{"code", "VS Code", true},
		{"code-insiders", "VS Code", true},
		{"cursor", "Cursor", true},
		{"zed", "Zed", false},
		{"zeditor", "Zed", false},
		{"nvim", "nvim", false},
	}
	for _, tc := range displayCases {
		t.Run(tc.editor, func(t *testing.T) {
			if got := editorDisplayName(tc.editor); got != tc.want {
				t.Fatalf("editorDisplayName(%q) = %q, want %q", tc.editor, got, tc.want)
			}
			if got := isVSCodeLike(tc.editor); got != tc.vsLike {
				t.Fatalf("isVSCodeLike(%q) = %v, want %v", tc.editor, got, tc.vsLike)
			}
		})
	}

	linuxCases := []struct {
		name    string
		base    string
		comm    string
		cmdline string
		want    bool
	}{
		{"exact_comm", "code", "code", "", true},
		{"vscode_cmdline", "code", "electron", "/usr/share/code/code --no-sandbox", true},
		{"cursor_appimage", "cursor", "appimage", "/opt/cursor.appimage", true},
		{"zed_editor", "zed", "zed-editor", "/usr/bin/zed", true},
		{"mismatch", "zed", "bash", "/bin/bash", false},
	}
	for _, tc := range linuxCases {
		t.Run("matchesLinuxEditor/"+tc.name, func(t *testing.T) {
			if got := matchesLinuxEditor(tc.base, tc.comm, tc.cmdline); got != tc.want {
				t.Fatalf("matchesLinuxEditor() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestVSCodePathDecodingAndParentCheck(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "proj")
	child := filepath.Join(parent, "internal", "app.go")
	sibling := parent + "-other"

	if !isWithinDir(parent, parent, true) || !isWithinDir(parent, child, true) {
		t.Fatal("expected parent and child to match IsWithinDir")
	}
	if isWithinDir(parent, sibling, true) || isWithinDir(parent, filepath.Dir(parent), true) {
		t.Fatal("expected sibling and ancestor to be rejected by IsWithinDir")
	}

	if got := decodeVSCodePath("file:///tmp/workspace"); got != filepath.FromSlash("/tmp/workspace") {
		if runtime.GOOS == "windows" {
			t.Logf("decodeVSCodePath on Windows: %q", got)
		} else {
			t.Fatalf("decodeVSCodePath(file URI) = %q", got)
		}
	}
	if got := decodeVSCodePath("file://%zz"); got != "" {
		t.Fatalf("expected invalid URI to return empty string, got %q", got)
	}
	if got := decodeVSCodePath("/plain/dir/../file"); got != filepath.Clean("/plain/dir/../file") {
		t.Fatalf("decodeVSCodePath(plain) = %q", got)
	}
}

func TestHasStorageOpenedFolder(t *testing.T) {
	home := setupTestEnv(t)

	proj := filepath.Join(home, "work", "demo")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	resolvedProj := resolveAbs(proj)

	storagePath := vscodeStoragePath("code")
	if storagePath == "" {
		t.Fatal("expected non-empty vscodeStoragePath")
	}
	writeTestFile(t, storagePath, `{"windowsState":{"openedWindows":[{"folder":"`+filepath.ToSlash(resolvedProj)+`"}]}}`)

	matched, count := hasStorageOpenedFolder("code", resolvedProj)
	if !matched || count != 1 {
		t.Fatalf("hasStorageOpenedFolder(open) = (%v, %d), want (true, 1)", matched, count)
	}

	otherProj := filepath.Join(home, "work", "other")
	matchedOther, countOther := hasStorageOpenedFolder("code", otherProj)
	if matchedOther || countOther != 1 {
		t.Fatalf("hasStorageOpenedFolder(other) = (%v, %d), want (false, 1)", matchedOther, countOther)
	}
}

func TestOpenFileInEditorGuardsAndWarnings(t *testing.T) {
	dir := t.TempDir()
	root := resolveAbs(dir)
	existing := writeTestFile(t, filepath.Join(root, "main.go"), "package main\n")

	for _, blank := range []string{"", "   ", "."} {
		out, err := openFileInEditor(root, blank, 1)
		if err != nil || out.OK || !strings.Contains(out.Warning, "empty") {
			t.Fatalf("openFileInEditor(%q) = (%+v, %v), want empty warning", blank, out, err)
		}
	}

	if _, err := openFileInEditor(root, "../outside.go", 1); err == nil {
		t.Fatal("expected path escape error")
	}

	missingOut, err := openFileInEditor(root, "does-not-exist.go", 5)
	if err != nil || missingOut.OK || !strings.Contains(missingOut.Warning, "does not exist") {
		t.Fatalf("openFileInEditor(missing) = (%+v, %v)", missingOut, err)
	}

	customDeps := Deps{
		Config: func() RuntimeConfig {
			return RuntimeConfig{Editor: "nonexistent-reta-editor"}
		},
	}
	t.Setenv("PATH", t.TempDir())
	noCLIOut, err := openFileInEditorWithDeps(customDeps, root, existing, 1)
	if err != nil || noCLIOut.OK || !strings.Contains(noCLIOut.Warning, "was not found on PATH") {
		t.Fatalf("openFileInEditor(no CLI) = (%+v, %v)", noCLIOut, err)
	}

	fakeBinDir := t.TempDir()
	fakeName := "reta-not-running-ed"
	if runtime.GOOS == "windows" {
		fakeName += ".bat"
	}
	fakeBin := writeTestFile(t, filepath.Join(fakeBinDir, fakeName), "#!/bin/sh\nexit 0\n")
	if chmodErr := os.Chmod(fakeBin, 0o755); chmodErr != nil {
		t.Fatal(chmodErr)
	}
	runningDeps := Deps{
		Config: func() RuntimeConfig {
			return RuntimeConfig{Editor: "reta-not-running-ed"}
		},
	}
	t.Setenv("PATH", fakeBinDir)

	notRunningOut, err := openFileInEditorWithDeps(runningDeps, root, existing, 0)
	if err != nil || notRunningOut.OK || !strings.Contains(notRunningOut.Warning, "not running") {
		t.Fatalf("openFileInEditor(not running) = (%+v, %v)", notRunningOut, err)
	}
}

func TestOpenFileInEditorWithInjectedRuntime(t *testing.T) {
	root := resolveAbs(t.TempDir())
	target := filepath.Join(root, "app.go")

	var gotReq editorGotoRequest
	rt := editorRuntime{
		statFile:  func(string) error { return nil },
		lookPath:  func(ed string) (string, error) { return "/usr/bin/" + ed, nil },
		isRunning: func(string) bool { return true },
		checkVSWorkspace: func(string, string, string) (workspaceState, int) {
			return stateProjectOpen, 1
		},
		runGoto: func(req editorGotoRequest) error {
			gotReq = req
			return nil
		},
	}

	out, err := openFileInEditorWithRuntime(Deps{}, rt, root, "app.go", 0)
	if err != nil || !out.OK || gotReq.line != 1 || gotReq.winCount != 1 {
		t.Fatalf("openFileInEditorWithRuntime(ok) = (%+v, %v, req=%+v)", out, err, gotReq)
	}

	notOpenRT := rt
	notOpenRT.checkVSWorkspace = func(string, string, string) (workspaceState, int) {
		return stateProjectNotOpen, 1
	}
	notOpenOut, err := openFileInEditorWithRuntime(Deps{}, notOpenRT, root, target, 12)
	if err != nil || notOpenOut.OK || !strings.Contains(notOpenOut.Warning, "is not open") {
		t.Fatalf("openFileInEditorWithRuntime(not open) = (%+v, %v)", notOpenOut, err)
	}

	notRunningRT := rt
	notRunningRT.checkVSWorkspace = func(string, string, string) (workspaceState, int) {
		return stateNotRunning, 0
	}
	notRunningOut, err := openFileInEditorWithRuntime(Deps{}, notRunningRT, root, target, 3)
	if err != nil || notRunningOut.OK || !strings.Contains(notRunningOut.Warning, "not running") {
		t.Fatalf("openFileInEditorWithRuntime(stateNotRunning) = (%+v, %v)", notRunningOut, err)
	}

	unknownRT := rt
	unknownRT.checkVSWorkspace = func(string, string, string) (workspaceState, int) {
		return stateUnknown, 2
	}
	if okOut, okErr := openFileInEditorWithRuntime(Deps{}, unknownRT, root, target, 7); okErr != nil || !okOut.OK || gotReq.line != 7 || gotReq.winCount != 2 {
		t.Fatalf("openFileInEditorWithRuntime(stateUnknown) = (%+v, %v, req=%+v)", okOut, okErr, gotReq)
	}

	zedDeps := Deps{Config: func() RuntimeConfig { return RuntimeConfig{Editor: "zed"} }}
	zedRT := rt
	zedRT.checkVSWorkspace = func(string, string, string) (workspaceState, int) {
		t.Fatal("unexpected workspace check for zed")
		return stateUnknown, 0
	}
	if zedOut, zedErr := openFileInEditorWithRuntime(zedDeps, zedRT, root, target, 4); zedErr != nil || !zedOut.OK || gotReq.editor != "zed" {
		t.Fatalf("openFileInEditorWithRuntime(zed) = (%+v, %v, req=%+v)", zedOut, zedErr, gotReq)
	}

	errRT := rt
	errRT.runGoto = func(editorGotoRequest) error {
		return os.ErrPermission
	}
	if _, runErr := openFileInEditorWithRuntime(Deps{}, errRT, root, target, 2); runErr == nil || !strings.Contains(runErr.Error(), "opening app.go") {
		t.Fatalf("expected wrapped runGoto error, got %v", runErr)
	}
}

func TestParseVSCodeStatusOutputAndGotoArgs(t *testing.T) {
	notRunning, matched, count := parseVSCodeStatusOutput("Visual Studio Code is not running.", "proj")
	if !notRunning || matched || count != 0 {
		t.Fatalf("parseVSCodeStatusOutput(not running) = (%v, %v, %d)", notRunning, matched, count)
	}

	status := "Window (main.go - proj (Workspace))\nWindow (README.md - other)"
	notRunning, matched, count = parseVSCodeStatusOutput(status, "proj")
	if notRunning || !matched || count != 2 {
		t.Fatalf("parseVSCodeStatusOutput(open) = (%v, %v, %d)", notRunning, matched, count)
	}

	if args := buildEditorGotoArgs("code", "/a/b.go", 9, 1); strings.Join(args, " ") != "--reuse-window --goto /a/b.go:9" {
		t.Fatalf("buildEditorGotoArgs(code single) = %v", args)
	}
	if args := buildEditorGotoArgs("zed", "/a/b.go", 9, 0); strings.Join(args, " ") != "-e /a/b.go:9" {
		t.Fatalf("buildEditorGotoArgs(zed) = %v", args)
	}
}
