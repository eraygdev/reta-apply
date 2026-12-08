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
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))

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
