package apply

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func doServerReq(mux *http.ServeMux, method, target, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("X-Reta-Token", token)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestServerAuthStaticAndClipboardEndpoints(t *testing.T) {
	setupTestEnv(t)

	var clipText string
	var clipErr error
	state := &serverState{
		Root:        t.TempDir(),
		Token:       "sec-tok",
		ShutdownSig: make(chan struct{}),
		Deps: Deps{
			ReadClipboard: func() (string, error) { return clipText, clipErr },
		},
	}
	mux := newServerMux(state)

	if rec := doServerReq(mux, http.MethodGet, "/api/ping", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth /api/ping = %d, want 401", rec.Code)
	}
	if rec := doServerReq(mux, http.MethodGet, "/", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth / = %d, want 401", rec.Code)
	}
	if rec := doServerReq(mux, http.MethodPost, "/api/apply", "sec-tok", `{}`); rec.Code == http.StatusMethodNotAllowed {
		t.Fatal("POST /api/apply should be allowed")
	}
	if rec := doServerReq(mux, http.MethodGet, "/api/apply", "sec-tok", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/apply = %d, want 405", rec.Code)
	}

	if rec := doServerReq(mux, http.MethodGet, "/api/ping", "sec-tok", ""); rec.Code != http.StatusOK {
		t.Fatalf("auth header /api/ping = %d", rec.Code)
	}
	for _, route := range []string{"/?token=sec-tok", "/hud?token=sec-tok", "/styles.css", "/common.js", "/app.js", "/hud.css", "/hud.js"} {
		if rec := doServerReq(mux, http.MethodGet, route, "", ""); rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", route, rec.Code)
		}
	}
	if rec := doServerReq(mux, http.MethodGet, "/missing?token=sec-tok", "", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("GET /missing = %d, want 404", rec.Code)
	}

	clipText = "### `a.go`\n```go\npackage a\n```"
	rec := doServerReq(mux, http.MethodGet, "/api/clipboard", "sec-tok", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "package a") {
		t.Fatalf("/api/clipboard = (%d, %s)", rec.Code, rec.Body.String())
	}

	clipErr = errors.New("clip unavailable")
	if rec := doServerReq(mux, http.MethodGet, "/api/clipboard", "sec-tok", ""); rec.Code != http.StatusInternalServerError {
		t.Fatalf("/api/clipboard error = %d, want 500", rec.Code)
	}
}

