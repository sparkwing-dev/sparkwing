//go:build windows

package bincache

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

const executableName = "pipelines.exe"

const cacheLockBytes = 1 << 30

func tryCacheLock(file *os.File) (bool, error) {
	var overlapped windows.Overlapped
	err := windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, cacheLockBytes, 0, &overlapped)
	if err != nil {
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func cacheUnlock(file *os.File) error {
	var overlapped windows.Overlapped
	return windows.UnlockFileEx(windows.Handle(file.Fd()), 0, cacheLockBytes, 0, &overlapped)
}
