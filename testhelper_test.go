package apply

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return string(b)
}

func assertContains(t *testing.T, haystack, needle string) {
	t.Helper()
	if !strings.Contains(haystack, needle) {
		t.Fatalf("expected to contain %q:\n%s", needle, haystack)
	}
}

func assertNotContains(t *testing.T, haystack, needle string) {
	t.Helper()
	if strings.Contains(haystack, needle) {
		t.Fatalf("expected NOT to contain %q:\n%s", needle, haystack)
	}
}

func assertFileExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected file %s to exist: %v", path, err)
	}
}

func assertFileNotExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected file %s to NOT exist: %v", path, err)
	}
}

func writeTestSignature(t *testing.T, dir string) {
	t.Helper()
	writeTestFile(t, filepath.Join(dir, ".retasign"), "RETA*rid123456789012r\ntemplate=0.5.0\n")
}

func setupTestEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	return home
}

func enterTempDir(t *testing.T) string {
	t.Helper()
	setupTestEnv(t)
	dir := t.TempDir()
	t.Chdir(dir)
	return dir
}

func silenceStdio(t *testing.T) {
	t.Helper()
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("opening %s: %v", os.DevNull, err)
	}
	origOut := os.Stdout
	origErr := os.Stderr
	os.Stdout = devNull
	os.Stderr = devNull
	t.Cleanup(func() {
		os.Stdout = origOut
		os.Stderr = origErr
		_ = devNull.Close()
	})
}

func assertExitCode(t *testing.T, err error, wantCode int) {
	t.Helper()
	if wantCode == 0 {
		if err != nil {
			t.Fatalf("expected nil error (exit 0), got %v", err)
		}
		return
	}
	if err == nil {
		t.Fatalf("expected exit code %d, got nil error", wantCode)
	}
	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("expected *ExitError(%d), got %T: %v", wantCode, err, err)
	}
	if exitErr.Code != wantCode {
		t.Fatalf("exit code = %d, want %d (err: %v)", exitErr.Code, wantCode, err)
	}
}

func defaultTestDeps() Deps {
	return Deps{
		ReadClipboard: func() (string, error) {
			return "", nil
		},
		Config: func() RuntimeConfig {
			return RuntimeConfig{
				Editor:     DefaultEditor,
				HUDEnabled: false,
				HUDBrowser: HUDBrowserAuto,
				HUDMonitor: 0,
			}
		},
	}
}
