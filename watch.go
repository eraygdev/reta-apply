package apply

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	maxWatchClipboardBytes = 512 * 1024
	clipboardPollInterval  = 750 * time.Millisecond
	watchPingTimeout       = 350 * time.Millisecond
	maxAncestorDepth       = 24
	hudMarginPx            = 16

	hudSizeSmall  = "sm"
	hudSizeMedium = "md"
	hudSizeLarge  = "lg"

	hudSmallWidth  = 360
	hudSmallHeight = 195
	hudMedWidth    = 460
	hudMedHeight   = 240
	hudLargeWidth  = 580
	hudLargeHeight = 300

	hudPrefsFileName       = "hud_prefs.json"
	hudProfileDirName      = "hud-profile"
	maxWatchLogBytes           = 512 * 1024
	watchReadyTimeout          = 5 * time.Second
	watchOrphanWaitTimeout     = 1 * time.Second
	watchReadyPollInterval     = 50 * time.Millisecond
	watchStopTimeout           = 1500 * time.Millisecond
	watchIdentityCheckInterval = 5 * time.Second
	maxWatchLogTailBytes       = 2048
	scoreGreenWeight       = 100
	scoreYellowWeight      = 60
	scoreRedPenalty        = 5
	scoreFileExistsBonus   = 10
	scoreNewFileBonus      = 30
	minActionableScore     = -1 << 30
	watchLogPerm           = 0o600
)

type hudWindowConfig struct {
	URL    string
	Width  int
	Height int
	HasPos bool
	WinX   int
	WinY   int
}

type hudPrefs struct {
	Size string `json:"size"`
}

type watchStateFile struct {
	PID   int    `json:"pid"`
	Port  int    `json:"port"`
	Token string `json:"token"`
}

type monitorRect struct {
	X         int  `json:"x"`
	Y         int  `json:"y"`
	Width     int  `json:"width"`
	Height    int  `json:"height"`
	IsPrimary bool `json:"is_primary"`
}

type watchHooks struct {
	now          func() time.Time
	findProjects func(Deps) []string
	ensureServer func() (int, error)
	launchHUD    func(hudURL, sizePreset string, deps Deps)
}

type watchCoordinator struct {
	mu            sync.Mutex
	srvMu         sync.Mutex
	state         *serverState
	srv           *http.Server
	port          int
	idleTimer     *time.Timer
	lastEvalKey   string
	lastNonMDHash string
	lastLogKey    string
	hooks         watchHooks
}

func (wc *watchCoordinator) now() time.Time {
	if wc.hooks.now != nil {
		return wc.hooks.now()
	}
	return time.Now()
}

func (wc *watchCoordinator) findOpenProjects(deps Deps) []string {
	if wc.hooks.findProjects != nil {
		return wc.hooks.findProjects(deps)
	}
	return findOpenRetaProjects(deps)
}

func (wc *watchCoordinator) ensureHUDServerPort() (int, error) {
	if wc.hooks.ensureServer != nil {
		return wc.hooks.ensureServer()
	}
	return wc.ensureServerRunning()
}

func (wc *watchCoordinator) launchHUD(hudURL, sizePreset string, deps Deps) {
	if wc.hooks.launchHUD != nil {
		wc.hooks.launchHUD(hudURL, sizePreset, deps)
		return
	}
	launchHUDWindow(hudURL, sizePreset, deps)
}

func (wc *watchCoordinator) ensureServerRunning() (int, error) {
	wc.srvMu.Lock()
	defer wc.srvMu.Unlock()

	if wc.idleTimer != nil {
		wc.idleTimer.Stop()
		wc.idleTimer = nil
	}
	if wc.srv != nil && wc.port > 0 {
		return wc.port, nil
	}

	listener, err := net.Listen("tcp", loopbackBindAddr)
	if err != nil {
		return 0, fmt.Errorf("binding HUD server: %w", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	srv := &http.Server{
		Handler:           newServerMux(wc.state),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       serverReadTimeout,
		WriteTimeout:      serverWriteTimeout,
	}
	wc.srv = srv
	wc.port = port

	wc.state.Lock()
	wc.state.Port = port
	wc.state.serverGen++
	if wc.state.serverStopCh != nil {
		close(wc.state.serverStopCh)
	}
	wc.state.serverStopCh = make(chan struct{})
	token := wc.state.Token
	deps := wc.state.Deps
	wc.state.Unlock()

	if _, writeErr := writeWatchState(port, token, deps); writeErr != nil {
		_ = listener.Close()
		wc.srv = nil
		wc.port = 0
		wc.state.Lock()
		wc.state.Port = 0
		wc.state.Unlock()
		return 0, writeErr
	}

	go func() {
		if serveErr := srv.Serve(listener); serveErr != nil && serveErr != http.ErrServerClosed {
			wc.logf("HUD server stopped: %v", serveErr)
		}
	}()
	return port, nil
}

func (wc *watchCoordinator) cancelIdleServerStop() {
	wc.srvMu.Lock()
	defer wc.srvMu.Unlock()
	if wc.idleTimer != nil {
		wc.idleTimer.Stop()
		wc.idleTimer = nil
	}
}

func (wc *watchCoordinator) scheduleIdleServerStop(delay time.Duration) {
	wc.srvMu.Lock()
	defer wc.srvMu.Unlock()
	if wc.idleTimer != nil {
		wc.idleTimer.Stop()
	}
	wc.idleTimer = time.AfterFunc(delay, func() {
		wc.stopServerIfIdle()
	})
}

func (wc *watchCoordinator) stopServerIfIdle() {
	wc.srvMu.Lock()
	wc.state.Lock()
	isIdle := !wc.state.HasActiveHUD && !wc.state.HasActiveFullUI
	token := wc.state.Token
	deps := wc.state.Deps
	var stopCh chan struct{}
	if isIdle && wc.srv != nil {
		wc.state.Port = 0
		stopCh = wc.state.serverStopCh
		wc.state.serverStopCh = nil
		wc.state.stopTimersLocked()
	}
	wc.state.Unlock()

	if !isIdle || wc.srv == nil {
		wc.srvMu.Unlock()
		return
	}
	srv := wc.srv
	wc.srv = nil
	wc.port = 0
	wc.idleTimer = nil
	wc.srvMu.Unlock()

	if stopCh != nil {
		close(stopCh)
	}
	if st, _, ok := readWatchState(deps); ok && st.PID == os.Getpid() {
		_, _ = writeWatchState(0, token, deps)
	}
	_ = srv.Close()
	wc.logf("HUD closed; HTTP port released.")
}

func (wc *watchCoordinator) stopServerNow() {
	wc.srvMu.Lock()
	if wc.idleTimer != nil {
		wc.idleTimer.Stop()
		wc.idleTimer = nil
	}
	srv := wc.srv
	wc.srv = nil
	wc.port = 0
	wc.srvMu.Unlock()

	if wc.state != nil {
		wc.state.Lock()
		stopCh := wc.state.serverStopCh
		wc.state.serverStopCh = nil
		wc.state.stopTimersLocked()
		wc.state.Unlock()
		if stopCh != nil {
			close(stopCh)
		}
	}
	if srv != nil {
		_ = srv.Close()
	}
}

func (wc *watchCoordinator) logf(format string, args ...any) {
	infof("[%s] %s", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
}

func (wc *watchCoordinator) logOnce(key, format string, args ...any) {
	wc.mu.Lock()
	if wc.lastLogKey == key {
		wc.mu.Unlock()
		return
	}
	wc.lastLogKey = key
	wc.mu.Unlock()
	wc.logf(format, args...)
}

func readWatchState(deps Deps) (watchStateFile, string, bool) {
	statePath, err := deps.watchStateFile()
	if err != nil {
		return watchStateFile{}, "", false
	}
	var st watchStateFile
	ok, readErr := readJSONFile(statePath, &st)
	if readErr != nil || !ok || st.Token == "" || (st.Port <= 0 && st.PID <= 0) {
		return watchStateFile{}, statePath, false
	}
	return st, statePath, true
}

func openLockHandle(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), defaultDirPerm); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR, privateFilePerm)
}

