package apply

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	loopbackBindAddr         = loopbackHost + ":0"
	serverReadTimeout        = 60 * time.Second
	serverWriteTimeout       = 5 * time.Minute
	readHeaderTimeout        = 5 * time.Second
	maxRequestBodyBytes      = 16 * 1024 * 1024
	shutdownGraceDelay       = 200 * time.Millisecond
	beaconCloseDelay         = 1500 * time.Millisecond
	hudActiveGrace           = 2 * time.Second
	hudAnalysisCacheTTL      = 3 * time.Second
	webInitialConnectTimeout = 45 * time.Second
	hudConnectTimeout        = 20 * time.Second
	fullUIConnectTimeout     = 20 * time.Second
	streamDisconnectGrace    = 5 * time.Second
	sseKeepaliveInterval     = 25 * time.Second
)

//go:embed web/index.html web/styles.css web/common.js web/app.js web/hud.html web/hud.css web/hud.js
var webFS embed.FS

type serverState struct {
	sync.Mutex
	ioMu              sync.Mutex
	Root              string
	Port              int
	Token             string
	Markdown          string
	RawOps            []ParsedOp
	WebRoot           string
	WebMarkdown       string
	WebRawOps         []ParsedOp
	IsWatchMode       bool
	HasActiveHUD      bool
	HasActiveFullUI   bool
	OpenProjects      []string
	DismissedHash     string
	HUDGeneration     uint64
	HUDTimerGen       uint64
	LastHUDLaunch     time.Time
	HUDSizePreset     string
	CachedHUDAnalysis *AnalyzeResult
	CachedHUDRoot     string
	CachedHUDGen      uint64
	CachedHUDRev      uint64
	CachedHUDAt       time.Time
	OnIdleClose       func(delay time.Duration)
	OnActivity        func()
	OpenBrowser       func(string)
	Deps              Deps
	ShutdownSig       chan struct{}
	closeOnce         sync.Once
	closeTimer        *time.Timer
	hasWebConnected   bool
	activeWebClients  map[string]time.Time
	activeWebStreams  int
	activeHUDStreams  int
	lastWebActivityAt time.Time
	lastHUDActivityAt time.Time
	webWatchdogTimer  *time.Timer
	hudWatchdogTimer  *time.Timer
	fullUIWatchdogTmr *time.Timer
	hudCloseTimer     *time.Timer
	webCloseTimer     *time.Timer
	serverGen         uint64
	serverStopCh      chan struct{}
	StreamGrace       time.Duration
	ConnectTimeout    time.Duration
}

type hudProjectItem struct {
	Root string `json:"root"`
	Name string `json:"name"`
}

func (s *serverState) openBrowserURL(rawURL string) {
	if s.OpenBrowser != nil {
		s.OpenBrowser(rawURL)
		return
	}
	openBrowser(rawURL)
}

func (s *serverState) invalidateHUDCacheLocked() {
	s.CachedHUDRev++
	s.CachedHUDAnalysis = nil
}

func (s *serverState) storeCachedHUDAnalysisLocked(root string, gen, rev uint64, analysis AnalyzeResult) {
	if s.Root != root || s.HUDGeneration != gen || s.CachedHUDRev != rev {
		return
	}
	copyVal := analysis
	s.CachedHUDAnalysis = &copyVal
	s.CachedHUDRoot = root
	s.CachedHUDGen = gen
	s.CachedHUDAt = time.Now()
}

func stopTimer(tmr **time.Timer) {
	if *tmr != nil {
		(*tmr).Stop()
		*tmr = nil
	}
}

func (s *serverState) streamGraceDuration() time.Duration {
	if s.StreamGrace > 0 {
		return s.StreamGrace
	}
	return streamDisconnectGrace
}

func (s *serverState) connectTimeoutDuration(fallback time.Duration) time.Duration {
	if s.ConnectTimeout > 0 {
		return s.ConnectTimeout
	}
	return fallback
}

func (s *serverState) stopTimersLocked() {
	stopTimer(&s.closeTimer)
	stopTimer(&s.webWatchdogTimer)
	stopTimer(&s.hudWatchdogTimer)
	stopTimer(&s.fullUIWatchdogTmr)
	stopTimer(&s.hudCloseTimer)
	stopTimer(&s.webCloseTimer)
}

func (s *serverState) markWebActivityLocked(clientID string) {
	s.hasWebConnected = true
	s.lastWebActivityAt = time.Now()
	stopTimer(&s.closeTimer)
	stopTimer(&s.webWatchdogTimer)
	stopTimer(&s.fullUIWatchdogTmr)
	stopTimer(&s.webCloseTimer)
	if clientID != "" {
		if s.activeWebClients == nil {
			s.activeWebClients = make(map[string]time.Time)
		}
		s.activeWebClients[clientID] = s.lastWebActivityAt
	}
}

