// Package compat holds what each operating system does its own way, as
// git's compat directory does: one function, written once for each system
// in _unix.go, _windows.go and _other.go files, so that the code that calls
// it reads the same everywhere.
package compat

import "errors"

// ErrLockBusy is returned by TryLock when another process holds the lock.
var ErrLockBusy = errors.New("lock is held")

// ErrLockUnsupported is returned by TryLock on file systems without locking
// (some network shares).
var ErrLockUnsupported = errors.New("file locking is not supported here")