func TestServerAnalyzeApplyUndoRedoOpenAndClose(t *testing.T) {
	setupTestEnv(t)
	root := setupApplyWorkspace(t, map[string]string{
		"main.go": "package main\nfunc v() int { return 1 }\n",
	})
	writeTestSignature(t, root)

	state := &serverState{
		Root:        root,
		Token:       "tok",
		ShutdownSig: make(chan struct{}),
		Deps: Deps{
			Config: func() RuntimeConfig { return RuntimeConfig{Editor: "nonexistent-reta-editor"} },
		},
	}
	mux := newServerMux(state)

	if rec := doServerReq(mux, http.MethodPost, "/api/analyze", "tok", "{bad"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad JSON /api/analyze = %d, want 400", rec.Code)
	}

	md := "File: `main.go`\nBul:\n```go\nfunc v() int { return 1 }\n```\nDeğiştir:\n```go\nfunc v() int { return 9 }\n```\n"
	analyzeBody, _ := json.Marshal(map[string]string{"markdown": md, "scope": "web"})
	aRec := doServerReq(mux, http.MethodPost, "/api/analyze", "tok", string(analyzeBody))
	if aRec.Code != http.StatusOK || !strings.Contains(aRec.Body.String(), `"green":1`) {
		t.Fatalf("/api/analyze = (%d, %s)", aRec.Code, aRec.Body.String())
	}

	applyRec := doServerReq(mux, http.MethodPost, "/api/apply", "tok", `{"selected":{"op-1":0},"scope":"web"}`)
	if applyRec.Code != http.StatusOK || !strings.Contains(applyRec.Body.String(), `"applied_count":1`) {
		t.Fatalf("/api/apply = (%d, %s)", applyRec.Code, applyRec.Body.String())
	}
	assertContains(t, readTestFile(t, filepath.Join(root, "main.go")), "return 9")

	undoRec := doServerReq(mux, http.MethodPost, "/api/undo", "tok", `{"scope":"web"}`)
	if undoRec.Code != http.StatusOK || !strings.Contains(undoRec.Body.String(), `"restored_count":1`) {
		t.Fatalf("/api/undo = (%d, %s)", undoRec.Code, undoRec.Body.String())
	}
	assertContains(t, readTestFile(t, filepath.Join(root, "main.go")), "return 1")

	redoRec := doServerReq(mux, http.MethodPost, "/api/redo", "tok", `{"scope":"web"}`)
	if redoRec.Code != http.StatusOK || !strings.Contains(redoRec.Body.String(), `"reapplied_count":1`) {
		t.Fatalf("/api/redo = (%d, %s)", redoRec.Code, redoRec.Body.String())
	}
	assertContains(t, readTestFile(t, filepath.Join(root, "main.go")), "return 9")

	t.Setenv("PATH", t.TempDir())
	openRec := doServerReq(mux, http.MethodPost, "/api/open", "tok", `{"path":"main.go","line":1,"scope":"web"}`)
	if openRec.Code != http.StatusOK || !strings.Contains(openRec.Body.String(), "was not found on PATH") {
		t.Fatalf("/api/open = (%d, %s)", openRec.Code, openRec.Body.String())
	}

	closeRec := doServerReq(mux, http.MethodPost, "/api/close", "tok", "")
	if closeRec.Code != http.StatusOK {
		t.Fatalf("/api/close = %d", closeRec.Code)
	}
	select {
	case <-state.ShutdownSig:
	case <-time.After(2 * time.Second):
		t.Fatal("expected ShutdownSig to close after /api/close")
	}
}