func (s *serverState) markHUDActivityLocked() {
	s.lastHUDActivityAt = time.Now()
	stopTimer(&s.hudWatchdogTimer)
	stopTimer(&s.hudCloseTimer)
}

func (s *serverState) cancelPendingClose() {
	s.Lock()
	defer s.Unlock()
	stopTimer(&s.closeTimer)
}

func (s *serverState) scheduleClose(delay time.Duration) {
	s.Lock()
	defer s.Unlock()
	stopTimer(&s.closeTimer)
	s.closeTimer = time.AfterFunc(delay, func() {
		s.closeOnce.Do(func() {
			close(s.ShutdownSig)
		})
	})
}

func (s *serverState) armWebInitialWatchdog() {
	timeout := s.connectTimeoutDuration(webInitialConnectTimeout)
	s.Lock()
	stopTimer(&s.webWatchdogTimer)
	s.webWatchdogTimer = time.AfterFunc(timeout, func() {
		s.Lock()
		shouldClose := !s.hasWebConnected && s.activeWebStreams == 0
		s.Unlock()
		if shouldClose {
			warnf("Web UI client did not connect within %s; closing session.", timeout)
			s.closeOnce.Do(func() {
				close(s.ShutdownSig)
			})
		}
	})
	s.Unlock()
}

func (s *serverState) armHUDConnectWatchdog(gen uint64) {
	timeout := s.connectTimeoutDuration(hudConnectTimeout)
	s.Lock()
	if !s.IsWatchMode || s.OnIdleClose == nil {
		s.Unlock()
		return
	}
	stopTimer(&s.hudWatchdogTimer)
	s.hudWatchdogTimer = time.AfterFunc(timeout, func() {
		s.Lock()
		if !s.IsWatchMode || !s.HasActiveHUD || s.HUDGeneration != gen || s.activeHUDStreams > 0 ||
			(!s.lastHUDActivityAt.IsZero() && time.Since(s.lastHUDActivityAt) < timeout) {
			s.Unlock()
			return
		}
		s.HasActiveHUD = false
		s.DismissedHash = hashClipboardText(s.Markdown)
		s.invalidateHUDCacheLocked()
		shouldClose := !s.HasActiveFullUI
		onIdle := s.OnIdleClose
		s.Unlock()
		if shouldClose && onIdle != nil {
			onIdle(shutdownGraceDelay)
		}
	})
	s.Unlock()
}

func (s *serverState) armFullUIConnectWatchdog(srvGen uint64) {
	timeout := s.connectTimeoutDuration(fullUIConnectTimeout)
	s.Lock()
	if !s.IsWatchMode || s.OnIdleClose == nil {
		s.Unlock()
		return
	}
	stopTimer(&s.fullUIWatchdogTmr)
	s.fullUIWatchdogTmr = time.AfterFunc(timeout, func() {
		s.Lock()
		if !s.IsWatchMode || !s.HasActiveFullUI || s.serverGen != srvGen || s.activeWebStreams > 0 ||
			(!s.lastWebActivityAt.IsZero() && time.Since(s.lastWebActivityAt) < timeout) {
			s.Unlock()
			return
		}
		s.HasActiveFullUI = false
		shouldClose := !s.HasActiveHUD
		onIdle := s.OnIdleClose
		s.Unlock()
		if shouldClose && onIdle != nil {
			onIdle(shutdownGraceDelay)
		}
	})
	s.Unlock()
}

func (s *serverState) expireDisconnectedHUD(gen uint64) {
	grace := s.streamGraceDuration()
	s.Lock()
	if !s.IsWatchMode || !s.HasActiveHUD || s.HUDGeneration != gen || s.activeHUDStreams > 0 {
		s.Unlock()
		return
	}
	if !s.lastHUDActivityAt.IsZero() {
		if elapsed := time.Since(s.lastHUDActivityAt); elapsed < grace {
			remaining := grace - elapsed
			stopTimer(&s.hudCloseTimer)
			s.hudCloseTimer = time.AfterFunc(remaining, func() {
				s.expireDisconnectedHUD(gen)
			})
			s.Unlock()
			return
		}
	}
	s.HasActiveHUD = false
	s.DismissedHash = hashClipboardText(s.Markdown)
	s.invalidateHUDCacheLocked()
	shouldClose := !s.HasActiveFullUI
	onIdle := s.OnIdleClose
	deps := s.Deps
	s.Unlock()
	if clearErr := ClearScopeHistoryWithDeps(ScopeHUD, deps); clearErr != nil {
		warnf("%v", clearErr)
	}
	if shouldClose && onIdle != nil {
		onIdle(shutdownGraceDelay)
	}
}