func pingWatchState(st watchStateFile) bool {
	if st.Port <= 0 {
		return false
	}
	client := &http.Client{Timeout: watchPingTimeout}
	pingURL := buildLocalURL(st.Port, "/api/ping", st.Token)
	resp, err := client.Get(pingURL)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func isWatchLockHeld(deps Deps) bool {
	lockPath, err := deps.watchLockFile()
	if err != nil {
		return false
	}
	lockFile, acquired, lockErr := tryAcquireFileLock(lockPath)
	if lockErr != nil {
		return false
	}
	if acquired {
		releaseFileLock(lockFile)
		return false
	}
	return true
}

func isWatchStateAlive(st watchStateFile, deps Deps) bool {
	if st.Port > 0 && pingWatchState(st) {
		return true
	}
	if st.PID <= 0 || !isWatchProcessAlive(st.PID) {
		return false
	}
	return isWatchLockHeld(deps)
}

func readWatchPIDFile(deps Deps) int {
	pidPath, err := deps.watchPIDFile()
	if err != nil {
		return 0
	}
	raw, err := os.ReadFile(pidPath)
	if err != nil {
		return 0
	}
	pid, convErr := strconv.Atoi(strings.TrimSpace(string(raw)))
	if convErr != nil || pid <= 0 {
		return 0
	}
	return pid
}

func resolveOrphanWatchPID(stPID int, deps Deps) int {
	selfPID := os.Getpid()
	for _, cand := range []int{readWatchPIDFile(deps), stPID, findOrphanWatchWorkerPID()} {
		if cand > 0 && cand != selfPID && isWatchProcessAlive(cand) {
			return cand
		}
	}
	return 0
}

// IsWatcherRunning checks active clipboard watcher.
func IsWatcherRunning() bool {
	return IsWatcherRunningWithDeps(Deps{})
}

// IsWatcherRunningWithDeps checks active clipboard watcher using deps.
func IsWatcherRunningWithDeps(deps Deps) bool {
	st, _, ok := readWatchState(deps)
	if !ok {
		return false
	}
	return isWatchStateAlive(st, deps)
}

// LooksLikeEditMarkdown filters non-code clipboard text.
func LooksLikeEditMarkdown(text string) bool {
	if len(text) == 0 || len(text) > maxWatchClipboardBytes {
		return false
	}
	if strings.Contains(text, "```") || strings.Contains(text, "~~~") {
		return true
	}
	if strings.Contains(text, "<<<<<<<") && strings.Contains(text, ">>>>>>>") {
		return true
	}
	if strings.Contains(text, "--- ") && strings.Contains(text, "+++ ") && strings.Contains(text, "@@") {
		return true
	}
	return false
}

// FindRetaRootFromDir walks upward for .retasign.
func FindRetaRootFromDir(dir string) string {
	return FindRetaRootFromDirWithDeps(dir, Deps{})
}

// FindRetaRootFromDirWithDeps walks upward for signed project root.
func FindRetaRootFromDirWithDeps(dir string, deps Deps) string {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return ""
	}
	cur := resolveAbs(trimmed)
	for depth := 0; depth < maxAncestorDepth; depth++ {
		if deps.isProjectSigned(cur) {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return ""
}

func hashClipboardText(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func hudDimensions(preset string) (width, height int) {
	switch preset {
	case hudSizeSmall:
		return hudSmallWidth, hudSmallHeight
	case hudSizeLarge:
		return hudLargeWidth, hudLargeHeight
	default:
		return hudMedWidth, hudMedHeight
	}
}

func hudDimensionMap() map[string]map[string]int {
	return map[string]map[string]int{
		hudSizeSmall:  {"width": hudSmallWidth, "height": hudSmallHeight},
		hudSizeMedium: {"width": hudMedWidth, "height": hudMedHeight},
		hudSizeLarge:  {"width": hudLargeWidth, "height": hudLargeHeight},
	}
}

func loadHUDSizePref() string {
	return loadHUDSizePrefWithDeps(Deps{})
}

func isValidHUDSize(size string) bool {
	switch size {
	case hudSizeSmall, hudSizeMedium, hudSizeLarge:
		return true
	default:
		return false
	}
}

func normalizeHUDSize(size string) string {
	if isValidHUDSize(size) {
		return size
	}
	return hudSizeMedium
}

func loadHUDSizePrefWithDeps(deps Deps) string {
	cacheDir, err := deps.cacheDir()
	if err != nil {
		return hudSizeMedium
	}
	var prefs hudPrefs
	ok, readErr := readJSONFile(filepath.Join(cacheDir, hudPrefsFileName), &prefs)
	if readErr != nil || !ok {
		return hudSizeMedium
	}
	return normalizeHUDSize(prefs.Size)
}

func saveHUDSizePref(size string) error {
	return saveHUDSizePrefWithDeps(size, Deps{})
}

func saveHUDSizePrefWithDeps(size string, deps Deps) error {
	if !isValidHUDSize(size) {
		return fmt.Errorf("invalid HUD size preset: %s", size)
	}
	cacheDir, err := deps.cacheDir()
	if err != nil {
		return err
	}
	return writePrivateJSON(filepath.Join(cacheDir, hudPrefsFileName), hudPrefs{Size: size})
}

func selectMonitorRect(monitors []monitorRect, pref int) (monitorRect, bool) {
	if len(monitors) == 0 {
		return monitorRect{}, false
	}
	ordered := make([]monitorRect, len(monitors))
	copy(ordered, monitors)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].X != ordered[j].X {
			return ordered[i].X < ordered[j].X
		}
		return ordered[i].Y < ordered[j].Y
	})
	primaryIdx := 0
	for i, m := range ordered {
		if m.IsPrimary {
			primaryIdx = i
			break
		}
	}
	targetIdx := primaryIdx + pref
	if targetIdx < 0 || targetIdx >= len(ordered) {
		targetIdx = primaryIdx
	}
	return ordered[targetIdx], true
}

