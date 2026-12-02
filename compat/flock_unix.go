//go:build unix

package compat

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// TryLock takes an operating system lock on f without waiting: a shared
// one, or an exclusive one. The system releases it when f is closed or the
// process exits, so a killed command leaves no stale lock.
func TryLock(f *os.File, exclusive bool) error {
	how := unix.LOCK_SH
	if exclusive {
		how = unix.LOCK_EX
	}
	err := unix.Flock(int(f.Fd()), how|unix.LOCK_NB)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, unix.EWOULDBLOCK):
		return ErrLockBusy
	case errors.Is(err, unix.ENOLCK), errors.Is(err, unix.EOPNOTSUPP), errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.ENOSYS):
		return ErrLockUnsupported
	}
	return err
}