func (s *serverState) expireDisconnectedWeb(srvGen uint64) {
	grace := s.streamGraceDuration()
	s.Lock()
	if !s.IsWatchMode || !s.HasActiveFullUI || s.serverGen != srvGen || s.activeWebStreams > 0 {
		s.Unlock()
		return
	}
	if !s.lastWebActivityAt.IsZero() {
		if elapsed := time.Since(s.lastWebActivityAt); elapsed < grace {
			remaining := grace - elapsed
			stopTimer(&s.webCloseTimer)
			s.webCloseTimer = time.AfterFunc(remaining, func() {
				s.expireDisconnectedWeb(srvGen)
			})
			s.Unlock()
			return
		}
	}
	s.HasActiveFullUI = false
	shouldClose := !s.HasActiveHUD
	onIdle := s.OnIdleClose
	s.Unlock()
	if shouldClose && onIdle != nil {
		onIdle(shutdownGraceDelay)
	}
}

func (s *serverState) onStreamDisconnect(scope string, streamGen uint64, clientID string) {
	grace := s.streamGraceDuration()
	s.Lock()
	defer s.Unlock()

	if scope == ScopeHUD {
		if s.activeHUDStreams > 0 {
			s.activeHUDStreams--
		}
		if s.IsWatchMode && s.activeHUDStreams == 0 && s.HasActiveHUD && streamGen == s.HUDGeneration {
			stopTimer(&s.hudCloseTimer)
			s.hudCloseTimer = time.AfterFunc(grace, func() {
				s.expireDisconnectedHUD(streamGen)
			})
		}
		return
	}

	if s.activeWebStreams > 0 {
		s.activeWebStreams--
	}
	if clientID != "" && s.activeWebClients != nil {
		delete(s.activeWebClients, clientID)
	}
	if s.activeWebStreams > 0 {
		return
	}
	if s.IsWatchMode {
		if s.HasActiveFullUI {
			srvGen := s.serverGen
			stopTimer(&s.webCloseTimer)
			s.webCloseTimer = time.AfterFunc(grace, func() {
				s.expireDisconnectedWeb(srvGen)
			})
		}
		return
	}
	if s.closeTimer == nil {
		s.closeTimer = time.AfterFunc(grace, func() {
			s.Lock()
			stillEmpty := s.activeWebStreams == 0
			s.Unlock()
			if stillEmpty {
				s.closeOnce.Do(func() {
					close(s.ShutdownSig)
				})
			}
		})
	}
}

func openBrowser(rawURL string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", rawURL)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL)
	default:
		cmd = exec.Command("xdg-open", rawURL)
	}
	if err := cmd.Start(); err != nil {
		warnf("could not open browser: %v", err)
	}
}

// StartInteractiveUI starts local web UI.
func StartInteractiveUI(root, initialMarkdown string) error {
	return StartInteractiveUIWithDeps(root, initialMarkdown, Deps{})
}

// StartInteractiveUIWithDeps starts local web UI with deps.
func StartInteractiveUIWithDeps(root, initialMarkdown string, deps Deps) error {
	if clearErr := ClearScopeHistoryWithDeps(ScopeWeb, deps); clearErr != nil {
		warnf("%v", clearErr)
	}

	token, err := GenerateSessionToken()
	if err != nil {
		return err
	}

	listener, err := net.Listen("tcp", loopbackBindAddr)
	if err != nil {
		return fmt.Errorf("binding local server: %w", err)
	}
	defer func() {
		_ = listener.Close()
	}()

	port := listener.Addr().(*net.TCPAddr).Port
	state := &serverState{
		Root:             root,
		Port:             port,
		Token:            token,
		Markdown:         initialMarkdown,
		Deps:             deps,
		ShutdownSig:      make(chan struct{}),
		activeWebClients: make(map[string]time.Time),
	}

	srv := &http.Server{
		Handler:           newServerMux(state),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       serverReadTimeout,
		WriteTimeout:      serverWriteTimeout,
	}

	go func() {
		if serveErr := srv.Serve(listener); serveErr != nil && serveErr != http.ErrServerClosed {
			infof("Web server stopped: %v", serveErr)
			state.closeOnce.Do(func() {
				close(state.ShutdownSig)
			})
		}
	}()

	state.armWebInitialWatchdog()

	appURL := buildLocalURL(port, "/", token)
	infof("Web UI running at: %s", appURL)
	openBrowser(appURL)

	sigCtx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSig()

	select {
	case <-state.ShutdownSig:
	case <-sigCtx.Done():
		state.closeOnce.Do(func() {
			close(state.ShutdownSig)
		})
	}
	state.Lock()
	state.stopTimersLocked()
	state.Unlock()
	_ = srv.Close()
	return nil
}

