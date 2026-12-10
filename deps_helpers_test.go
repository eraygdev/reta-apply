package apply

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDepsDefaultsAndOverrides(t *testing.T) {
	home := setupTestEnv(t)
	silenceStdio(t)

	var emptyDeps Deps
	if _, err := emptyDeps.readClipboard(); err == nil {
		t.Fatal("expected error when ReadClipboard is nil")
	}

	cfg := emptyDeps.runtimeConfig()
	if cfg.Editor != DefaultEditor || cfg.HUDBrowser != HUDBrowserAuto || cfg.HUDEnabled {
		t.Fatalf("default runtimeConfig = %+v", cfg)
	}

	override := Deps{
		ReadClipboard: func() (string, error) { return "clip", nil },
		Config: func() RuntimeConfig {
			return RuntimeConfig{Editor: "cursor", HUDEnabled: true, HUDBrowser: HUDBrowserChrome, HUDMonitor: 2}
		},
		WorkerArgs: []string{"--custom-worker"},
	}
	if got, err := override.readClipboard(); err != nil || got != "clip" {
		t.Fatalf("override.readClipboard() = (%q, %v)", got, err)
	}
	if got := override.editorName(); got != "cursor" {
		t.Fatalf("editorName() = %q, want cursor", got)
	}
	if args := emptyDeps.workerArgs(); len(args) != 2 || args[1] != FlagWatchWorker {
		t.Fatalf("default workerArgs() = %v", args)
	}
	if args := override.workerArgs(); len(args) != 1 || args[0] != "--custom-worker" {
		t.Fatalf("override workerArgs() = %v", args)
	}

	proj := t.TempDir()
	if emptyDeps.isProjectSigned(proj) {
		t.Fatal("unsigned dir should not report signed")
	}
	if err := emptyDeps.requireProjectSigned(proj); err == nil {
		t.Fatal("expected requireProjectSigned error on unsigned dir")
	}
	writeTestSignature(t, proj)
	if !emptyDeps.isProjectSigned(proj) {
		t.Fatal("signed dir should report signed")
	}
	if err := emptyDeps.requireProjectSigned(proj); err != nil {
		t.Fatalf("unexpected requireProjectSigned error: %v", err)
	}

	cacheDir, err := emptyDeps.cacheDir()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(cacheDir, filepath.Clean(home)) {
		t.Fatalf("cacheDir = %q, expected under %q", cacheDir, home)
	}
	if got := emptyDeps.terminalsDir(); got != filepath.Join(cacheDir, "terminals") {
		t.Fatalf("terminalsDir = %q", got)
	}

	var okMsgs, dimMsgs []string
	notified := Deps{
		NotifyOK:  func(m string) { okMsgs = append(okMsgs, m) },
		NotifyDim: func(m string) { dimMsgs = append(dimMsgs, m) },
	}
	notified.notifyOK("done")
	notified.notifyDim("hint")
	if len(okMsgs) != 1 || okMsgs[0] != "done" || len(dimMsgs) != 1 || dimMsgs[0] != "hint" {
		t.Fatalf("notify hooks mismatch: ok=%v dim=%v", okMsgs, dimMsgs)
	}
	emptyDeps.notifyOK("stdout")
	emptyDeps.notifyDim("stdout")

	errDeps := Deps{
		TerminalsDir: func() (string, error) { return "", errors.New("boom") },
	}
	if got := errDeps.terminalsDir(); got != "" {
		t.Fatalf("expected empty terminalsDir on error, got %q", got)
	}
}