func computeHUDPosition(mon monitorRect, width, height int) (x, y int) {
	x = mon.X + mon.Width - width - hudMarginPx
	y = mon.Y + hudMarginPx
	if x < mon.X {
		x = mon.X
	}
	if y < mon.Y {
		y = mon.Y
	}
	return x, y
}

func findOpenRetaProjects(deps Deps) []string {
	dirs := findOpenTerminalDirs(deps.terminalsDir())
	seen := make(map[string]bool)
	var projects []string
	for _, d := range dirs {
		root := FindRetaRootFromDirWithDeps(d, deps)
		if root == "" || seen[root] {
			continue
		}
		seen[root] = true
		projects = append(projects, root)
	}
	sort.Strings(projects)
	return projects
}

func scoreWorkspaceAnalysis(analysis AnalyzeResult) int {
	score := analysis.Summary.Green*scoreGreenWeight +
		analysis.Summary.Yellow*scoreYellowWeight -
		analysis.Summary.Red*scoreRedPenalty
	for _, op := range analysis.Operations {
		if op.FileExists {
			score += scoreFileExistsBonus
		}
		if op.Method == MethodNewFile && op.FilePath != "" {
			score += scoreNewFileBonus
		}
	}
	return score
}

func hasActionableMatch(analysis AnalyzeResult) bool {
	if analysis.Summary.Green > 0 || analysis.Summary.Yellow > 0 || analysis.Summary.Blue > 0 {
		return true
	}
	for _, op := range analysis.Operations {
		if (op.Kind == OpWriteFile || op.Kind == OpDeleteFile) && strings.TrimSpace(op.FilePath) != "" && !op.Blocked {
			return true
		}
		if op.FileExists && !op.Blocked && op.CanApply && op.Score > 0 {
			return true
		}
	}
	return false
}

func selectBestProject(projects []string, rawOps []ParsedOp) (string, AnalyzeResult, bool) {
	return selectBestProjectWithDeps(projects, rawOps, Deps{})
}

func selectBestProjectWithDeps(projects []string, rawOps []ParsedOp, deps Deps) (string, AnalyzeResult, bool) {
	var bestRoot string
	var bestAnalysis AnalyzeResult
	bestScore := minActionableScore
	hasBest := false

	for _, root := range projects {
		analysis, err := AnalyzeWorkspaceWithDeps(root, rawOps, ScopeGlobal, deps)
		if err != nil {
			continue
		}
		if !hasActionableMatch(analysis) {
			continue
		}
		score := scoreWorkspaceAnalysis(analysis)
		if !hasBest || score > bestScore {
			bestRoot = root
			bestAnalysis = analysis
			bestScore = score
			hasBest = true
		}
	}
	return bestRoot, bestAnalysis, hasBest
}