func newServerMux(state *serverState) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/", state.handleIndex)
	mux.HandleFunc("/hud", state.handleHUD)
	mux.HandleFunc("/styles.css", handleStaticAsset("web/styles.css", "text/css; charset=utf-8"))
	mux.HandleFunc("/common.js", handleStaticAsset("web/common.js", "application/javascript; charset=utf-8"))
	mux.HandleFunc("/app.js", handleStaticAsset("web/app.js", "application/javascript; charset=utf-8"))
	mux.HandleFunc("/hud.css", handleStaticAsset("web/hud.css", "text/css; charset=utf-8"))
	mux.HandleFunc("/hud.js", handleStaticAsset("web/hud.js", "application/javascript; charset=utf-8"))
	mux.HandleFunc("/api/ping", state.handleAPIPing)
	mux.HandleFunc("/api/events", state.handleAPIEvents)
	mux.HandleFunc("/api/analyze", state.handleAPIAnalyze)
	mux.HandleFunc("/api/clipboard", state.handleAPIClipboard)
	mux.HandleFunc("/api/apply", state.handleAPIApply)
	mux.HandleFunc("/api/open", state.handleAPIOpen)
	mux.HandleFunc("/api/undo", state.handleAPIUndo)
	mux.HandleFunc("/api/redo", state.handleAPIRedo)
	mux.HandleFunc("/api/close", state.handleAPIClose)
	mux.HandleFunc("/api/hud/state", state.handleAPIHUDState)
	mux.HandleFunc("/api/hud/project", state.handleAPIHUDProject)
	mux.HandleFunc("/api/hud/size", state.handleAPIHUDSize)
	mux.HandleFunc("/api/hud/open-full", state.handleAPIHUDOpenFull)
	mux.HandleFunc("/api/hud/dismiss", state.handleAPIHUDDismiss)
	mux.HandleFunc("/api/hud/shutdown", state.handleAPIHUDShutdown)
	return mux
}

func (s *serverState) checkToken(r *http.Request) bool {
	t := r.URL.Query().Get("token")
	if t == "" {
		t = r.Header.Get("X-Reta-Token")
	}
	return subtle.ConstantTimeCompare([]byte(t), []byte(s.Token)) == 1
}

func writeRequestError(w http.ResponseWriter, r *http.Request, status int, msg string) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeJSONError(w, status, msg)
		return
	}
	http.Error(w, msg, status)
}

func (s *serverState) authorizeRequest(w http.ResponseWriter, r *http.Request, allowedMethod string) bool {
	if allowedMethod != "" && r.Method != allowedMethod {
		writeRequestError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
		return false
	}
	if !s.checkToken(r) {
		writeRequestError(w, r, http.StatusUnauthorized, "Unauthorized")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		warnf("encoding JSON response: %v", err)
	}
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeNoStoreContent(w http.ResponseWriter, contentType string, body []byte) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(body)
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any, allowEmpty bool) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	err := json.NewDecoder(r.Body).Decode(dst)
	if err != nil {
		if allowEmpty && errors.Is(err, io.EOF) {
			return true
		}
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "Request body too large")
			return false
		}
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return false
	}
	return true
}

func handleStaticAsset(assetPath, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		assetBytes, err := webFS.ReadFile(assetPath)
		if err != nil {
			http.Error(w, "Asset not found", http.StatusNotFound)
			return
		}
		writeNoStoreContent(w, contentType, assetBytes)
	}
}

func (s *serverState) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if !s.authorizeRequest(w, r, "") {
		return
	}
	s.Lock()
	s.markWebActivityLocked("")
	if s.IsWatchMode {
		s.HasActiveFullUI = true
	} else if s.activeWebStreams == 0 {
		timeout := s.connectTimeoutDuration(hudConnectTimeout)
		stopTimer(&s.webWatchdogTimer)
		s.webWatchdogTimer = time.AfterFunc(timeout, func() {
			s.Lock()
			shouldClose := s.activeWebStreams == 0 && time.Since(s.lastWebActivityAt) >= timeout
			s.Unlock()
			if shouldClose {
				s.closeOnce.Do(func() {
					close(s.ShutdownSig)
				})
			}
		})
	}
	onActivity := s.OnActivity
	s.Unlock()
	if onActivity != nil {
		onActivity()
	}
	htmlBytes, err := webFS.ReadFile("web/index.html")
	if err != nil {
		http.Error(w, "UI template missing", http.StatusInternalServerError)
		return
	}
	writeNoStoreContent(w, "text/html; charset=utf-8", htmlBytes)
}

