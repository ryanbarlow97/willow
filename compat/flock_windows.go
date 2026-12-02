//go:build windows

package compat

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// TryLock takes an operating system lock on f without waiting: a shared
// one, or an exclusive one. The system releases it when f is closed or the
// process exits, so a killed command leaves no stale lock.
func TryLock(f *os.File, exclusive bool) error {
	var ol windows.Overlapped
	flags := uint32(windows.LOCKFILE_FAIL_IMMEDIATELY)
	if exclusive {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	err := windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &ol)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, windows.ERROR_LOCK_VIOLATION), errors.Is(err, windows.ERROR_IO_PENDING):
		return ErrLockBusy
	case errors.Is(err, windows.ERROR_NOT_SUPPORTED), errors.Is(err, windows.ERROR_INVALID_FUNCTION):
		return ErrLockUnsupported
	}
	return err
}
