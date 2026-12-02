//go:build !unix && !windows

package compat

import "os"

// TryLock has no lock to take on this system.
func TryLock(*os.File, bool) error { return ErrLockUnsupported }
