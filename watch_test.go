package apply

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLooksLikeEditMarkdownAndFindRetaRoot(t *testing.T) {
	mdCases := []struct {
		name string
		text string
		want bool
	}{
		{"empty", "", false},
		{"plain_prose", "Just a regular copied sentence.", false},
		{"too_large", strings.Repeat("`", maxWatchClipboardBytes+1), false},
		{"backtick_fence", "```go\npackage main\n```", true},
		{"tilde_fence", "~~~py\nprint(1)\n~~~", true},
		{"aider_search_replace", "<<<<<<< SEARCH\na\n=======\nb\n>>>>>>> REPLACE", true},
		{"unified_diff", "--- a/x.go\n+++ b/x.go\n@@ -1 +1 @@\n-a\n+b", true},
	}
	for _, tc := range mdCases {
		t.Run("LooksLikeEditMarkdown/"+tc.name, func(t *testing.T) {
			if got := LooksLikeEditMarkdown(tc.text); got != tc.want {
				t.Fatalf("LooksLikeEditMarkdown() = %v, want %v", got, tc.want)
			}
		})
	}

	root := t.TempDir()
	resolvedRoot := resolveAbs(root)
	writeTestSignature(t, resolvedRoot)
	nested := filepath.Join(resolvedRoot, "internal", "pkg", "sub")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	unsigned := t.TempDir()

	for _, tc := range []struct {
		name string
		dir  string
		want string
	}{
		{"blank", "   ", ""},
		{"direct_root", resolvedRoot, resolvedRoot},
		{"nested_subdir", nested, resolvedRoot},
		{"unsigned_dir", unsigned, ""},
	} {
		t.Run("FindRetaRootFromDir/"+tc.name, func(t *testing.T) {
			if got := FindRetaRootFromDir(tc.dir); got != tc.want {
				t.Fatalf("FindRetaRootFromDir(%q) = %q, want %q", tc.dir, got, tc.want)
			}
		})
	}
}

func TestHUDDimensionsPrefsAndMonitorPositioning(t *testing.T) {
	setupTestEnv(t)

	for _, tc := range []struct {
		preset string
		wantW  int
		wantH  int
	}{
		{hudSizeSmall, hudSmallWidth, hudSmallHeight},
		{hudSizeMedium, hudMedWidth, hudMedHeight},
		{hudSizeLarge, hudLargeWidth, hudLargeHeight},
		{"unknown", hudMedWidth, hudMedHeight},
	} {
		w, h := hudDimensions(tc.preset)
		if w != tc.wantW || h != tc.wantH {
			t.Fatalf("hudDimensions(%q) = (%d, %d), want (%d, %d)", tc.preset, w, h, tc.wantW, tc.wantH)
		}
	}

	if got := loadHUDSizePref(); got != hudSizeMedium {
		t.Fatalf("default loadHUDSizePref() = %q, want %q", got, hudSizeMedium)
	}
	if err := saveHUDSizePref("invalid"); err == nil {
		t.Fatal("expected error for invalid HUD size preset")
	}
	if got := loadHUDSizePref(); got != hudSizeMedium {
		t.Fatalf("invalid saveHUDSizePref changed pref to %q", got)
	}
	if err := saveHUDSizePref(hudSizeLarge); err != nil {
		t.Fatalf("saveHUDSizePref(%q) failed: %v", hudSizeLarge, err)
	}
	if got := loadHUDSizePref(); got != hudSizeLarge {
		t.Fatalf("loadHUDSizePref() = %q, want %q", got, hudSizeLarge)
	}

	cacheDir, err := (Deps{}).cacheDir()
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(cacheDir, hudPrefsFileName), "{corrupt")
	if got := loadHUDSizePref(); got != hudSizeMedium {
		t.Fatalf("corrupt prefs fallback = %q, want %q", got, hudSizeMedium)
	}

	if _, ok := selectMonitorRect(nil, 0); ok {
		t.Fatal("expected selectMonitorRect(nil) to return false")
	}
	monitors := []monitorRect{
		{X: 1920, Y: 0, Width: 1920, Height: 1080, IsPrimary: false},
		{X: -1920, Y: 0, Width: 1920, Height: 1080, IsPrimary: false},
		{X: 0, Y: 0, Width: 1920, Height: 1080, IsPrimary: true},
	}
	for _, tc := range []struct {
		pref  int
		wantX int
	}{
		{-1, -1920},
		{0, 0},
		{1, 1920},
		{99, 0},
		{-99, 0},
	} {
		mon, ok := selectMonitorRect(monitors, tc.pref)
		if !ok || mon.X != tc.wantX {
			t.Fatalf("selectMonitorRect(pref=%d) = (%+v, %v), want X=%d", tc.pref, mon, ok, tc.wantX)
		}
	}

	x, y := computeHUDPosition(monitorRect{X: 100, Y: 50, Width: 1920, Height: 1080}, 460, 240)
	if x != 100+1920-460-hudMarginPx || y != 50+hudMarginPx {
		t.Fatalf("computeHUDPosition() = (%d, %d)", x, y)
	}
	cx, cy := computeHUDPosition(monitorRect{X: 10, Y: 20, Width: 200, Height: 100}, 460, 240)
	if cx != 10 || cy != 20+hudMarginPx {
		t.Fatalf("clamped computeHUDPosition() = (%d, %d), want (10, %d)", cx, cy, 20+hudMarginPx)
	}
}

