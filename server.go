package apply

import (
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	loopbackBindAddr    = loopbackHost + ":0"
	serverReadTimeout   = 15 * time.Second
	serverWriteTimeout  = 15 * time.Second
	readHeaderTimeout   = 5 * time.Second
	maxRequestBodyBytes = 16 * 1024 * 1024
	shutdownGraceDelay  = 200 * time.Millisecond
	beaconCloseDelay    = 1500 * time.Millisecond
	hudActiveGrace      = 2 * time.Second
	hudAnalysisCacheTTL = 3 * time.Second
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

func (s *serverState) cancelPendingClose() {
	s.Lock()
	defer s.Unlock()
	if s.closeTimer != nil {
		s.closeTimer.Stop()
		s.closeTimer = nil
	}
}

func (s *serverState) scheduleClose(delay time.Duration) {
	s.Lock()
	defer s.Unlock()
	if s.closeTimer != nil {
		s.closeTimer.Stop()
	}
	s.closeTimer = time.AfterFunc(delay, func() {
		s.closeOnce.Do(func() {
			close(s.ShutdownSig)
		})
	})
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

	port := listener.Addr().(*net.TCPAddr).Port
	state := &serverState{
		Root:        root,
		Port:        port,
		Token:       token,
		Markdown:    initialMarkdown,
		Deps:        deps,
		ShutdownSig: make(chan struct{}),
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
		}
	}()

	appURL := buildLocalURL(port, "/", token)
	infof("Web UI running at: %s", appURL)
	openBrowser(appURL)

	<-state.ShutdownSig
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
	s.cancelPendingClose()
	s.Lock()
	if s.IsWatchMode {
		s.HasActiveFullUI = true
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
	s.cancelPendingClose()
	s.Lock()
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
	if r.URL.Query().Get("beacon") == "1" {
		delay = beaconCloseDelay
	}
	if s.IsWatchMode {
		s.Lock()
		s.HasActiveFullUI = false
		shouldClose := !s.HasActiveHUD && !s.HasActiveFullUI
		onIdle := s.OnIdleClose
		s.Unlock()
		if shouldClose && onIdle != nil {
			onIdle(delay)
		}
		return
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
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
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
	s.WebRoot = s.Root
	s.WebMarkdown = s.Markdown
	s.WebRawOps = append([]ParsedOp(nil), s.RawOps...)
	port := s.Port
	token := s.Token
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
