//go:build windows

package apply

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func configureDetachedCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW,
	}
}

func terminateWatchPID(pid int) error {
	if pid <= 0 || pid == os.Getpid() {
		return nil
	}
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer func() {
		_ = windows.CloseHandle(h)
	}()
	return windows.TerminateProcess(h, 0)
}

func forceKillWatchPID(pid int) error {
	return terminateWatchPID(pid)
}

func isWatchProcessAlive(pid int) bool {
	return isWindowsPIDAlive(pid)
}

func findOrphanWatchWorkerPIDs() []int {
	return nil
}

func findOrphanWatchWorkerPID() int {
	return 0
}

func tryAcquireFileLock(path string) (*os.File, bool, error) {
	f, err := openLockHandle(path)
	if err != nil {
		return nil, false, err
	}
	var ov windows.Overlapped
	lockErr := windows.LockFileEx(
		windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, &ov,
	)
	if lockErr == nil {
		return f, true, nil
	}
	_ = f.Close()
	if errors.Is(lockErr, windows.ERROR_LOCK_VIOLATION) {
		return nil, false, nil
	}
	return nil, false, lockErr
}

func acquireBlockingFileLock(path string) (*os.File, error) {
	f, err := openLockHandle(path)
	if err != nil {
		return nil, err
	}
	var ov windows.Overlapped
	if lockErr := windows.LockFileEx(
		windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK,
		0, 1, 0, &ov,
	); lockErr != nil {
		_ = f.Close()
		return nil, lockErr
	}
	return f, nil
}

func releaseFileLock(f *os.File) {
	if f == nil {
		return
	}
	var ov windows.Overlapped
	_ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &ov)
	_ = f.Close()
}

const (
	wmDestroy            = 0x0002
	wmClose              = 0x0010
	wmClipboardUpdate    = 0x031D
	hwndMessage          = ^uintptr(2)
	monitorInfoPrimary   = 1
	winStillActiveStatus = 259
)

var (
	winUser32                    = windows.NewLazySystemDLL("user32.dll")
	winKernel32                  = windows.NewLazySystemDLL("kernel32.dll")
	procEnumDisplayMonitors      = winUser32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW          = winUser32.NewProc("GetMonitorInfoW")
	procRegisterClassExW         = winUser32.NewProc("RegisterClassExW")
	procCreateWindowExW          = winUser32.NewProc("CreateWindowExW")
	procDestroyWindow            = winUser32.NewProc("DestroyWindow")
	procDefWindowProcW           = winUser32.NewProc("DefWindowProcW")
	procGetMessageW              = winUser32.NewProc("GetMessageW")
	procTranslateMessage         = winUser32.NewProc("TranslateMessage")
	procDispatchMessageW         = winUser32.NewProc("DispatchMessageW")
	procPostMessageW             = winUser32.NewProc("PostMessageW")
	procPostQuitMessage          = winUser32.NewProc("PostQuitMessage")
	procAddClipboardFormatLst    = winUser32.NewProc("AddClipboardFormatListener")
	procRemoveClipboardFormatLst = winUser32.NewProc("RemoveClipboardFormatListener")
	procGetClipboardSeqNum       = winUser32.NewProc("GetClipboardSequenceNumber")
	procGetModuleHandleW         = winKernel32.NewProc("GetModuleHandleW")

	monitorEnumMu   sync.Mutex
	monitorEnumList []monitorRect
)

type winRect struct {
	Left, Top, Right, Bottom int32
}

type winMonitorInfo struct {
	CbSize    uint32
	RcMonitor winRect
	RcWork    winRect
	DwFlags   uint32
}

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type winPoint struct {
	X, Y int32
}

type winMsg struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      winPoint
}

func monitorEnumCallback(hMonitor, _, _, _ uintptr) uintptr {
	var mi winMonitorInfo
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	ret, _, _ := procGetMonitorInfoW.Call(hMonitor, uintptr(unsafe.Pointer(&mi)))
	if ret != 0 {
		monitorEnumList = append(monitorEnumList, monitorRect{
			X:         int(mi.RcWork.Left),
			Y:         int(mi.RcWork.Top),
			Width:     int(mi.RcWork.Right - mi.RcWork.Left),
			Height:    int(mi.RcWork.Bottom - mi.RcWork.Top),
			IsPrimary: mi.DwFlags&monitorInfoPrimary != 0,
		})
	}
	return 1
}

var monitorCallbackPtr = windows.NewCallback(monitorEnumCallback)

func detectMonitorWorkAreas() ([]monitorRect, bool) {
	monitorEnumMu.Lock()
	defer monitorEnumMu.Unlock()

	monitorEnumList = nil
	ret, _, _ := procEnumDisplayMonitors.Call(0, 0, monitorCallbackPtr, 0)
	if ret == 0 || len(monitorEnumList) == 0 {
		return nil, false
	}
	out := make([]monitorRect, len(monitorEnumList))
	copy(out, monitorEnumList)
	return out, true
}

func isWindowsPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		// Elevated processes return access denied.
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer func() {
		_ = windows.CloseHandle(h)
	}()
	var exitCode uint32
	if err := windows.GetExitCodeProcess(h, &exitCode); err != nil {
		return false
	}
	return exitCode == winStillActiveStatus
}

func findOpenTerminalDirs(termDir string) []string {
	seen := make(map[string]bool)
	var dirs []string

	addDir := func(d string) {
		trimmed := strings.TrimSpace(d)
		if trimmed == "" || seen[trimmed] {
			return
		}
		seen[trimmed] = true
		dirs = append(dirs, trimmed)
	}

	if termDir != "" {
		if entries, readErr := os.ReadDir(termDir); readErr == nil {
			for _, entry := range entries {
				name := entry.Name()
				if entry.IsDir() || !strings.HasSuffix(name, ".cwd") {
					continue
				}
				full := filepath.Join(termDir, name)
				pidStr := strings.TrimSuffix(name, ".cwd")
				pid, convErr := strconv.Atoi(pidStr)
				if convErr != nil || !isWindowsPIDAlive(pid) {
					_ = os.Remove(full)
					continue
				}
				if raw, rErr := os.ReadFile(full); rErr == nil {
					addDir(string(raw))
				}
			}
		}
	}

	for _, d := range openVSCodeWorkspaceDirs() {
		addDir(d)
	}
	if cwd, err := os.Getwd(); err == nil {
		addDir(cwd)
	}
	return dirs
}

func watchClipboardEvents(ctx context.Context, onEvent func(isCopyEvent bool)) error {
	notifyCh := make(chan struct{}, 1)
	hwndCh := make(chan uintptr, 1)
	errCh := make(chan error, 1)

	go runClipboardMessageLoop(notifyCh, hwndCh, errCh)

	var hwnd uintptr
	select {
	case hwnd = <-hwndCh:
	case loopErr := <-errCh:
		if loopErr != nil {
			return runFallbackClipboardTicker(ctx, onEvent)
		}
		return nil
	case <-ctx.Done():
		return nil
	}

	for {
		select {
		case <-ctx.Done():
			if hwnd != 0 {
				_, _, _ = procPostMessageW.Call(hwnd, wmClose, 0, 0)
			}
			return nil
		case <-notifyCh:
			onEvent(true)
		case loopErr := <-errCh:
			if loopErr != nil {
				return runFallbackClipboardTicker(ctx, onEvent)
			}
			return nil
		}
	}
}

func runFallbackClipboardTicker(ctx context.Context, onEvent func(isCopyEvent bool)) error {
	ticker := time.NewTicker(clipboardPollInterval)
	defer ticker.Stop()
	lastSeq, _, _ := procGetClipboardSeqNum.Call()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			seq, _, _ := procGetClipboardSeqNum.Call()
			isCopy := seq != 0 && seq != lastSeq
			if seq != 0 {
				lastSeq = seq
			}
			onEvent(isCopy)
		}
	}
}

func runClipboardMessageLoop(notifyCh chan<- struct{}, hwndCh chan<- uintptr, errCh chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	className, err := windows.UTF16PtrFromString("RetaClipboardWatchClass")
	if err != nil {
		errCh <- err
		return
	}
	winTitle, err := windows.UTF16PtrFromString("RetaClipboardWatch")
	if err != nil {
		errCh <- err
		return
	}
	hInst, _, _ := procGetModuleHandleW.Call(0)

	wndProc := windows.NewCallback(func(hwnd, msg, wParam, lParam uintptr) uintptr {
		switch msg {
		case wmClipboardUpdate:
			select {
			case notifyCh <- struct{}{}:
			default:
			}
			return 0
		case wmClose:
			_, _, _ = procDestroyWindow.Call(hwnd)
			return 0
		case wmDestroy:
			_, _, _ = procPostQuitMessage.Call(0)
			return 0
		default:
			ret, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
			return ret
		}
	})

	wc := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		LpfnWndProc:   wndProc,
		HInstance:     hInst,
		LpszClassName: className,
	}
	_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	hwnd, _, createErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(winTitle)),
		0, 0, 0, 0, 0,
		hwndMessage, 0, hInst, 0,
	)
	if hwnd == 0 {
		errCh <- createErr
		return
	}

	if ret, _, lstErr := procAddClipboardFormatLst.Call(hwnd); ret == 0 {
		_, _, _ = procDestroyWindow.Call(hwnd)
		errCh <- lstErr
		return
	}
	defer func() {
		_, _, _ = procRemoveClipboardFormatLst.Call(hwnd)
	}()

	hwndCh <- hwnd

	var msg winMsg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}
	errCh <- nil
}