func TestSelectBestProjectAndIsWatcherRunning(t *testing.T) {
	setupTestEnv(t)

	projA := resolveAbs(t.TempDir())
	projB := resolveAbs(t.TempDir())
	for _, p := range []string{projA, projB} {
		writeTestSignature(t, p)
	}
	writeTestFile(t, filepath.Join(projA, "other.go"), "package a\n")
	writeTestFile(t, filepath.Join(projB, "target.go"), "package b\nfunc hello() {}\n")

	ops := []ParsedOp{{
		Index:    1,
		FilePath: "target.go",
		Kind:     OpReplace,
		Find:     "func hello() {}",
		Replace:  "func hello() int { return 1 }",
	}}
	bestRoot, bestRes, ok := selectBestProject([]string{projA, projB}, ops)
	if !ok || bestRoot != projB || bestRes.Summary.Green != 1 {
		t.Fatalf("selectBestProject() = (%q, %+v, %v), want %q with Green=1", bestRoot, bestRes.Summary, ok, projB)
	}

	unmatchedOps := []ParsedOp{{
		Index:    1,
		FilePath: "absent.go",
		Kind:     OpReplace,
		Find:     "old()",
		Replace:  "new()",
	}}
	if _, _, ok := selectBestProject([]string{projA, projB}, unmatchedOps); ok {
		t.Fatal("expected selectBestProject to return false when no project has actionable match")
	}

	if IsWatcherRunning() {
		t.Fatal("expected IsWatcherRunning() == false without watch.json")
	}

	statePath, err := (Deps{}).watchStateFile()
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, statePath, "{bad-json")
	if IsWatcherRunning() {
		t.Fatal("expected IsWatcherRunning() == false on corrupt watch.json")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ping" && r.URL.Query().Get("token") == "tok-watch" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	port := ln.Addr().(*net.TCPAddr).Port
	if _, err := writeWatchState(port, "tok-watch", Deps{}); err != nil {
		t.Fatal(err)
	}
	if !IsWatcherRunning() {
		t.Fatal("expected IsWatcherRunning() == true when ping returns 200")
	}

	srv.Close()
	if IsWatcherRunning() {
		t.Fatal("expected IsWatcherRunning() == false after server closes")
	}
}

func TestStopBackgroundWatchViaHTTPShutdown(t *testing.T) {
	setupTestEnv(t)

	shutCh := make(chan struct{})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var srv *httptest.Server
	srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := r.URL.Query().Get("token")
		if tok != "stop-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/ping":
			w.WriteHeader(http.StatusOK)
		case "/api/hud/shutdown":
			w.WriteHeader(http.StatusOK)
			close(shutCh)
			go srv.Close()
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	port := ln.Addr().(*net.TCPAddr).Port
	statePath, err := writeWatchState(port, "stop-tok", Deps{})
	if err != nil {
		t.Fatal(err)
	}

	stopped, pid, err := StopBackgroundWatch()
	if err != nil || !stopped || pid == 0 {
		t.Fatalf("StopBackgroundWatch() = (%v, %d, %v), want (true, >0, nil)", stopped, pid, err)
	}
	assertFileNotExists(t, statePath)
	<-shutCh
}

