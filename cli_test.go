package apply

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestExecuteCLIValidationUndoRedoAndWatchOptions(t *testing.T) {
	dir := enterTempDir(t)
	silenceStdio(t)

	var outBuf, errBuf bytes.Buffer
	deps := Deps{
		Stdout: &outBuf,
		Stderr: &errBuf,
		ReadClipboard: func() (string, error) {
			return "", nil
		},
		Config: func() RuntimeConfig {
			return RuntimeConfig{Editor: DefaultEditor, HUDEnabled: false}
		},
	}

	cases := []struct {
		name string
		args []string
		code int
	}{
		{"help", []string{"--help"}, 0},
		{"short_help", []string{"-h"}, 0},
		{"unknown_long", []string{"--unknown"}, 2},
		{"unknown_short", []string{"-z"}, 2},
		{"bool_with_value", []string{"--undo=true"}, 2},
		{"undo_and_redo", []string{"--undo", "--redo"}, 2},
		{"undo_with_file", []string{"--undo", "patch.md"}, 2},
		{"redo_with_file", []string{"--redo", "patch.md"}, 2},
		{"watch_with_undo", []string{"--watch", "--undo"}, 2},
		{"watch_multiple", []string{"--watch", "--watch-stop"}, 2},
		{"watch_disabled", []string{"--watch"}, 1},
		{"watch_fg_disabled", []string{"--watch-fg"}, 1},
		{"watch_status", []string{"--watch-status"}, 0},
		{"watch_stop_idle", []string{"--watch-stop"}, 0},
		{"watch_ensure_disabled", []string{"--watch-ensure"}, 0},
		{"stdin_with_file", []string{"--stdin", "patch.md"}, 2},
		{"unsigned_project", []string{"--undo"}, 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outBuf.Reset()
			errBuf.Reset()
			err := RunWithDeps(tc.args, deps)
			if tc.code == 0 && err != nil {
				t.Fatalf("RunWithDeps(%v) unexpected err: %v", tc.args, err)
			}
			if tc.code != 0 && !IsExitCode(err, tc.code) {
				t.Fatalf("RunWithDeps(%v) = %v, want exit code %d", tc.args, err, tc.code)
			}
		})
	}

	writeTestSignature(t, dir)
	if err := RunWithDeps([]string{"--undo"}, deps); !IsExitCode(err, 1) {
		t.Fatalf("empty undo got %v, want code 1", err)
	}
	if err := RunWithDeps([]string{"--redo"}, deps); !IsExitCode(err, 1) {
		t.Fatalf("empty redo got %v, want code 1", err)
	}

	root := resolveAbs(dir)
	target := writeTestFile(t, filepath.Join(root, "x.txt"), "before\n")
	req := ApplyRequest{
		Root: root,
		RawOps: []ParsedOp{{
			Index:    1,
			FilePath: "x.txt",
			Kind:     OpReplace,
			Find:     "before",
			Replace:  "after",
		}},
		SelectedIDs: map[string]int{"op-1": 0},
		Scope:       ScopeWeb,
		Deps:        deps,
	}
	if _, err := ApplySelectedWithScope(req); err != nil {
		t.Fatal(err)
	}

	if err := RunWithDeps([]string{"--undo"}, deps); err != nil {
		t.Fatalf("undo via CLI failed: %v", err)
	}
	if got := readTestFile(t, target); got != "before\n" {
		t.Fatalf("after undo = %q, want before\\n", got)
	}

	if err := RunWithDeps([]string{"--redo"}, deps); err != nil {
		t.Fatalf("redo via CLI failed: %v", err)
	}
	if got := readTestFile(t, target); got != "after\n" {
		t.Fatalf("after redo = %q, want after\\n", got)
	}
}

