package client

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/ryanbarlow97/willow/compat"
)

// The working copy lock serialises wlw commands on one workspace, as git's
// index.lock and SVN's working copy lock do: without it, an editor polling
// 'wlw status --json' or a second terminal can load the manifest while an
// update is rewriting it, and the last Save wins, forgetting files the other
// command wrote or deleted.
//
// Unlike git's lock file, it is an operating system lock (flock on Unix,
// LockFileEx on Windows), which the system releases when the process exits,
// so a crashed or killed command never leaves a stale lock to clean up.

// wcLockWait is how long a command waits for another to finish.
var wcLockWait = 30 * time.Second

// acquire takes the workspace's lock, waiting up to wcLockWait.
func (w *Workspace) acquire() error {
	exclusive := true
	f, err := os.OpenFile(w.meta("lock"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		// A read-only workspace (a snapshot or read-only mount) can still be
		// read under a shared lock, which a read-only descriptor can take even
		// on NFS; nothing can be saved there anyway. If the lock file cannot
		// even be created there, read it unlocked.
		w.readOnly = true // without the exclusive lock, never save
		f, err = os.Open(w.meta("lock"))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("opening the workspace lock: %w", err)
		}
		exclusive = false
	}
	deadline := time.Now().Add(wcLockWait)
	for {
		err := compat.TryLock(f, exclusive)
		switch {
		case err == nil:
			w.lock = f
			return nil
		case errors.Is(err, compat.ErrLockUnsupported):
			// Some network shares cannot lock: run unlocked, as before.
			f.Close()
			return nil
		case !errors.Is(err, compat.ErrLockBusy):
			f.Close()
			return fmt.Errorf("locking the workspace: %w", err)
		case time.Now().After(deadline):
			f.Close()
			return fmt.Errorf("another wlw command (or an editor running wlw) is using %s; waited %s, try again when it has finished", w.Dir, wcLockWait)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Close releases the workspace lock. Exiting the process also releases it.
func (w *Workspace) Close() error {
	if w.lock == nil {
		return nil
	}
	f := w.lock
	w.lock = nil
	return f.Close() // closing the descriptor drops the lock
}