func (s *serverState) handleAPIClipboard(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeRequest(w, r, "") {
		return
	}
	clipText, err := s.Deps.readClipboard()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"markdown": clipText})
}

func resolveRequestScope(raw string) string {
	if raw == ScopeHUD {
		return ScopeHUD
	}
	return ScopeWeb
}

func (s *serverState) webContextLocked() (string, string, []ParsedOp) {
	if s.WebRoot == "" {
		s.WebRoot = s.Root
		s.WebMarkdown = s.Markdown
		s.WebRawOps = append([]ParsedOp(nil), s.RawOps...)
	}
	return s.WebRoot, s.WebMarkdown, s.WebRawOps
}

func (s *serverState) contextForScopeLocked(scope string) (string, string, []ParsedOp) {
	if scope == ScopeWeb {
		return s.webContextLocked()
	}
	return s.Root, s.Markdown, s.RawOps
}

func (s *serverState) handleAPIAnalyze(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeRequest(w, r, "") {
		return
	}
	s.Lock()
	if resolveRequestScope(r.URL.Query().Get("scope")) == ScopeWeb {
		s.markWebActivityLocked(strings.TrimSpace(r.URL.Query().Get("client_id")))
	} else {
		stopTimer(&s.closeTimer)
	}
	onActivity := s.OnActivity
	s.Unlock()
	if onActivity != nil {
		onActivity()
	}

	scope := resolveRequestScope(r.URL.Query().Get("scope"))
	var payload struct {
		Markdown string `json:"markdown"`
		Scope    string `json:"scope"`
	}
	hasPostBody := false
	if r.Method == http.MethodPost {
		if !decodeJSONBody(w, r, &payload, false) {
			return
		}
		if payload.Scope != "" {
			scope = resolveRequestScope(payload.Scope)
		}
		hasPostBody = true
	}

	s.ioMu.Lock()
	defer s.ioMu.Unlock()

	s.Lock()
	if hasPostBody {
		if scope == ScopeWeb {
			s.webContextLocked()
			s.WebMarkdown = payload.Markdown
		} else {
			s.Markdown = payload.Markdown
			s.invalidateHUDCacheLocked()
		}
	}
	root, markdown, _ := s.contextForScopeLocked(scope)
	deps := s.Deps
	s.Unlock()

	rawOps := ParseMarkdown(markdown)
	analysis, err := AnalyzeWorkspaceWithDeps(root, rawOps, scope, deps)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.Lock()
	if scope == ScopeWeb {
		s.WebRawOps = rawOps
	} else {
		s.RawOps = rawOps
	}
	s.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"markdown": markdown,
		"analysis": analysis,
	})
}

