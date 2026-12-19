package apply

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const (
	// FlagWatchWorker runs background clipboard watcher.
	FlagWatchWorker = "--watch-worker"
	// FlagWatchEnsure starts HUD watcher silently.
	FlagWatchEnsure = "--watch-ensure"

	// DefaultEditor names default editor URI scheme.
	DefaultEditor = "code"

	// HUDBrowserAuto selects available HUD browser.
	HUDBrowserAuto = "auto"
	// HUDBrowserDefault opens system default browser.
	HUDBrowserDefault = "default"
	// HUDBrowserChrome selects Chromium-based HUD window.
	HUDBrowserChrome = "chrome"
	// HUDBrowserFirefox selects Firefox HUD window.
	HUDBrowserFirefox = "firefox"
	// HUDBrowserSafari selects Safari HUD window.
	HUDBrowserSafari = "safari"
)

// RuntimeConfig holds live host configuration.
type RuntimeConfig struct {
	Editor     string
	HUDEnabled bool
	HUDBrowser string
	HUDMonitor int
}

// WatchStatus describes background watcher state.
type WatchStatus struct {
	IsRunning  bool
	PID        int
	Port       int
	HUDEnabled bool
	Monitor    int
	LogPath    string
}

// Deps injects host toolkit integrations.
type Deps struct {
	Stdout               io.Writer
	Stderr               io.Writer
	Stdin                io.Reader
	ReadClipboard        func() (string, error)
	CheckClipboard       func() (tool string, isAvailable bool)
	Config               func() RuntimeConfig
	IsProjectSigned      func(dir string) bool
	RequireProjectSigned func(dir string) error
	CacheDir             func() (string, error)
	TerminalsDir         func() (string, error)
	WorkerArgs           []string
	NotifyOK             func(msg string)
	NotifyWarn           func(msg string)
	NotifyErr            func(msg string)
	NotifyDim            func(msg string)
	NextSteps            func(steps []string)
}

func (d Deps) stdout() io.Writer {
	if d.Stdout != nil {
		return d.Stdout
	}
	return os.Stdout
}

func (d Deps) stderr() io.Writer {
	if d.Stderr != nil {
		return d.Stderr
	}
	return os.Stderr
}

func (d Deps) stdin() io.Reader {
	if d.Stdin != nil {
		return d.Stdin
	}
	return os.Stdin
}

func (d Deps) readClipboard() (string, error) {
	if d.ReadClipboard == nil {
		return "", fmt.Errorf("clipboard reader not configured")
	}
	return d.ReadClipboard()
}

func (d Deps) runtimeConfig() RuntimeConfig {
	cfg := RuntimeConfig{
		Editor:     DefaultEditor,
		HUDBrowser: HUDBrowserAuto,
	}
	if d.Config != nil {
		loaded := d.Config()
		if loaded.Editor != "" {
			cfg.Editor = loaded.Editor
		}
		cfg.HUDEnabled = loaded.HUDEnabled
		if loaded.HUDBrowser != "" {
			cfg.HUDBrowser = loaded.HUDBrowser
		}
		cfg.HUDMonitor = loaded.HUDMonitor
	}
	return cfg
}

func (d Deps) editorName() string {
	return d.runtimeConfig().Editor
}

func (d Deps) isProjectSigned(dir string) bool {
	if d.IsProjectSigned != nil {
		return d.IsProjectSigned(dir)
	}
	info, err := os.Stat(filepath.Join(dir, ".retasign"))
	return err == nil && info.Mode().IsRegular()
}

func (d Deps) requireProjectSigned(dir string) error {
	if d.RequireProjectSigned != nil {
		return d.RequireProjectSigned(dir)
	}
	if !d.isProjectSigned(dir) {
		return fmt.Errorf("this project is not initialized with reta. Run 'reta init' first")
	}
	return nil
}

func (d Deps) cacheDir() (string, error) {
	if d.CacheDir != nil {
		return d.CacheDir()
	}
	home, err := homeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".cache", "reta"), nil
}

func (d Deps) watchStateFile() (string, error) {
	dir, err := d.cacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "watch.json"), nil
}

func (d Deps) watchLockFile() (string, error) {
	dir, err := d.cacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "watch.lock"), nil
}

func (d Deps) watchPIDFile() (string, error) {
	dir, err := d.cacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "watch.pid"), nil
}

func (d Deps) watchStartLockFile() (string, error) {
	dir, err := d.cacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "watch.start.lock"), nil
}

func (d Deps) watchLogFile() (string, error) {
	dir, err := d.cacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "watch.log"), nil
}

func (d Deps) terminalsDir() string {
	if d.TerminalsDir != nil {
		if dir, err := d.TerminalsDir(); err == nil {
			return dir
		}
		return ""
	}
	dir, err := d.cacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "terminals")
}

func (d Deps) workerArgs() []string {
	if len(d.WorkerArgs) > 0 {
		return d.WorkerArgs
	}
	return []string{"apply", FlagWatchWorker}
}

func (d Deps) notifyOK(msg string) {
	if d.NotifyOK != nil {
		d.NotifyOK(msg)
		return
	}
	fmt.Fprintf(d.stdout(), "  OK    %s\n", msg)
}

func (d Deps) notifyWarn(msg string) {
	if d.NotifyWarn != nil {
		d.NotifyWarn(msg)
		return
	}
	fmt.Fprintf(d.stderr(), "  WARN  %s\n", msg)
}

func (d Deps) notifyErr(msg string) {
	if d.NotifyErr != nil {
		d.NotifyErr(msg)
		return
	}
	fmt.Fprintf(d.stderr(), "  ERR   %s\n", msg)
}

func (d Deps) notifyDim(msg string) {
	if d.NotifyDim != nil {
		d.NotifyDim(msg)
		return
	}
	fmt.Fprintf(d.stdout(), "  %s\n", msg)
}

func (d Deps) nextSteps(steps []string) {
	if len(steps) == 0 {
		return
	}
	if d.NextSteps != nil {
		d.NextSteps(steps)
		return
	}
	fmt.Fprintln(d.stdout(), "\nNext steps:")
	for _, s := range steps {
		fmt.Fprintf(d.stdout(), "  → %s\n", s)
	}
}