func (wc *watchCoordinator) handleClipboardUpdate(isCopyEvent bool) {
	deps := wc.state.Deps
	if !deps.runtimeConfig().HUDEnabled {
		return
	}
	text, hash, ok := wc.readClipboardMarkdown(deps)
	if !ok {
		return
	}

	projects := wc.findOpenProjects(deps)
	evalKey := hash + "|" + strings.Join(projects, "\n")
	if wc.shouldSkipEvaluatedMarkdown(evalKey, isCopyEvent) {
		return
	}
	if len(projects) == 0 {
		wc.logOnce("no_proj:"+hash, "copied markdown ignored: no open .retasign project")
		return
	}

	rawOps := ParseMarkdown(text)
	if len(rawOps) == 0 {
		wc.logOnce("no_ops:"+hash, "copied markdown ignored: no edit blocks parsed")
		return
	}

	bestRoot, _, ok := selectBestProjectWithDeps(projects, rawOps, deps)
	if !ok {
		wc.logOnce("no_match:"+hash, "copied markdown ignored: no actionable match in %v", projects)
		return
	}

	sizePreset, token, shouldLaunch := wc.prepareHUDLaunch(text, hash, bestRoot, rawOps, projects, isCopyEvent)
	if !shouldLaunch {
		return
	}
	wc.activateHUDWindow(bestRoot, sizePreset, token, len(rawOps), deps)
}

func (wc *watchCoordinator) readClipboardMarkdown(deps Deps) (text, hash string, isMarkdown bool) {
	text, err := deps.readClipboard()
	if err != nil {
		wc.logOnce("clip_err:"+err.Error(), "clipboard read failed: %v", err)
		return "", "", false
	}
	hash = hashClipboardText(text)
	if LooksLikeEditMarkdown(text) {
		return text, hash, true
	}

	wc.mu.Lock()
	hasChanged := hash != wc.lastNonMDHash
	wc.lastNonMDHash = hash
	wc.lastEvalKey = ""
	wc.mu.Unlock()
	if hasChanged {
		wc.state.Lock()
		wc.state.DismissedHash = ""
		wc.state.Unlock()
	}
	return "", "", false
}

func (wc *watchCoordinator) shouldSkipEvaluatedMarkdown(evalKey string, isCopyEvent bool) bool {
	wc.mu.Lock()
	defer wc.mu.Unlock()
	if evalKey == wc.lastEvalKey && !isCopyEvent {
		return true
	}
	wc.lastEvalKey = evalKey
	wc.lastNonMDHash = ""
	wc.lastLogKey = ""
	return false
}

func (wc *watchCoordinator) prepareHUDLaunch(text, hash, bestRoot string, rawOps []ParsedOp, projects []string, isCopyEvent bool) (sizePreset, token string, shouldLaunch bool) {
	now := wc.now()
	wc.state.Lock()
	if !isCopyEvent && wc.state.DismissedHash == hash {
		wc.state.Unlock()
		return "", "", false
	}

	isSameActiveHUD := isCopyEvent &&
		wc.state.DismissedHash == "" &&
		!wc.state.LastHUDLaunch.IsZero() &&
		now.Sub(wc.state.LastHUDLaunch) < hudActiveGrace &&
		hashClipboardText(wc.state.Markdown) == hash
	if isSameActiveHUD && wc.state.HasActiveHUD {
		wc.state.Root = bestRoot
		wc.state.RawOps = rawOps
		wc.state.OpenProjects = projects
		wc.state.HUDTimerGen++
		wc.state.CachedHUDRev++
		wc.state.CachedHUDAnalysis = nil
		wc.state.lastHUDActivityAt = now
		wc.state.Unlock()
		wc.logf("resetting HUD countdown for %s (%d op(s))", bestRoot, len(rawOps))
		return "", "", false
	}

	wc.state.Root = bestRoot
	wc.state.Markdown = text
	wc.state.RawOps = rawOps
	wc.state.OpenProjects = projects
	wc.state.DismissedHash = ""
	wc.state.HasActiveHUD = true
	wc.state.HUDGeneration++
	wc.state.HUDTimerGen++
	wc.state.CachedHUDRev++
	wc.state.CachedHUDAnalysis = nil
	wc.state.LastHUDLaunch = now
	wc.state.lastHUDActivityAt = time.Time{}
	sizePreset = wc.state.HUDSizePreset
	token = wc.state.Token
	wc.state.Unlock()
	return sizePreset, token, true
}

func (wc *watchCoordinator) activateHUDWindow(bestRoot, sizePreset, token string, opCount int, deps Deps) {
	// Clear closed HUD undo history.
	if clearErr := ClearScopeHistoryWithDeps(ScopeHUD, deps); clearErr != nil {
		wc.logf("failed to clear HUD undo cache: %v", clearErr)
	}
	port, srvErr := wc.ensureHUDServerPort()
	if srvErr != nil {
		wc.state.Lock()
		wc.state.HasActiveHUD = false
		wc.state.Unlock()
		wc.logf("failed to start HUD server: %v", srvErr)
		return
	}
	hudURL := buildLocalURL(port, "/hud", token)
	wc.logf("launching HUD for %s (%d op(s)) on port %d", bestRoot, opCount, port)
	wc.launchHUD(hudURL, sizePreset, deps)

	wc.state.Lock()
	hudGen := wc.state.HUDGeneration
	wc.state.Unlock()
	wc.state.armHUDConnectWatchdog(hudGen)
}

func disableChromiumProfileTranslate(profileDir string) {
	prefsPath := filepath.Join(profileDir, "Default", "Preferences")
	prefs := make(map[string]any)
	if ok, err := readJSONFile(prefsPath, &prefs); err != nil || !ok {
		prefs = make(map[string]any)
	}
	prefs["translate"] = map[string]any{"enabled": false}
	prefs["translate_blocked_languages"] = []string{"en", "tr"}
	if err := writePrivateJSON(prefsPath, prefs); err != nil {
		warnf("saving Chromium preferences: %v", err)
	}
}