func (s *serverState) handleAPIApply(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeRequest(w, r, http.MethodPost) {
		return
	}
	var payload struct {
		Selected map[string]int `json:"selected"`
		Scope    string         `json:"scope"`
	}
	if !decodeJSONBody(w, r, &payload, false) {
		return
	}
	scope := resolveRequestScope(payload.Scope)

	s.ioMu.Lock()
	defer s.ioMu.Unlock()

	s.Lock()
	root, _, rawOps := s.contextForScopeLocked(scope)
	rawOpsCopy := append([]ParsedOp(nil), rawOps...)
	deps := s.Deps
	s.Unlock()

	appliedIDs, err := ApplySelectedWithScope(ApplyRequest{
		Root:        root,
		RawOps:      rawOpsCopy,
		SelectedIDs: payload.Selected,
		Scope:       scope,
		Deps:        deps,
	})
	if err != nil && len(appliedIDs) == 0 {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.Lock()
	s.invalidateHUDCacheLocked()
	s.Unlock()

	analysis, analyzeErr := AnalyzeWorkspaceWithDeps(root, rawOpsCopy, scope, deps)
	if analyzeErr != nil {
		writeJSONError(w, http.StatusInternalServerError, analyzeErr.Error())
		return
	}

	res := map[string]any{
		"applied_count": len(appliedIDs),
		"applied_ids":   appliedIDs,
		"analysis":      analysis,
	}
	if err != nil {
		res["warning"] = err.Error()
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *serverState) handleHistoryStep(w http.ResponseWriter, r *http.Request, isUndo bool) {
	if !s.authorizeRequest(w, r, http.MethodPost) {
		return
	}
	var payload struct {
		Scope string `json:"scope"`
	}
	if !decodeJSONBody(w, r, &payload, true) {
		return
	}
	scope := resolveRequestScope(payload.Scope)

	s.ioMu.Lock()
	defer s.ioMu.Unlock()

	s.Lock()
	root, _, rawOps := s.contextForScopeLocked(scope)
	rawOpsCopy := append([]ParsedOp(nil), rawOps...)
	deps := s.Deps
	s.Unlock()

	var count int
	var stepIDs []string
	var err error
	if isUndo {
		count, stepIDs, err = UndoScopeWithDeps(scope, root, deps)
	} else {
		count, stepIDs, err = RedoScopeWithDeps(scope, root, deps)
	}
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	s.Lock()
	s.invalidateHUDCacheLocked()
	s.Unlock()

	analysis, analyzeErr := AnalyzeWorkspaceWithDeps(root, rawOpsCopy, scope, deps)
	if analyzeErr != nil {
		writeJSONError(w, http.StatusInternalServerError, analyzeErr.Error())
		return
	}

	if isUndo {
		writeJSON(w, http.StatusOK, map[string]any{
			"restored_count": count,
			"undone_ids":     stepIDs,
			"analysis":       analysis,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"reapplied_count": count,
		"redone_ids":      stepIDs,
		"analysis":        analysis,
	})
}

func (s *serverState) handleAPIUndo(w http.ResponseWriter, r *http.Request) {
	s.handleHistoryStep(w, r, true)
}

func (s *serverState) handleAPIRedo(w http.ResponseWriter, r *http.Request) {
	s.handleHistoryStep(w, r, false)
}

func (s *serverState) handleAPIOpen(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeRequest(w, r, http.MethodPost) {
		return
	}
	var payload struct {
		Path  string `json:"path"`
		Line  int    `json:"line"`
		Scope string `json:"scope"`
	}
	if !decodeJSONBody(w, r, &payload, false) {
		return
	}

	s.Lock()
	root, _, _ := s.contextForScopeLocked(resolveRequestScope(payload.Scope))
	deps := s.Deps
	s.Unlock()

	outcome, err := openFileInEditorWithDeps(deps, root, payload.Path, payload.Line)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, outcome)
}

func (s *serverState) handleAPIClose(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeRequest(w, r, http.MethodPost) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "closed"})
	delay := shutdownGraceDelay
	isBeacon := r.URL.Query().Get("beacon") == "1"
	if isBeacon {
		delay = beaconCloseDelay
	}
	clientID := strings.TrimSpace(r.URL.Query().Get("client_id"))
	if s.IsWatchMode {
		s.Lock()
		if clientID != "" && s.activeWebClients != nil {
			delete(s.activeWebClients, clientID)
		}
		hasOtherWeb := isBeacon && (s.activeWebStreams > 1 || len(s.activeWebClients) > 0)
		if !hasOtherWeb {
			s.HasActiveFullUI = false
			stopTimer(&s.fullUIWatchdogTmr)
			stopTimer(&s.webCloseTimer)
		}
		shouldClose := !s.HasActiveHUD && !s.HasActiveFullUI
		onIdle := s.OnIdleClose
		s.Unlock()
		if shouldClose && onIdle != nil {
			onIdle(delay)
		}
		return
	}
	if isBeacon {
		s.Lock()
		if clientID != "" && s.activeWebClients != nil {
			delete(s.activeWebClients, clientID)
		}
		hasOtherWeb := s.activeWebStreams > 1 || len(s.activeWebClients) > 0
		s.Unlock()
		if hasOtherWeb {
			return
		}
	}
	s.scheduleClose(delay)
}

func (s *serverState) handleHUD(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeRequest(w, r, "") {
		return
	}
	htmlBytes, err := webFS.ReadFile("web/hud.html")
	if err != nil {
		http.Error(w, "HUD template missing", http.StatusInternalServerError)
		return
	}
	s.Lock()
	s.HasActiveHUD = true
	s.markHUDActivityLocked()
	onActivity := s.OnActivity
	s.Unlock()
	if onActivity != nil {
		onActivity()
	}

	writeNoStoreContent(w, "text/html; charset=utf-8", htmlBytes)
}

