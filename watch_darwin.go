//go:build darwin

package apply

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const darwinScreensScript = `
ObjC.import("AppKit");
var screens = $.NSScreen.screens;
var count = screens.count;
var pH = count > 0 ? screens.objectAtIndex(0).frame.size.height : 0;
var out = [];
for (var i = 0; i < count; i++) {
	var s = screens.objectAtIndex(i);
	var vf = s.visibleFrame;
	out.push({
		x: Math.round(vf.origin.x),
		y: Math.round(pH - (vf.origin.y + vf.size.height)),
		width: Math.round(vf.size.width),
		height: Math.round(vf.size.height),
		is_primary: i === 0
	});
}
JSON.stringify(out);
`

func detectMonitorWorkAreas() ([]monitorRect, bool) {
	osaBin, err := exec.LookPath("osascript")
	if err != nil {
		return nil, false
	}
	out, err := exec.Command(osaBin, "-l", "JavaScript", "-e", darwinScreensScript).Output()
	if err != nil {
		return nil, false
	}
	var monitors []monitorRect
	if err := json.Unmarshal(out, &monitors); err != nil {
		return nil, false
	}
	return monitors, len(monitors) > 0
}

const (
	defaultSafariOriginX = 80
	defaultSafariOriginY = 80
	initialChangeCount   = -1
)

func findOrphanWatchWorkerPIDs() []int {
	return nil
}

func findOrphanWatchWorkerPID() int {
	return 0
}

func findOpenTerminalDirs(_ string) []string {
	lsofBin, err := exec.LookPath("lsof")
	if err != nil {
		return nil
	}
	uid := strconv.Itoa(os.Getuid())
	out, lsofErr := exec.Command(
		lsofBin, "-a", "-u", uid, "-d", "cwd", "-Fn",
		"-c", "bash", "-c", "zsh", "-c", "fish", "-c", "sh", "-c", "pwsh", "-c", "nu",
	).Output()
	if lsofErr != nil && len(out) == 0 {
		return nil
	}

	seen := make(map[string]bool)
	var dirs []string
	for _, raw := range strings.Split(string(out), "\n") {
		if !strings.HasPrefix(raw, "n") || len(raw) < 2 {
			continue
		}
		dir := strings.TrimSpace(raw[1:])
		if dir == "" || seen[dir] {
			continue
		}
		seen[dir] = true
		dirs = append(dirs, dir)
	}
	return dirs
}

func darwinPasteboardChangeCount() (int, bool) {
	osaBin, err := exec.LookPath("osascript")
	if err != nil {
		return 0, false
	}
	out, err := exec.Command(osaBin, "-l", "JavaScript", "-e", `ObjC.import("AppKit"); $.NSPasteboard.generalPasteboard.changeCount;`).Output()
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, false
	}
	return n, true
}

func launchSafariHUD(cfg hudWindowConfig) bool {
	osaBin, err := exec.LookPath("osascript")
	if err != nil {
		return false
	}
	winX, winY := cfg.WinX, cfg.WinY
	if !cfg.HasPos {
		winX, winY = defaultSafariOriginX, defaultSafariOriginY
	}
	script := `on run argv
	set targetURL to item 1 of argv
	set x1 to (item 2 of argv) as integer
	set y1 to (item 3 of argv) as integer
	set x2 to (item 4 of argv) as integer
	set y2 to (item 5 of argv) as integer
	tell application "Safari"
		activate
		make new document with properties {URL:targetURL}
		set bounds of front window to {x1, y1, x2, y2}
	end tell
end run`
	cmd := exec.Command(
		osaBin, "-e", script, cfg.URL,
		strconv.Itoa(winX), strconv.Itoa(winY),
		strconv.Itoa(winX+cfg.Width), strconv.Itoa(winY+cfg.Height),
	)
	return cmd.Run() == nil
}

func watchClipboardEvents(ctx context.Context, onEvent func(isCopyEvent bool)) error {
	ticker := time.NewTicker(clipboardPollInterval)
	defer ticker.Stop()
	lastCount := initialChangeCount
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if len(findOpenTerminalDirs("")) == 0 {
				continue
			}
			count, ok := darwinPasteboardChangeCount()
			if ok {
				if lastCount == initialChangeCount {
					lastCount = count
					onEvent(false)
					continue
				}
				if count != lastCount {
					lastCount = count
					onEvent(true)
					continue
				}
			}
			onEvent(false)
		}
	}
}