func buildChromiumHUDArgs(cfg hudWindowConfig, profileDir string) []string {
	args := []string{
		"--app=" + cfg.URL,
		fmt.Sprintf("--window-size=%d,%d", cfg.Width, cfg.Height),
		"--lang=en",
		"--disable-features=Translate,TranslateUI,LanguageDetection",
	}
	if cfg.HasPos {
		args = append(args, fmt.Sprintf("--window-position=%d,%d", cfg.WinX, cfg.WinY))
	}
	if profileDir != "" {
		args = append(args,
			"--user-data-dir="+profileDir,
			"--no-first-run",
			"--no-default-browser-check",
		)
	}
	return args
}

func launchChromiumHUD(cfg hudWindowConfig, deps Deps) bool {
	browserBin := findChromiumBrowser()
	if browserBin == "" {
		return false
	}
	profileDir := ""
	// Isolated profile enforces Chromium bounds.
	if cacheDir, err := deps.cacheDir(); err == nil {
		candidate := filepath.Join(cacheDir, hudProfileDirName)
		if mkErr := os.MkdirAll(candidate, defaultDirPerm); mkErr == nil {
			disableChromiumProfileTranslate(candidate)
			profileDir = candidate
		}
	}
	args := buildChromiumHUDArgs(cfg, profileDir)
	cmd := exec.Command(browserBin, args...)
	if err := cmd.Start(); err != nil {
		return false
	}
	go func() {
		_ = cmd.Wait()
	}()
	return true
}

func launchFirefoxHUD(hudURL string) bool {
	firefoxBin := findFirefoxBrowser()
	if firefoxBin == "" {
		return false
	}
	cmd := exec.Command(firefoxBin, "--new-window", hudURL)
	if err := cmd.Start(); err != nil {
		return false
	}
	go func() {
		_ = cmd.Wait()
	}()
	return true
}

func launchHUDWindow(hudURL, sizePreset string, deps Deps) {
	width, height := hudDimensions(sizePreset)
	rtCfg := deps.runtimeConfig()
	monitors, canPosition := detectMonitorWorkAreas()
	cfg := hudWindowConfig{URL: hudURL, Width: width, Height: height}
	if canPosition {
		if targetMon, ok := selectMonitorRect(monitors, rtCfg.HUDMonitor); ok {
			cfg.WinX, cfg.WinY = computeHUDPosition(targetMon, width, height)
			cfg.HasPos = true
		}
	}

	switch rtCfg.HUDBrowser {
	case HUDBrowserDefault:
		openBrowser(hudURL)
		return
	case HUDBrowserChrome:
		if launchChromiumHUD(cfg, deps) {
			return
		}
	case HUDBrowserSafari:
		if launchSafariHUD(cfg) {
			return
		}
	case HUDBrowserFirefox:
		if launchFirefoxHUD(hudURL) {
			return
		}
	default:
		if launchChromiumHUD(cfg, deps) {
			return
		}
		if launchSafariHUD(cfg) {
			return
		}
		if launchFirefoxHUD(hudURL) {
			return
		}
	}
	openBrowser(hudURL)
}

func findChromiumBrowser() string {
	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		candidates = []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"google-chrome",
			"chromium",
		}
	case "windows":
		pf := os.Getenv("ProgramFiles")
		pf86 := os.Getenv("ProgramFiles(x86)")
		localApp := os.Getenv("LOCALAPPDATA")
		candidates = []string{
			"chrome.exe",
			"msedge.exe",
			"brave.exe",
			filepath.Join(pf, "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(pf86, "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(localApp, "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(pf, "Microsoft", "Edge", "Application", "msedge.exe"),
			filepath.Join(pf86, "Microsoft", "Edge", "Application", "msedge.exe"),
			filepath.Join(localApp, "BraveSoftware", "Brave-Browser", "Application", "brave.exe"),
		}
	default:
		home, _ := homeDir()
		localFlatpak := ""
		if home != "" {
			localFlatpak = filepath.Join(home, ".local", "share", "flatpak", "exports", "bin")
		}
		candidates = []string{
			"google-chrome",
			"google-chrome-stable",
			"chromium",
			"chromium-browser",
			"microsoft-edge",
			"brave-browser",
			"vivaldi",
			"vivaldi-stable",
			"opera",
			"/var/lib/flatpak/exports/bin/com.google.Chrome",
			"/var/lib/flatpak/exports/bin/org.chromium.Chromium",
			"/var/lib/flatpak/exports/bin/com.brave.Browser",
			"/var/lib/flatpak/exports/bin/com.microsoft.Edge",
			"/snap/bin/chromium",
			"/snap/bin/brave",
		}
		if localFlatpak != "" {
			candidates = append(candidates,
				filepath.Join(localFlatpak, "com.google.Chrome"),
				filepath.Join(localFlatpak, "org.chromium.Chromium"),
				filepath.Join(localFlatpak, "com.brave.Browser"),
				filepath.Join(localFlatpak, "com.microsoft.Edge"),
			)
		}
	}
	return firstExistingExecutable(candidates)
}

func findFirefoxBrowser() string {
	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		candidates = []string{
			"/Applications/Firefox.app/Contents/MacOS/firefox",
			"firefox",
		}
	case "windows":
		pf := os.Getenv("ProgramFiles")
		pf86 := os.Getenv("ProgramFiles(x86)")
		localApp := os.Getenv("LOCALAPPDATA")
		candidates = []string{
			"firefox.exe",
			filepath.Join(pf, "Mozilla Firefox", "firefox.exe"),
			filepath.Join(pf86, "Mozilla Firefox", "firefox.exe"),
			filepath.Join(localApp, "Mozilla Firefox", "firefox.exe"),
		}
	default:
		home, _ := homeDir()
		localFlatpak := ""
		if home != "" {
			localFlatpak = filepath.Join(home, ".local", "share", "flatpak", "exports", "bin")
		}
		candidates = []string{
			"firefox",
			"firefox-esr",
			"/var/lib/flatpak/exports/bin/org.mozilla.firefox",
			"/snap/bin/firefox",
		}
		if localFlatpak != "" {
			candidates = append(candidates, filepath.Join(localFlatpak, "org.mozilla.firefox"))
		}
	}
	return firstExistingExecutable(candidates)
}