func (s *serverState) handleAPIPing(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeRequest(w, r, "") {
		return
	}
	if resolveRequestScope(r.URL.Query().Get("scope")) == ScopeWeb {
		s.Lock()
		s.markWebActivityLocked(strings.TrimSpace(r.URL.Query().Get("client_id")))
		s.Unlock()
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *serverState) handleAPIEvents(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeRequest(w, r, http.MethodGet) {
		return
	}
	scope := resolveRequestScope(r.URL.Query().Get("scope"))
	clientID := strings.TrimSpace(r.URL.Query().Get("client_id"))
	genStr := strings.TrimSpace(r.URL.Query().Get("gen"))

	var streamGen uint64
	if genStr != "" {
		parsedGen, parseErr := strconv.ParseUint(genStr, 10, 64)
		if parseErr != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid generation")
			return
		}
		streamGen = parsedGen
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	_ = rc.SetReadDeadline(time.Time{})

	s.Lock()
	if scope == ScopeHUD {
		if streamGen == 0 {
			streamGen = s.HUDGeneration
		}
		if s.IsWatchMode && streamGen != 0 && streamGen != s.HUDGeneration {
			s.Unlock()
			_, _ = fmt.Fprint(w, "event: shutdown\ndata: superseded\n\n")
			_ = rc.Flush()
			return
		}
		s.activeHUDStreams++
		s.markHUDActivityLocked()
	} else {
		s.activeWebStreams++
		s.markWebActivityLocked(clientID)
		if s.IsWatchMode {
			s.HasActiveFullUI = true
		}
	}
	stopCh := s.serverStopCh
	onActivity := s.OnActivity
	s.Unlock()

	if onActivity != nil {
		onActivity()
	}
	defer s.onStreamDisconnect(scope, streamGen, clientID)

	if _, err := fmt.Fprint(w, ": connected\n\n"); err != nil {
		return
	}
	if err := rc.Flush(); err != nil {
		return
	}

	ticker := time.NewTicker(sseKeepaliveInterval)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.ShutdownSig:
			_, _ = fmt.Fprint(w, "event: shutdown\ndata: closed\n\n")
			_ = rc.Flush()
			return
		case <-stopCh:
			_, _ = fmt.Fprint(w, "event: shutdown\ndata: closed\n\n")
			_ = rc.Flush()
			return
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
			s.Lock()
			if scope == ScopeHUD {
				s.markHUDActivityLocked()
			} else {
				s.markWebActivityLocked(clientID)
			}
			s.Unlock()
		}
	}
}

func buildHUDProjectItems(openProjects []string) []hudProjectItem {
	items := make([]hudProjectItem, 0, len(openProjects))
	for _, p := range openProjects {
		items = append(items, hudProjectItem{Root: p, Name: filepath.Base(p)})
	}
	return items
}

func (s *serverState) resolveHUDAnalysis(root string, rawOps []ParsedOp, generation, rev uint64, deps Deps, cached *AnalyzeResult) (AnalyzeResult, error) {
	if cached != nil {
		return *cached, nil
	}
	computed, err := AnalyzeWorkspaceWithDeps(root, rawOps, ScopeHUD, deps)
	if err != nil {
		return AnalyzeResult{}, err
	}
	s.Lock()
	s.storeCachedHUDAnalysisLocked(root, generation, rev, computed)
	s.Unlock()
	return computed, nil
}

func (s *serverState) handleAPIHUDState(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeRequest(w, r, "") {
		return
	}
	s.Lock()
	if s.HasActiveHUD {
		s.markHUDActivityLocked()
	}
	root := s.Root
	openProjects := append([]string(nil), s.OpenProjects...)
	rawOps := append([]ParsedOp(nil), s.RawOps...)
	sizePreset := s.HUDSizePreset
	mdHash := hashClipboardText(s.Markdown)
	generation := s.HUDGeneration
	timerGen := s.HUDTimerGen
	rev := s.CachedHUDRev
	deps := s.Deps
	var cached *AnalyzeResult
	if s.CachedHUDAnalysis != nil &&
		s.CachedHUDRoot == root &&
		s.CachedHUDGen == generation &&
		s.CachedHUDRev == rev &&
		time.Since(s.CachedHUDAt) < hudAnalysisCacheTTL {
		copyVal := *s.CachedHUDAnalysis
		cached = &copyVal
	}
	s.Unlock()

	analysis, err := s.resolveHUDAnalysis(root, rawOps, generation, rev, deps, cached)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"root":          root,
		"project_name":  filepath.Base(root),
		"markdown_hash": mdHash,
		"generation":    generation,
		"timer_gen":     timerGen,
		"open_projects": buildHUDProjectItems(openProjects),
		"size_preset":   sizePreset,
		"dimensions":    hudDimensionMap(),
		"analysis":      analysis,
	})
}