func TestServerHUDStateProjectSizeOpenFullAndShutdown(t *testing.T) {
	setupTestEnv(t)
	projA := setupApplyWorkspace(t, map[string]string{"a.go": "package a\n"})
	projB := setupApplyWorkspace(t, map[string]string{"b.go": "package b\n"})
	unsigned := t.TempDir()
	writeTestSignature(t, projA)
	writeTestSignature(t, projB)

	var openedFullURL string
	var idleDelay time.Duration
	state := &serverState{
		Root:          projA,
		Port:          45678,
		Token:         "hud-tok",
		Markdown:      "File: `b.go`\n```go\npackage b2\n```",
		RawOps:        ParseMarkdown("File: `b.go`\n```go\npackage b2\n```"),
		IsWatchMode:   true,
		HasActiveHUD:  true,
		OpenProjects:  []string{projA, projB},
		HUDSizePreset: hudSizeMedium,
		ShutdownSig:   make(chan struct{}),
		OpenBrowser:   func(u string) { openedFullURL = u },
		OnIdleClose:   func(d time.Duration) { idleDelay = d },
	}
	mux := newServerMux(state)

	stateRec := doServerReq(mux, http.MethodGet, "/api/hud/state", "hud-tok", "")
	if stateRec.Code != http.StatusOK {
		t.Fatalf("/api/hud/state = (%d, %s)", stateRec.Code, stateRec.Body.String())
	}
	var decoded struct {
		Root         string           `json:"root"`
		OpenProjects []hudProjectItem `json:"open_projects"`
	}
	if err := json.NewDecoder(bytes.NewReader(stateRec.Body.Bytes())).Decode(&decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Root != projA || len(decoded.OpenProjects) != 2 {
		t.Fatalf("unexpected /api/hud/state: %+v", decoded)
	}

	if rec := doServerReq(mux, http.MethodPost, "/api/hud/project", "hud-tok", `{"root":`+jsonString(unsigned)+`}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unsigned /api/hud/project = %d, want 400", rec.Code)
	}
	if rec := doServerReq(mux, http.MethodPost, "/api/hud/project", "hud-tok", `{"root":`+jsonString(projB)+`}`); rec.Code != http.StatusOK || state.Root != resolveAbs(projB) {
		t.Fatalf("valid /api/hud/project = (%d, root=%q)", rec.Code, state.Root)
	}

	if rec := doServerReq(mux, http.MethodPost, "/api/hud/size", "hud-tok", `{"size":"xl"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid /api/hud/size = %d, want 400", rec.Code)
	}
	if rec := doServerReq(mux, http.MethodPost, "/api/hud/size", "hud-tok", `{"size":"lg"}`); rec.Code != http.StatusOK || loadHUDSizePref() != hudSizeLarge {
		t.Fatalf("valid /api/hud/size = %d", rec.Code)
	}

	if rec := doServerReq(mux, http.MethodPost, "/api/hud/open-full", "hud-tok", ""); rec.Code != http.StatusOK || !strings.Contains(openedFullURL, "127.0.0.1:45678/?token=hud-tok") {
		t.Fatalf("/api/hud/open-full = (%d, url=%q)", rec.Code, openedFullURL)
	}
	if !state.HasActiveFullUI || state.WebRoot != resolveAbs(projB) {
		t.Fatalf("expected full UI context copied from HUD, got active=%v webRoot=%q", state.HasActiveFullUI, state.WebRoot)
	}

	if rec := doServerReq(mux, http.MethodPost, "/api/close", "hud-tok", ""); rec.Code != http.StatusOK || state.HasActiveFullUI {
		t.Fatalf("watch mode /api/close = (%d, activeFull=%v)", rec.Code, state.HasActiveFullUI)
	}
	if rec := doServerReq(mux, http.MethodPost, "/api/hud/dismiss", "hud-tok", ""); rec.Code != http.StatusOK || idleDelay != shutdownGraceDelay {
		t.Fatalf("watch mode /api/hud/dismiss = (%d, idleDelay=%v)", rec.Code, idleDelay)
	}

	if rec := doServerReq(mux, http.MethodPost, "/api/hud/shutdown", "hud-tok", ""); rec.Code != http.StatusOK {
		t.Fatalf("/api/hud/shutdown = %d", rec.Code)
	}
	select {
	case <-state.ShutdownSig:
	case <-time.After(2 * time.Second):
		t.Fatal("expected ShutdownSig to close after /api/hud/shutdown")
	}

	nonWatch := &serverState{Token: "t", ShutdownSig: make(chan struct{})}
	if rec := doServerReq(newServerMux(nonWatch), http.MethodPost, "/api/hud/shutdown", "t", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("non-watch /api/hud/shutdown = %d, want 400", rec.Code)
	}
}

func TestServerStreamDisconnectAndConnectWatchdogs(t *testing.T) {
	setupTestEnv(t)

	t.Run("standalone web stream disconnect closes server", func(t *testing.T) {
		state := &serverState{
			Root:             t.TempDir(),
			Token:            "sse-tok",
			ShutdownSig:      make(chan struct{}),
			StreamGrace:      30 * time.Millisecond,
			activeWebClients: make(map[string]time.Time),
		}
		mux := newServerMux(state)

		ctx, cancel := context.WithCancel(context.Background())
		req := httptest.NewRequest(http.MethodGet, "/api/events?scope=web&client_id=tab1&token=sse-tok", nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			mux.ServeHTTP(rec, req)
			close(done)
		}()

		if !waitUntilCondition(time.Second, func() bool {
			state.Lock()
			defer state.Unlock()
			return state.activeWebStreams == 1
		}) {
			t.Fatal("expected activeWebStreams == 1")
		}

		cancel()
		<-done

		select {
		case <-state.ShutdownSig:
		case <-time.After(time.Second):
			t.Fatal("expected ShutdownSig to close after stream disconnect grace")
		}
	})

	t.Run("multi-tab beacon keeps session alive while second tab open", func(t *testing.T) {
		state := &serverState{
			Root:             t.TempDir(),
			Token:            "multi-tok",
			ShutdownSig:      make(chan struct{}),
			activeWebClients: map[string]time.Time{"tab1": time.Now(), "tab2": time.Now()},
		}
		mux := newServerMux(state)

		rec := doServerReq(mux, http.MethodPost, "/api/close?beacon=1&client_id=tab1", "multi-tok", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("/api/close beacon = %d", rec.Code)
		}
		select {
		case <-state.ShutdownSig:
			t.Fatal("ShutdownSig should remain open while tab2 is active")
		case <-time.After(100 * time.Millisecond):
		}
	})

	t.Run("standalone initial connect watchdog closes unvisited server", func(t *testing.T) {
		state := &serverState{
			Root:           t.TempDir(),
			Token:          "init-tok",
			ShutdownSig:    make(chan struct{}),
			ConnectTimeout: 30 * time.Millisecond,
		}
		state.armWebInitialWatchdog()

		select {
		case <-state.ShutdownSig:
		case <-time.After(time.Second):
			t.Fatal("expected initial connect watchdog to close ShutdownSig")
		}
	})

	t.Run("watch mode HUD and Full UI stream disconnect trigger idle close", func(t *testing.T) {
		idleCh := make(chan time.Duration, 2)
		state := &serverState{
			Root:            t.TempDir(),
			Token:           "watch-sse",
			Markdown:        "```go\nfunc a() {}\n```",
			IsWatchMode:     true,
			HasActiveHUD:    true,
			HasActiveFullUI: true,
			HUDGeneration:   3,
			StreamGrace:     30 * time.Millisecond,
			ShutdownSig:     make(chan struct{}),
			OnIdleClose:     func(d time.Duration) { idleCh <- d },
		}
		mux := newServerMux(state)

		hudCtx, hudCancel := context.WithCancel(context.Background())
		hudReq := httptest.NewRequest(http.MethodGet, "/api/events?scope=hud&gen=3&token=watch-sse", nil).WithContext(hudCtx)
		hudDone := make(chan struct{})
		go func() {
			mux.ServeHTTP(httptest.NewRecorder(), hudReq)
			close(hudDone)
		}()

		webCtx, webCancel := context.WithCancel(context.Background())
		webReq := httptest.NewRequest(http.MethodGet, "/api/events?scope=web&client_id=full1&token=watch-sse", nil).WithContext(webCtx)
		webDone := make(chan struct{})
		go func() {
			mux.ServeHTTP(httptest.NewRecorder(), webReq)
			close(webDone)
		}()

		if !waitUntilCondition(time.Second, func() bool {
			state.Lock()
			defer state.Unlock()
			return state.activeHUDStreams == 1 && state.activeWebStreams == 1
		}) {
			t.Fatal("expected both HUD and Web streams active")
		}

		hudCancel()
		<-hudDone
		if !waitUntilCondition(time.Second, func() bool {
			state.Lock()
			defer state.Unlock()
			return !state.HasActiveHUD && state.DismissedHash != ""
		}) {
			t.Fatal("expected disconnected HUD stream to clear HasActiveHUD and record DismissedHash")
		}
		select {
		case <-idleCh:
			t.Fatal("should not close idle server while Full UI stream is still active")
		default:
		}

		webCancel()
		<-webDone
		select {
		case d := <-idleCh:
			if d != shutdownGraceDelay {
				t.Fatalf("OnIdleClose delay = %v, want %v", d, shutdownGraceDelay)
			}
		case <-time.After(time.Second):
			t.Fatal("expected OnIdleClose after Full UI stream disconnected")
		}
	})

	t.Run("watch mode HUD connect watchdog releases unvisited server", func(t *testing.T) {
		idleCh := make(chan time.Duration, 1)
		state := &serverState{
			Root:           t.TempDir(),
			Token:          "hud-wd",
			Markdown:       "```go\nfunc x() {}\n```",
			IsWatchMode:    true,
			HasActiveHUD:   true,
			HUDGeneration:  1,
			ConnectTimeout: 30 * time.Millisecond,
			ShutdownSig:    make(chan struct{}),
			OnIdleClose:    func(d time.Duration) { idleCh <- d },
		}
		state.armHUDConnectWatchdog(1)

		select {
		case <-idleCh:
			state.Lock()
			stillActive := state.HasActiveHUD
			state.Unlock()
			if stillActive {
				t.Fatal("expected HasActiveHUD == false after connect timeout")
			}
		case <-time.After(time.Second):
			t.Fatal("expected HUD connect watchdog to trigger OnIdleClose")
		}
	})
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
