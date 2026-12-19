//go:build linux || darwin

package apply

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

func configureDetachedCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func terminateWatchPID(pid int) error {
	if pid <= 0 || pid == os.Getpid() {
		return nil
	}
	return syscall.Kill(pid, syscall.SIGTERM)
}

func forceKillWatchPID(pid int) error {
	if pid <= 0 || pid == os.Getpid() {
		return nil
	}
	return syscall.Kill(pid, syscall.SIGKILL)
}

func isWatchProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func tryAcquireFileLock(path string) (*os.File, bool, error) {
	f, err := openLockHandle(path)
	if err != nil {
		return nil, false, err
	}
	for {
		lockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if lockErr == nil {
			return f, true, nil
		}
		if errors.Is(lockErr, syscall.EINTR) {
			continue
		}
		_ = f.Close()
		if errors.Is(lockErr, syscall.EWOULDBLOCK) || errors.Is(lockErr, syscall.EAGAIN) {
			return nil, false, nil
		}
		return nil, false, lockErr
	}
}

func acquireBlockingFileLock(path string) (*os.File, error) {
	f, err := openLockHandle(path)
	if err != nil {
		return nil, err
	}
	for {
		lockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if lockErr == nil {
			return f, nil
		}
		if errors.Is(lockErr, syscall.EINTR) {
			continue
		}
		_ = f.Close()
		return nil, lockErr
	}
}

func releaseFileLock(f *os.File) {
	if f == nil {
		return
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}
