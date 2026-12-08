//go:build linux

package apply

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	xrandrGeomRE      = regexp.MustCompile(`(\d+)x(\d+)\+(-?\d+)\+(-?\d+)`)
	watchedShellNames = map[string]bool{
		"bash": true, "zsh": true, "fish": true, "sh": true,
		"dash": true, "ash": true, "ksh": true, "tcsh": true,
		"pwsh": true, "nu": true, "xonsh": true, "elvish": true,
	}
)

func detectMonitorWorkAreas() ([]monitorRect, bool) {
	if os.Getenv("WAYLAND_DISPLAY") != "" || strings.EqualFold(os.Getenv("XDG_SESSION_TYPE"), "wayland") {
		return nil, false
	}
	xrandrBin, err := exec.LookPath("xrandr")
	if err != nil {
		return nil, false
	}
	out, err := exec.Command(xrandrBin, "--query").Output()
	if err != nil {
		return nil, false
	}

	const xrandrMatchCount = 5
	var monitors []monitorRect
	for _, line := range strings.Split(string(out), "\n") {
		if !strings.Contains(line, " connected") {
			continue
		}
		m := xrandrGeomRE.FindStringSubmatch(line)
		if len(m) != xrandrMatchCount {
			continue
		}
		w, errW := strconv.Atoi(m[1])
		h, errH := strconv.Atoi(m[2])
		x, errX := strconv.Atoi(m[3])
		y, errY := strconv.Atoi(m[4])
		if errW != nil || errH != nil || errX != nil || errY != nil {
			continue
		}
		monitors = append(monitors, monitorRect{
			X:         x,
			Y:         y,
			Width:     w,
			Height:    h,
			IsPrimary: strings.Contains(line, " primary "),
		})
	}
	return monitors, len(monitors) > 0
}

func findOpenTerminalDirs(_ string) []string {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	seen := make(map[string]bool)
	var dirs []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if _, convErr := strconv.Atoi(entry.Name()); convErr != nil {
			continue
		}
		commRaw, commErr := os.ReadFile(filepath.Join("/proc", entry.Name(), "comm"))
		if commErr != nil {
			continue
		}
		comm := strings.ToLower(strings.TrimSpace(string(commRaw)))
		if !watchedShellNames[comm] {
			continue
		}
		cwd, linkErr := os.Readlink(filepath.Join("/proc", entry.Name(), "cwd"))
		if linkErr != nil || cwd == "" || seen[cwd] {
			continue
		}
		seen[cwd] = true
		dirs = append(dirs, cwd)
	}
	for _, d := range openVSCodeWorkspaceDirs() {
		if d != "" && !seen[d] {
			seen[d] = true
			dirs = append(dirs, d)
		}
	}
	return dirs
}

func launchSafariHUD(hudWindowConfig) bool {
	return false
}

const x11TimestampTimeout = 250 * time.Millisecond

func x11ClipboardTimestamp(ctx context.Context, xclipBin string) (string, bool) {
	if xclipBin == "" {
		return "", false
	}
	callCtx, cancel := context.WithTimeout(ctx, x11TimestampTimeout)
	defer cancel()
	out, err := exec.CommandContext(callCtx, xclipBin, "-selection", "clipboard", "-o", "-t", "TIMESTAMP").Output()
	if err != nil {
		return "", false
	}
	ts := strings.TrimSpace(string(out))
	return ts, ts != ""
}

func watchClipboardEvents(ctx context.Context, onEvent func(isCopyEvent bool)) error {
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if wlPaste, err := exec.LookPath("wl-paste"); err == nil {
			if runWaylandWatch(ctx, wlPaste, onEvent) {
				return nil
			}
		}
	}

	xclipBin, _ := exec.LookPath("xclip")
	lastTS := ""

	ticker := time.NewTicker(clipboardPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			// Skip polling without open terminals.
			if len(findOpenTerminalDirs("")) == 0 {
				continue
			}
			if ts, ok := x11ClipboardTimestamp(ctx, xclipBin); ok {
				if lastTS == "" {
					lastTS = ts
					onEvent(false)
					continue
				}
				if ts != lastTS {
					lastTS = ts
					onEvent(true)
					continue
				}
			}
			onEvent(false)
		}
	}
}

func runWaylandWatch(ctx context.Context, wlPaste string, onEvent func(isCopyEvent bool)) bool {
	cmd := exec.CommandContext(ctx, wlPaste, "--watch", "sh", "-c", "printf '\\n'")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return false
	}
	if err := cmd.Start(); err != nil {
		return false
	}
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		if ctx.Err() != nil {
			break
		}
		if len(findOpenTerminalDirs("")) == 0 {
			continue
		}
		onEvent(true)
	}
	_ = cmd.Wait()
	return ctx.Err() != nil
}