func firstExistingExecutable(candidates []string) string {
	for _, cand := range candidates {
		if cand == "" {
			continue
		}
		if filepath.IsAbs(cand) {
			if info, err := os.Stat(cand); err == nil && !info.IsDir() {
				return cand
			}
			continue
		}
		if resolved, err := exec.LookPath(cand); err == nil {
			return resolved
		}
	}
	return ""
}

func writeWatchState(port int, token string, deps Deps) (string, error) {
	statePath, err := deps.watchStateFile()
	if err != nil {
		return "", err
	}
	err = writePrivateJSON(statePath, watchStateFile{
		PID:   os.Getpid(),
		Port:  port,
		Token: token,
	})
	if err != nil {
		return "", err
	}
	return statePath, nil
}

// RunWatch monitors clipboard for projects.
func RunWatch() error {
	return RunWatchWithDeps(Deps{})
}

// RunWatchWithDeps monitors clipboard for projects using deps.
func RunWatchWithDeps(deps Deps) error {
	lockPath, err := deps.watchLockFile()
	if err != nil {
		return err
	}
	lockFile, acquired, lockErr := tryAcquireFileLock(lockPath)
	if lockErr != nil {
		return fmt.Errorf("acquiring watcher lock: %w", lockErr)
	}
	if !acquired {
		deps.notifyOK("Clipboard watcher is already running.")
		return nil
	}
	defer releaseFileLock(lockFile)

	if pidPath, pidErr := deps.watchPIDFile(); pidErr == nil {
		if writeErr := writePrivateFile(pidPath, []byte(strconv.Itoa(os.Getpid())+"\n")); writeErr == nil {
			defer func() {
				if readWatchPIDFile(deps) == os.Getpid() {
					_ = os.Remove(pidPath)
				}
			}()
		}
	}

	token, err := GenerateSessionToken()
	if err != nil {
		return err
	}

	statePath, err := writeWatchState(0, token, deps)
	if err != nil {
		return err
	}
	defer func() {
		if st, _, ok := readWatchState(deps); ok && st.PID == os.Getpid() {
			_ = os.Remove(statePath)
		}
	}()

	_ = ClearScopeHistoryWithDeps(ScopeHUD, deps)
	state := &serverState{
		Token:         token,
		IsWatchMode:   true,
		HUDSizePreset: loadHUDSizePrefWithDeps(deps),
		Deps:          deps,
		ShutdownSig:   make(chan struct{}),
	}
	coord := &watchCoordinator{state: state}
	state.OnIdleClose = coord.scheduleIdleServerStop
	state.OnActivity = coord.cancelIdleServerStop
	defer coord.stopServerNow()

	deps.notifyOK(fmt.Sprintf("Clipboard HUD watcher active (on-demand port, monitor: %d)", deps.runtimeConfig().HUDMonitor))
	deps.notifyDim("Triggers only when a .retasign project is open in a terminal. Press Ctrl+C to stop.")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		select {
		case <-state.ShutdownSig:
			stop()
		case <-ctx.Done():
		}
	}()

	go func() {
		ticker := time.NewTicker(watchIdentityCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !isWatchIdentityValid(lockPath, lockFile, deps) {
					coord.logf("Watcher lock or PID superseded; shutting down.")
					stop()
					return
				}
			}
		}
	}()

	if clipText, clipErr := deps.readClipboard(); clipErr == nil {
		projects := findOpenRetaProjects(deps)
		hash := hashClipboardText(clipText)
		if LooksLikeEditMarkdown(clipText) {
			coord.lastEvalKey = hash + "|" + strings.Join(projects, "\n")
		} else {
			coord.lastNonMDHash = hash
		}
	}

	return watchClipboardEvents(ctx, coord.handleClipboardUpdate)
}

func openWatchLogFile(deps Deps) (*os.File, error) {
	logPath, err := deps.watchLogFile()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(logPath), defaultDirPerm); err != nil {
		return nil, fmt.Errorf("creating log dir: %w", err)
	}
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if info, statErr := os.Stat(logPath); statErr == nil && info.Size() > maxWatchLogBytes {
		flags = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	}
	f, err := os.OpenFile(logPath, flags, watchLogPerm)
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", logPath, err)
	}
	return f, nil
}

// StartBackgroundWatch launches detached clipboard watcher.
func StartBackgroundWatch(shouldWaitReady bool) (pid int, isStarted bool, err error) {
	return StartBackgroundWatchWithDeps(shouldWaitReady, Deps{})
}

// StartWatcher launches detached clipboard watcher.
func StartWatcher(shouldWaitReady bool, deps Deps) (pid int, isStarted bool, err error) {
	return StartBackgroundWatchWithDeps(shouldWaitReady, deps)
}

// StopWatcher stops running clipboard watcher.
func StopWatcher(deps Deps) (isStopped bool, pid int, err error) {
	return StopBackgroundWatchWithDeps(deps)
}

// WatcherStatus returns current watcher status.
func WatcherStatus(deps Deps) WatchStatus {
	return GetWatchStatusWithDeps(deps)
}