func TestReadApplyMarkdownInputAndWatchStatusOutput(t *testing.T) {
	dir := enterTempDir(t)
	var outBuf bytes.Buffer
	deps := Deps{
		Stdout: &outBuf,
		Stdin:  strings.NewReader("## Stdin Patch\n"),
		Config: func() RuntimeConfig {
			return RuntimeConfig{Editor: DefaultEditor, HUDEnabled: false, HUDMonitor: 0}
		},
	}

	stdinContent, err := readApplyMarkdownInput(true, nil, deps)
	if err != nil || stdinContent != "## Stdin Patch\n" {
		t.Fatalf("readApplyMarkdownInput(stdin) = (%q, %v)", stdinContent, err)
	}

	patchFile := writeTestFile(t, filepath.Join(dir, "patch.md"), "## File Patch\n")
	fileContent, err := readApplyMarkdownInput(false, []string{patchFile}, deps)
	if err != nil || fileContent != "## File Patch\n" {
		t.Fatalf("readApplyMarkdownInput(file) = (%q, %v)", fileContent, err)
	}

	if _, missingErr := readApplyMarkdownInput(false, []string{filepath.Join(dir, "missing.md")}, deps); !IsExitCode(missingErr, 1) {
		t.Fatalf("missing file got %v, want code 1", missingErr)
	}
	if _, extraErr := readApplyMarkdownInput(false, []string{"a.md", "b.md"}, deps); !IsExitCode(extraErr, 2) {
		t.Fatalf("extra arg got %v, want code 2", extraErr)
	}

	PrintWatchStatusWithDeps(deps)
	assertContains(t, outBuf.String(), "stopped (config hud=off, monitor=0)")

	outBuf.Reset()
	deps.Config = func() RuntimeConfig {
		return RuntimeConfig{Editor: DefaultEditor, HUDEnabled: true, HUDMonitor: -1}
	}
	PrintWatchStatusWithDeps(deps)
	assertContains(t, outBuf.String(), "config hud=on, monitor=-1")
}

func TestHostHooksCompleteDiagnoseSkipNoticeAndSetHUD(t *testing.T) {
	setupTestEnv(t)

	if !ShouldSkipTemplateNotice([]string{FlagWatchWorker}) ||
		!ShouldSkipTemplateNotice([]string{FlagWatchEnsure}) ||
		!ShouldSkipTemplateNotice([]string{"--help"}) ||
		!ShouldSkipTemplateNotice([]string{"-h"}) {
		t.Fatal("ShouldSkipTemplateNotice should return true for internal/help flags")
	}
	if ShouldSkipTemplateNotice([]string{"patch.md"}) ||
		ShouldSkipTemplateNotice([]string{"--", FlagWatchWorker}) {
		t.Fatal("ShouldSkipTemplateNotice should return false for file or args after --")
	}

	if args := RestartArgs(); len(args) != 2 || args[0] != "apply" || args[1] != "--watch" {
		t.Fatalf("RestartArgs() = %v", args)
	}

	comp := Complete(context.Background(), []string{"--w"}, 1)
	if comp.Directive != CompletionDirectiveFallbackFiles || len(comp.Candidates) == 0 {
		t.Fatalf("unexpected Complete result: %+v", comp)
	}
	undoComp := Complete(context.Background(), []string{"--undo", ""}, 2)
	if undoComp.Directive != CompletionDirectiveDefault || len(undoComp.Candidates) != 2 {
		t.Fatalf("unexpected post-undo Complete result: %+v", undoComp)
	}

	var outBuf bytes.Buffer
	deps := Deps{
		Stdout:         &outBuf,
		CheckClipboard: func() (string, bool) { return "test-clip", true },
		Config: func() RuntimeConfig {
			return RuntimeConfig{Editor: DefaultEditor, HUDEnabled: false, HUDBrowser: HUDBrowserDefault}
		},
	}

	SetHUDWithDeps(hudSettingOff, deps)
	SetHUDWithDeps("invalid", deps)
	if outBuf.String() != "" {
		t.Fatalf("expected silent no-op when watcher idle, got %q", outBuf.String())
	}

	diags := Diagnose(context.Background(), DoctorContext{Root: "."}, deps)
	if len(diags) < 3 {
		t.Fatalf("expected >= 3 diagnostics, got %+v", diags)
	}
	for _, d := range diags {
		if d.Status == DiagnosticError {
			t.Fatalf("unexpected DiagnosticError: %+v", d)
		}
	}

	st := WatcherStatus(deps)
	if st.IsRunning || st.HUDEnabled {
		t.Fatalf("unexpected idle WatcherStatus: %+v", st)
	}
}

func TestStartWatchRecoversWhenOrphanLockHeldWithoutReadyState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX flock check")
	}
	setupTestEnv(t)

	deps := Deps{}
	lockPath, err := deps.watchLockFile()
	if err != nil {
		t.Fatal(err)
	}
	lockFile, acquired, err := tryAcquireFileLock(lockPath)
	if err != nil || !acquired {
		t.Fatalf("tryAcquireFileLock = (%v, %v, %v)", lockFile, acquired, err)
	}
	defer releaseFileLock(lockFile)

	if !isWatchLockHeld(deps) {
		t.Fatal("expected isWatchLockHeld == true while flock is held")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	port := ln.Addr().(*net.TCPAddr).Port
	if _, err := writeWatchState(port, "tok-ready", deps); err != nil {
		t.Fatal(err)
	}
	pid, started, err := StartWatcher(false, deps)
	if err != nil || started || pid != os.Getpid() {
		t.Fatalf("StartWatcher(alive) = (%d, %v, %v)", pid, started, err)
	}
}