func (s *serverState) handleAPIHUDProject(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeRequest(w, r, http.MethodPost) {
		return
	}
	var payload struct {
		Root string `json:"root"`
	}
	if !decodeJSONBody(w, r, &payload, false) {
		return
	}
	resolved := resolveAbs(payload.Root)
	if err := s.Deps.requireProjectSigned(resolved); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	s.Lock()
	s.Root = resolved
	s.invalidateHUDCacheLocked()
	rawOps := append([]ParsedOp(nil), s.RawOps...)
	gen := s.HUDGeneration
	rev := s.CachedHUDRev
	deps := s.Deps
	s.Unlock()

	analysis, err := s.resolveHUDAnalysis(resolved, rawOps, gen, rev, deps, nil)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"root":         resolved,
		"project_name": filepath.Base(resolved),
		"analysis":     analysis,
	})
}

func (s *serverState) handleAPIHUDSize(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeRequest(w, r, http.MethodPost) {
		return
	}
	var payload struct {
		Size string `json:"size"`
	}
	if !decodeJSONBody(w, r, &payload, false) {
		return
	}
	if !isValidHUDSize(payload.Size) {
		writeJSONError(w, http.StatusBadRequest, "invalid size preset")
		return
	}
	s.Lock()
	s.HUDSizePreset = payload.Size
	s.Unlock()
	if saveErr := saveHUDSizePrefWithDeps(payload.Size, s.Deps); saveErr != nil {
		writeJSONError(w, http.StatusInternalServerError, saveErr.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *serverState) handleAPIHUDOpenFull(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeRequest(w, r, http.MethodPost) {
		return
	}
	s.Lock()
	wasActiveFullUI := s.HasActiveFullUI
	s.HasActiveFullUI = true
	if !wasActiveFullUI {
		s.lastWebActivityAt = time.Time{}
	}
	s.WebRoot = s.Root
	s.WebMarkdown = s.Markdown
	s.WebRawOps = append([]ParsedOp(nil), s.RawOps...)
	port := s.Port
	token := s.Token
	srvGen := s.serverGen
	deps := s.Deps
	onActivity := s.OnActivity
	s.Unlock()
	if onActivity != nil {
		onActivity()
	}
	if !wasActiveFullUI {
		if clearErr := ClearScopeHistoryWithDeps(ScopeWeb, deps); clearErr != nil {
			warnf("%v", clearErr)
		}
	}
	fullURL := buildLocalURL(port, "/", token)
	s.openBrowserURL(fullURL)
	s.armFullUIConnectWatchdog(srvGen)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *serverState) handleAPIHUDDismiss(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeRequest(w, r, http.MethodPost) {
		return
	}
	reqHash := strings.TrimSpace(r.URL.Query().Get("hash"))
	reqGenStr := strings.TrimSpace(r.URL.Query().Get("gen"))
	isBeacon := r.URL.Query().Get("beacon") == "1"
	s.Lock()
	curHash := hashClipboardText(s.Markdown)
	curGenStr := strconv.FormatUint(s.HUDGeneration, 10)
	if reqGenStr != "" && reqGenStr != curGenStr {
		s.Unlock()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	if isBeacon && reqHash == "" && curHash != "" && reqGenStr != curGenStr {
		s.Unlock()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	didDismiss := false
	if reqHash == "" || reqHash == curHash {
		s.DismissedHash = curHash
		s.HasActiveHUD = false
		stopTimer(&s.hudWatchdogTimer)
		stopTimer(&s.hudCloseTimer)
		s.invalidateHUDCacheLocked()
		didDismiss = true
	}
	shouldClose := s.IsWatchMode && !s.HasActiveHUD && !s.HasActiveFullUI
	onIdle := s.OnIdleClose
	deps := s.Deps
	s.Unlock()
	if didDismiss {
		if clearErr := ClearScopeHistoryWithDeps(ScopeHUD, deps); clearErr != nil {
			warnf("%v", clearErr)
		}
	}

	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	if shouldClose && onIdle != nil {
		onIdle(shutdownGraceDelay)
	}
}

func (s *serverState) handleAPIHUDShutdown(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeRequest(w, r, http.MethodPost) {
		return
	}
	if !s.IsWatchMode {
		writeJSONError(w, http.StatusBadRequest, "Not in watch mode")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "stopping"})
	s.scheduleClose(shutdownGraceDelay)
}