func TestHelpersEnvBinaryNormalizeAndJSON(t *testing.T) {
	envCases := []struct {
		name string
		want bool
	}{
		{".env", true},
		{".env.local", true},
		{".env.production", true},
		{".env.example", false},
		{".env.sample", false},
		{".env.template", false},
		{"config.env", false},
	}
	for _, tc := range envCases {
		if got := isEnvSecretFile(tc.name); got != tc.want {
			t.Fatalf("isEnvSecretFile(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}

	if isBinaryBytes([]byte("hello\nworld")) {
		t.Fatal("plain text flagged as binary")
	}
	if !isBinaryBytes([]byte{'a', 0, 'b'}) {
		t.Fatal("nul byte not flagged as binary")
	}
	tailNul := append(make([]byte, binaryProbeLimit+10), 0)
	for i := 0; i < binaryProbeLimit; i++ {
		tailNul[i] = 'a'
	}
	if isBinaryBytes(tailNul) {
		t.Fatal("nul beyond probe limit should be ignored")
	}

	if got := normalizeText(utf8BOM + "a\r\nb\r\n"); got != "a\nb\n" {
		t.Fatalf("normalizeText = %q", got)
	}

	dir := t.TempDir()
	var dst map[string]int
	ok, err := readJSONFile(filepath.Join(dir, "missing.json"), &dst)
	if ok || err != nil {
		t.Fatalf("missing readJSONFile = (%v, %v)", ok, err)
	}

	emptyFile := writeTestFile(t, filepath.Join(dir, "empty.json"), "   \n")
	ok, err = readJSONFile(emptyFile, &dst)
	if ok || err != nil {
		t.Fatalf("empty readJSONFile = (%v, %v)", ok, err)
	}

	badFile := writeTestFile(t, filepath.Join(dir, "bad.json"), "{bad")
	ok, err = readJSONFile(badFile, &dst)
	if !ok || err == nil {
		t.Fatalf("bad readJSONFile = (%v, %v), want (true, err)", ok, err)
	}

	goodPath := filepath.Join(dir, "nested", "good.json")
	if err := writePrivateJSON(goodPath, map[string]int{"x": 42}); err != nil {
		t.Fatal(err)
	}
	ok, err = readJSONFile(goodPath, &dst)
	if !ok || err != nil || dst["x"] != 42 {
		t.Fatalf("good readJSONFile = (%v, %v, %+v)", ok, err, dst)
	}
	if runtime.GOOS != "windows" {
		info, statErr := os.Stat(goodPath)
		if statErr != nil || info.Mode().Perm() != privateFilePerm {
			t.Fatalf("private JSON perm = %v (err=%v), want %v", info.Mode().Perm(), statErr, privateFilePerm)
		}
	}
}

func TestHelpersPathResolutionURLAndDisplayPath(t *testing.T) {
	home := setupTestEnv(t)
	root := resolveAbs(t.TempDir())

	if _, _, _, err := resolvePathWithinRoot(pathCheckRequest{root: root, rawPath: "."}); err == nil {
		t.Fatal("expected error when shouldAllowEqual is false and path equals root")
	}
	if _, _, rel, err := resolvePathWithinRoot(pathCheckRequest{root: root, rawPath: ".", shouldAllowEqual: true}); err != nil || rel != "." {
		t.Fatalf("resolvePathWithinRoot(equal allowed) = (%q, %v)", rel, err)
	}
	if _, _, _, err := resolvePathWithinRoot(pathCheckRequest{root: root, rawPath: "../escape.go"}); err == nil {
		t.Fatal("expected root escape error")
	}

	outside := filepath.Join(t.TempDir(), "secret.txt")
	_, absOutside, _, err := resolvePathWithinRoot(pathCheckRequest{root: root, rawPath: outside, shouldAllowAbs: true})
	if err == nil {
		t.Fatalf("expected absolute outside path error, got %q", absOutside)
	}

	if runtime.GOOS != "windows" {
		dangling := filepath.Join(root, "dangling-link")
		if symErr := os.Symlink(outside, dangling); symErr == nil {
			if _, _, _, err := resolvePathWithinRoot(pathCheckRequest{root: root, rawPath: "dangling-link"}); err == nil {
				t.Fatal("expected dangling symlink escaping root to fail")
			}
		}
	}

	url := buildLocalURL(8080, "hud", "a b+c")
	if url != "http://127.0.0.1:8080/hud?token=a+b%2Bc" {
		t.Fatalf("buildLocalURL = %q", url)
	}

	if got := displayPath(home); got != "~" {
		t.Fatalf("displayPath(home) = %q, want ~", got)
	}
	if got := displayPath(filepath.Join(home, "proj", "main.go")); got != "~/proj/main.go" {
		t.Fatalf("displayPath(sub) = %q", got)
	}
	other := filepath.Join(string(filepath.Separator), "opt", "other")
	if got := displayPath(other); got != filepath.Clean(other) {
		t.Fatalf("displayPath(other) = %q", got)
	}
}