func TestHasActionableMatchAllowsExistingFileRedMatch(t *testing.T) {
	existingRed := AnalyzeResult{
		Operations: []AnalyzedOp{{
			FileExists: true,
			CanApply:   true,
			Blocked:    false,
			Score:      75,
			Tier:       TierRed,
		}},
		Summary: AnalyzeSummary{Total: 1, Red: 1},
	}
	if !hasActionableMatch(existingRed) {
		t.Fatal("expected existing non-blocked Red match to be actionable")
	}

	blockedRed := AnalyzeResult{
		Operations: []AnalyzedOp{{
			FileExists: false,
			CanApply:   false,
			Blocked:    true,
			Tier:       TierRed,
		}},
		Summary: AnalyzeSummary{Total: 1, Red: 1},
	}
	if hasActionableMatch(blockedRed) {
		t.Fatal("expected blocked Red match on missing file not to be actionable")
	}
}

func TestDisableChromiumTranslateFirstExeAndDisabledWatch(t *testing.T) {
	setupTestEnv(t)

	profileDir := filepath.Join(t.TempDir(), hudProfileDirName)
	prefsPath := filepath.Join(profileDir, "Default", "Preferences")
	writeTestFile(t, prefsPath, `{"profile":{"name":"hud"},"translate":{"enabled":true}}`)
	disableChromiumProfileTranslate(profileDir)

	var decoded map[string]any
	if err := json.Unmarshal([]byte(readTestFile(t, prefsPath)), &decoded); err != nil {
		t.Fatal(err)
	}
	if prof, ok := decoded["profile"].(map[string]any); !ok || prof["name"] != "hud" {
		t.Fatalf("expected existing profile prefs preserved, got %+v", decoded)
	}
	if tr, ok := decoded["translate"].(map[string]any); !ok || tr["enabled"] != false {
		t.Fatalf("expected translate.enabled == false, got %+v", decoded["translate"])
	}

	binDir := t.TempDir()
	binName := "reta-fake-browser"
	if runtime.GOOS == "windows" {
		binName += ".bat"
	}
	absBin := writeTestFile(t, filepath.Join(binDir, binName), "ok\n")
	if err := os.Chmod(absBin, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	if got := firstExistingExecutable([]string{binDir, filepath.Join(binDir, "missing"), absBin}); got != absBin {
		t.Fatalf("firstExistingExecutable(abs) = %q, want %q", got, absBin)
	}
	if got := firstExistingExecutable([]string{"nonexistent-bin", binName}); got != absBin {
		t.Fatalf("firstExistingExecutable(PATH) = %q, want %q", got, absBin)
	}
	if got := firstExistingExecutable([]string{"", "missing-bin"}); got != "" {
		t.Fatalf("expected empty string when no executable exists, got %q", got)
	}

	if (Deps{}).runtimeConfig().HUDEnabled {
		t.Fatal("expected HUD disabled by default")
	}
	wc := &watchCoordinator{state: &serverState{DismissedHash: "keep-hash"}}
	wc.handleClipboardUpdate(true)
	if wc.state.DismissedHash != "keep-hash" {
		t.Fatal("handleClipboardUpdate must be a no-op when HUD is disabled")
	}
}

func TestHUDDismissIgnoresStaleUninitializedBeacon(t *testing.T) {
	setupTestEnv(t)

	state := &serverState{
		Token:         "tok",
		Markdown:      "```go\nfunc a() {}\n```",
		HasActiveHUD:  true,
		HUDGeneration: 2,
	}
	mux := newServerMux(state)

	staleReq := httptest.NewRequest(http.MethodPost, "/api/hud/dismiss?beacon=1&gen=1&token=tok", nil)
	staleRec := httptest.NewRecorder()
	mux.ServeHTTP(staleRec, staleReq)
	if staleRec.Code != http.StatusOK || !state.HasActiveHUD {
		t.Fatalf("stale uninitialized beacon should not dismiss gen 2 HUD (HasActiveHUD=%v)", state.HasActiveHUD)
	}

	validReq := httptest.NewRequest(http.MethodPost, "/api/hud/dismiss?beacon=1&gen=2&token=tok", nil)
	validRec := httptest.NewRecorder()
	mux.ServeHTTP(validRec, validReq)
	if validRec.Code != http.StatusOK || state.HasActiveHUD {
		t.Fatalf("matching gen 2 dismiss should close HUD (HasActiveHUD=%v)", state.HasActiveHUD)
	}
}

func TestWatchCoordinatorHandleClipboardUpdateIsolated(t *testing.T) {
	setupTestEnv(t)

	proj := resolveAbs(t.TempDir())
	writeTestSignature(t, proj)
	writeTestFile(t, filepath.Join(proj, "main.go"), "package main\nfunc hello() {}\n")

	clipText := "File: `main.go`\nFind:\n```go\nfunc hello() {}\n```\nReplace:\n```go\nfunc hello() { println(1) }\n```\n"
	nowVal := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	launches := 0
	var launchedURL string

	deps := Deps{
		ReadClipboard: func() (string, error) { return clipText, nil },
		Config: func() RuntimeConfig {
			return RuntimeConfig{Editor: DefaultEditor, HUDEnabled: true}
		},
	}
	state := &serverState{
		Token:         "tok",
		IsWatchMode:   true,
		HUDSizePreset: hudSizeMedium,
		Deps:          deps,
		ShutdownSig:   make(chan struct{}),
	}
	wc := &watchCoordinator{
		state: state,
		hooks: watchHooks{
			now:          func() time.Time { return nowVal },
			findProjects: func(Deps) []string { return []string{proj} },
			ensureServer: func() (int, error) { return 43210, nil },
			launchHUD: func(hudURL, _ string, _ Deps) {
				launches++
				launchedURL = hudURL
			},
		},
	}

	wc.handleClipboardUpdate(true)
	if launches != 1 || !strings.Contains(launchedURL, "127.0.0.1:43210/hud?token=tok") {
		t.Fatalf("first handleClipboardUpdate: launches=%d url=%q", launches, launchedURL)
	}
	if state.HUDGeneration != 1 || state.HUDTimerGen != 1 {
		t.Fatalf("unexpected generations after launch: gen=%d timer=%d", state.HUDGeneration, state.HUDTimerGen)
	}

	wc.handleClipboardUpdate(true)
	if launches != 1 || state.HUDTimerGen != 2 {
		t.Fatalf("active copy within grace should reset timer only: launches=%d timer=%d", launches, state.HUDTimerGen)
	}

	args := buildChromiumHUDArgs(hudWindowConfig{URL: "http://127.0.0.1:1234/hud", Width: 460, Height: 240, HasPos: true, WinX: 10, WinY: 20}, "/tmp/hud-prof")
	joined := strings.Join(args, " ")
	assertContains(t, joined, "--window-position=10,20")
	assertContains(t, joined, "--user-data-dir=/tmp/hud-prof")
}

func TestWatchCoordinatorSkipsAndWatchStatusHelpers(t *testing.T) {
	setupTestEnv(t)
	silenceStdio(t)

	clip := "plain text without code blocks"
	var projectsCalled bool
	deps := Deps{
		ReadClipboard: func() (string, error) { return clip, nil },
		Config: func() RuntimeConfig {
			return RuntimeConfig{Editor: DefaultEditor, HUDEnabled: true, HUDMonitor: 1}
		},
	}
	state := &serverState{
		Token:         "tok",
		DismissedHash: "old",
		Deps:          deps,
		ShutdownSig:   make(chan struct{}),
	}
	wc := &watchCoordinator{
		state: state,
		hooks: watchHooks{
			findProjects: func(Deps) []string {
				projectsCalled = true
				return nil
			},
			launchHUD: func(string, string, Deps) { t.Fatal("unexpected launchHUD") },
		},
	}

	wc.handleClipboardUpdate(true)
	if projectsCalled || state.DismissedHash != "" {
		t.Fatalf("non-markdown copy should clear DismissedHash without project lookup (called=%v, hash=%q)", projectsCalled, state.DismissedHash)
	}

	clip = "```go\nfunc x() {}\n```"
	wc.handleClipboardUpdate(false)
	if !projectsCalled {
		t.Fatal("expected findProjects call for markdown clipboard")
	}

	st := GetWatchStatusWithDeps(deps)
	if st.IsRunning || !st.HUDEnabled || st.Monitor != 1 || st.LogPath == "" {
		t.Fatalf("GetWatchStatusWithDeps(stopped) = %+v", st)
	}

	var notices []string
	deps.NotifyOK = func(m string) { notices = append(notices, m) }
	deps.NotifyDim = func(m string) { notices = append(notices, m) }
	PrintWatchStatusWithDeps(deps)
	if len(notices) != 2 || !strings.Contains(notices[0], "stopped") {
		t.Fatalf("PrintWatchStatusWithDeps(stopped) = %v", notices)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ping" && r.URL.Query().Get("token") == "alive-tok" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	port := ln.Addr().(*net.TCPAddr).Port
	if _, err := writeWatchState(port, "alive-tok", deps); err != nil {
		t.Fatal(err)
	}
	pid, started, err := StartBackgroundWatchWithDeps(false, deps)
	if err != nil || started || pid != os.Getpid() {
		t.Fatalf("StartBackgroundWatchWithDeps(already running) = (%d, %v, %v)", pid, started, err)
	}

	notices = nil
	PrintWatchStatusWithDeps(deps)
	if len(notices) != 2 || !strings.Contains(notices[0], "running") {
		t.Fatalf("PrintWatchStatusWithDeps(running) = %v", notices)
	}
}

func TestOrphanLockHelperProcess(t *testing.T) {
	lockPath := os.Getenv("RETA_ORPHAN_LOCK_PATH")
	if lockPath == "" {
		return
	}
	f, acquired, err := tryAcquireFileLock(lockPath)
	if err != nil || !acquired {
		os.Exit(2)
	}
	defer releaseFileLock(f)
	if pidPath := os.Getenv("RETA_ORPHAN_PID_PATH"); pidPath != "" {
		_ = writePrivateFile(pidPath, []byte(strconv.Itoa(os.Getpid())+"\n"))
	}
	if readyPath := os.Getenv("RETA_ORPHAN_READY_PATH"); readyPath != "" {
		_ = os.WriteFile(readyPath, []byte("ready\n"), 0o644)
	}
	time.Sleep(30 * time.Second)
	os.Exit(0)
}

func TestOrphanWatchStopAndRecoveryWithoutStateFile(t *testing.T) {
	setupTestEnv(t)
	deps := Deps{}

	lockPath, err := deps.watchLockFile()
	if err != nil {
		t.Fatal(err)
	}
	pidPath, err := deps.watchPIDFile()
	if err != nil {
		t.Fatal(err)
	}
	readyPath := filepath.Join(t.TempDir(), "ready")

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestOrphanLockHelperProcess$")
	cmd.Env = append(os.Environ(),
		"RETA_ORPHAN_LOCK_PATH="+lockPath,
		"RETA_ORPHAN_PID_PATH="+pidPath,
		"RETA_ORPHAN_READY_PATH="+readyPath,
	)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	doneCh := make(chan error, 1)
	go func() { doneCh <- cmd.Wait() }()
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})

	if !waitUntilCondition(3*time.Second, func() bool {
		_, statErr := os.Stat(readyPath)
		return statErr == nil && isWatchLockHeld(deps)
	}) {
		t.Fatal("orphan lock helper did not acquire lock")
	}

	stopped, stoppedPID, stopErr := StopBackgroundWatchWithDeps(deps)
	if stopErr != nil || !stopped || stoppedPID != cmd.Process.Pid {
		t.Fatalf("StopBackgroundWatchWithDeps(orphan) = (%v, %d, %v), want (true, %d, nil)", stopped, stoppedPID, stopErr, cmd.Process.Pid)
	}
	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("orphan lock helper did not exit after StopBackgroundWatchWithDeps")
	}
	if isWatchLockHeld(deps) {
		t.Fatal("expected watch lock released after orphan stop")
	}
	assertFileNotExists(t, pidPath)
}

func TestIsWatchIdentityValidDetectsUnlinkedLockAndPIDTakeover(t *testing.T) {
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

	pidPath, err := deps.watchPIDFile()
	if err != nil {
		t.Fatal(err)
	}
	if err := writePrivateFile(pidPath, []byte(strconv.Itoa(os.Getpid())+"\n")); err != nil {
		t.Fatal(err)
	}
	if !isWatchIdentityValid(lockPath, lockFile, deps) {
		t.Fatal("expected isWatchIdentityValid == true for matching lock and PID")
	}

	if err := writePrivateFile(pidPath, []byte(strconv.Itoa(os.Getpid()+1)+"\n")); err != nil {
		t.Fatal(err)
	}
	if isWatchIdentityValid(lockPath, lockFile, deps) {
		t.Fatal("expected isWatchIdentityValid == false when PID file belongs to another PID")
	}

	if err := writePrivateFile(pidPath, []byte(strconv.Itoa(os.Getpid())+"\n")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	if isWatchIdentityValid(lockPath, lockFile, deps) {
		t.Fatal("expected isWatchIdentityValid == false when lock file is removed")
	}
}
