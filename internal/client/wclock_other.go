//go:build !unix && !windows

package client

import "os"

func tryLock(*os.File, bool) error { return errLockUnsupported }