// StartBackgroundWatchWithDeps launches detached clipboard watcher using deps.
func StartBackgroundWatchWithDeps(shouldWaitReady bool, deps Deps) (pid int, isStarted bool, err error) {
	startLockPath, lockPathErr := deps.watchStartLockFile()
	if lockPathErr == nil {
		startLock, lockErr := acquireBlockingFileLock(startLockPath)
		if lockErr != nil {
			return 0, false, fmt.Errorf("acquiring watcher start lock: %w", lockErr)
		}
		defer releaseFileLock(startLock)
	}

	if st, statePath, ok := readWatchState(deps); ok {
		if isWatchStateAlive(st, deps) {
			return st.PID, false, nil
		}
		cleanupOrphanWatcher(resolveOrphanWatchPID(st.PID, deps), deps)
		_ = os.Remove(statePath)
		if pidPath, pidErr := deps.watchPIDFile(); pidErr == nil {
			_ = os.Remove(pidPath)
		}
	} else if isWatchLockHeld(deps) {
		if existingPID, ready, _ := waitUntilWatchReady(deps, 0, watchOrphanWaitTimeout); ready {
			return existingPID, false, nil
		}
		if orphanPID := resolveOrphanWatchPID(0, deps); orphanPID > 0 {
			cleanupOrphanWatcher(orphanPID, deps)
			if pidPath, pidErr := deps.watchPIDFile(); pidErr == nil {
				_ = os.Remove(pidPath)
			}
		}
		if isWatchLockHeld(deps) {
			return 0, false, fmt.Errorf("watcher lock is already held without active state")
		}
	}

	childPID, err := spawnDetachedWatchProcess(deps)
	if err != nil {
		return 0, false, err
	}
	if !shouldWaitReady {
		return childPID, true, nil
	}

	if stPID, ready, logTail := waitUntilWatchReady(deps, childPID, watchReadyTimeout); ready {
		return stPID, true, nil
	} else {
		logPath, logErr := deps.watchLogFile()
		if logTail != "" {
			return childPID, true, fmt.Errorf("background watcher did not become ready: %s", logTail)
		}
		if logErr != nil {
			return childPID, true, fmt.Errorf("background watcher did not become ready (%w)", logErr)
		}
		return childPID, true, fmt.Errorf("background watcher did not become ready (check %s)", logPath)
	}
}

func cleanupOrphanWatcher(pid int, deps Deps) {
	if pid <= 0 || pid == os.Getpid() || !isWatchProcessAlive(pid) || !isWatchLockHeld(deps) {
		return
	}
	_ = terminateWatchPID(pid)
	if waitUntilCondition(watchStopTimeout, func() bool { return !isWatchProcessAlive(pid) && !isWatchLockHeld(deps) }) {
		return
	}
	_ = forceKillWatchPID(pid)
	_ = waitUntilCondition(watchStopTimeout, func() bool { return !isWatchProcessAlive(pid) && !isWatchLockHeld(deps) })
}

func readWatchLogTail(deps Deps) string {
	logPath, err := deps.watchLogFile()
	if err != nil {
		return ""
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		return ""
	}
	if len(raw) > maxWatchLogTailBytes {
		raw = raw[len(raw)-maxWatchLogTailBytes:]
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line != "" {
			return line
		}
	}
	return ""
}

func spawnDetachedWatchProcess(deps Deps) (int, error) {
	exePath, err := os.Executable()
	if err != nil {
		return 0, fmt.Errorf("resolving reta executable: %w", err)
	}
	logFile, err := openWatchLogFile(deps)
	if err != nil {
		return 0, err
	}

	cmd := exec.Command(exePath, deps.workerArgs()...)
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	configureDetachedCmd(cmd)

	if startErr := cmd.Start(); startErr != nil {
		_ = logFile.Close()
		return 0, fmt.Errorf("starting background watcher: %w", startErr)
	}
	childPID := cmd.Process.Pid
	_ = logFile.Close()
	_ = cmd.Process.Release()
	return childPID, nil
}

func waitUntilWatchReady(deps Deps, childPID int, timeout time.Duration) (int, bool, string) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if st, _, ok := readWatchState(deps); ok && isWatchStateAlive(st, deps) {
			return st.PID, true, ""
		}
		if childPID > 0 && !isWatchProcessAlive(childPID) {
			if st, _, ok := readWatchState(deps); ok && isWatchStateAlive(st, deps) {
				return st.PID, true, ""
			}
			return 0, false, readWatchLogTail(deps)
		}
		time.Sleep(watchReadyPollInterval)
	}
	return 0, false, readWatchLogTail(deps)
}

// StopBackgroundWatch stops running clipboard watcher.
func StopBackgroundWatch() (isStopped bool, pid int, err error) {
	return StopBackgroundWatchWithDeps(Deps{})
}

// StopBackgroundWatchWithDeps stops running clipboard watcher using deps.
func StopBackgroundWatchWithDeps(deps Deps) (isStopped bool, pid int, err error) {
	return stopBackgroundWatchWithClient(deps, &http.Client{Timeout: watchStopTimeout})
}

func isWatcherStoppedForPID(st watchStateFile, deps Deps) bool {
	if st.PID <= 0 || st.PID == os.Getpid() {
		return !isWatchStateAlive(st, deps)
	}
	return !isWatchProcessAlive(st.PID) && !isWatchLockHeld(deps)
}

func cleanupWatchFiles(statePath string, deps Deps) {
	if statePath != "" {
		_ = os.Remove(statePath)
	}
	if pidPath, err := deps.watchPIDFile(); err == nil {
		_ = os.Remove(pidPath)
	}
}

func stopWatcherByPID(pid int, statePath string, deps Deps) (bool, int, error) {
	if pid <= 0 || pid == os.Getpid() || !isWatchProcessAlive(pid) {
		cleanupWatchFiles(statePath, deps)
		return false, 0, nil
	}
	if killErr := terminateWatchPID(pid); killErr != nil && isWatchProcessAlive(pid) {
		return false, pid, fmt.Errorf("stopping watcher PID %d: %w", pid, killErr)
	}
	if !waitUntilCondition(watchStopTimeout, func() bool { return !isWatchProcessAlive(pid) && !isWatchLockHeld(deps) }) {
		_ = forceKillWatchPID(pid)
		if !waitUntilCondition(watchStopTimeout, func() bool { return !isWatchProcessAlive(pid) && !isWatchLockHeld(deps) }) {
			return false, pid, fmt.Errorf("watcher PID %d did not exit", pid)
		}
	}
	cleanupWatchFiles(statePath, deps)
	return true, pid, nil
}

func isWatchIdentityValid(lockPath string, lockFile *os.File, deps Deps) bool {
	if lockFile == nil {
		return false
	}
	fileInfo, fileErr := lockFile.Stat()
	pathInfo, pathErr := os.Stat(lockPath)
	if fileErr != nil || pathErr != nil || !os.SameFile(fileInfo, pathInfo) {
		return false
	}
	selfPID := os.Getpid()
	if pid := readWatchPIDFile(deps); pid > 0 && pid != selfPID {
		return false
	}
	if st, _, ok := readWatchState(deps); ok && st.PID > 0 && st.PID != selfPID {
		return false
	}
	return true
}

func stopRemainingLockHolders(primaryPID int, statePath string, deps Deps) bool {
	stoppedAny := false
	for _, pid := range findOrphanWatchWorkerPIDs() {
		if !isWatchLockHeld(deps) {
			break
		}
		if pid <= 0 || pid == os.Getpid() || pid == primaryPID || !isWatchProcessAlive(pid) {
			continue
		}
		if stopped, _, _ := stopWatcherByPID(pid, statePath, deps); stopped {
			stoppedAny = true
		}
	}
	return stoppedAny
}

func stopBackgroundWatchWithClient(deps Deps, client *http.Client) (isStopped bool, pid int, err error) {
	st, statePath, ok := readWatchState(deps)
	if !ok {
		if isWatchLockHeld(deps) {
			stopped, orphanPID, stopErr := stopWatcherByPID(resolveOrphanWatchPID(0, deps), statePath, deps)
			if stopErr == nil && isWatchLockHeld(deps) && stopRemainingLockHolders(orphanPID, statePath, deps) {
				stopped = true
			}
			return stopped, orphanPID, stopErr
		}
		cleanupWatchFiles(statePath, deps)
		return false, 0, nil
	}
	if !isWatchStateAlive(st, deps) {
		if isWatchLockHeld(deps) || (st.PID > 0 && st.PID != os.Getpid() && isWatchProcessAlive(st.PID)) {
			stopped, orphanPID, stopErr := stopWatcherByPID(resolveOrphanWatchPID(st.PID, deps), statePath, deps)
			if stopErr == nil && isWatchLockHeld(deps) && stopRemainingLockHolders(orphanPID, statePath, deps) {
				stopped = true
			}
			return stopped, orphanPID, stopErr
		}
		cleanupWatchFiles(statePath, deps)
		return false, 0, nil
	}

	if st.Port > 0 {
		requestWatchHTTPShutdown(st, client)
		if waitUntilCondition(watchStopTimeout, func() bool { return isWatcherStoppedForPID(st, deps) }) {
			cleanupWatchFiles(statePath, deps)
			return true, st.PID, nil
		}
	}

	targetPID := st.PID
	if targetPID <= 0 || targetPID == os.Getpid() {
		targetPID = resolveOrphanWatchPID(0, deps)
	}
	return stopWatcherByPID(targetPID, statePath, deps)
}

func requestWatchHTTPShutdown(st watchStateFile, client *http.Client) {
	if client == nil {
		return
	}
	stopURL := buildLocalURL(st.Port, "/api/hud/shutdown", st.Token)
	req, reqErr := http.NewRequest(http.MethodPost, stopURL, nil)
	if reqErr != nil {
		return
	}
	if resp, doErr := client.Do(req); doErr == nil {
		_ = resp.Body.Close()
	}
}

func waitUntilCondition(timeout time.Duration, check func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if check() {
			return true
		}
		time.Sleep(watchReadyPollInterval)
	}
	return false
}

// PrintWatchStatus prints watcher runtime status.
func PrintWatchStatus() {
	PrintWatchStatusWithDeps(Deps{})
}

// PrintWatchStatusWithDeps prints watcher runtime status using deps.
func PrintWatchStatusWithDeps(deps Deps) {
	st := GetWatchStatusWithDeps(deps)
	hudState := "off"
	if st.HUDEnabled {
		hudState = "on"
	}
	if st.IsRunning {
		if st.Port > 0 {
			deps.notifyOK(fmt.Sprintf("Clipboard HUD watcher is running (PID %d, port %d, config hud=%s, monitor=%d)",
				st.PID, st.Port, hudState, st.Monitor))
		} else {
			deps.notifyOK(fmt.Sprintf("Clipboard HUD watcher is running (PID %d, idle/no open port, config hud=%s, monitor=%d)",
				st.PID, hudState, st.Monitor))
		}
	} else {
		deps.notifyDim(fmt.Sprintf("Clipboard HUD watcher is stopped (config hud=%s, monitor=%d)",
			hudState, st.Monitor))
	}
	if st.LogPath != "" {
		deps.notifyDim(fmt.Sprintf("Log: %s", st.LogPath))
	}
}

// GetWatchStatusWithDeps returns current watcher status.
func GetWatchStatusWithDeps(deps Deps) WatchStatus {
	rtCfg := deps.runtimeConfig()
	status := WatchStatus{
		HUDEnabled: rtCfg.HUDEnabled,
		Monitor:    rtCfg.HUDMonitor,
	}
	if st, _, hasFile := readWatchState(deps); hasFile && isWatchStateAlive(st, deps) {
		status.IsRunning = true
		status.PID = st.PID
		status.Port = st.Port
	}
	if logPath, err := deps.watchLogFile(); err == nil {
		status.LogPath = displayPath(logPath)
	}
	return status
}
