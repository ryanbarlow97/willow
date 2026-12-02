package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/ryanbarlow97/willow/blob"
	"github.com/ryanbarlow97/willow/core"
)

// Backup writes a copy of the repository to dir, which must not exist yet or
// be empty, and reports the head revision of the copy and how many objects
// it holds. It is safe while the server runs: the database is copied as one
// consistent snapshot, which a copy of the files is not (changes the
// database has not yet folded into willow.db are in a file beside it). The
// objects copied are the ones the snapshot names, each checked against its
// hash on the way; they are immutable and stored before the database names
// them, so all of them are there to copy.
//
// Nothing else is copied: not a file that a server built on Willow keeps
// beside the repository, such as a key that must not travel with the
// database it protects.
func (s *Store) Backup(dir string) (rev int64, objects int, err error) {
	if s.readOnly {
		return 0, 0, errReadOnly
	}
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		return 0, 0, fmt.Errorf("%s is not empty; a backup is written to a new directory", dir)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, 0, err
	}
	return s.backupTo(dir)
}

// backupTo is Backup into a directory that was empty when Backup looked.
func (s *Store) backupTo(dir string) (rev int64, objects int, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, 0, err
	}
	// The database is copied under another name, which this backup claims
	// for itself, and gets its own name last: once it is known to be a copy
	// this store may make (admit), since a command that began before
	// another server took the repository over must not leave a backup of it
	// behind, and once every object it names is beside it.
	name, part := filepath.Join(dir, "willow.db"), filepath.Join(dir, "willow.db.part")
	claim, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return 0, 0, fmt.Errorf("another backup is being written to %s", dir)
		}
		return 0, 0, err
	}
	claim.Close()
	defer os.Remove(part)
	// Only now is it known that no other backup is being written here; one
	// may have finished here since the directory was seen to be empty.
	if entries, err := os.ReadDir(dir); err != nil {
		return 0, 0, err
	} else if len(entries) != 1 {
		return 0, 0, fmt.Errorf("%s is not empty; a backup is written to a new directory", dir)
	}
	if _, err := s.db.Exec("VACUUM INTO ?", part); err != nil {
		return 0, 0, fmt.Errorf("copying the database: %w", err)
	}
	if err := os.Chmod(part, 0o600); err != nil {
		return 0, 0, err
	}
	if err := syncFile(part); err != nil {
		return 0, 0, err
	}
	hashes, rev, err := s.snapshotObjects(part)
	var refused *core.Error
	if errors.As(err, &refused) {
		return 0, 0, err
	}
	if err != nil {
		return 0, 0, fmt.Errorf("reading the copied database: %w", err)
	}
	dst, err := blob.Open(filepath.Join(dir, "objects"))
	if err != nil {
		return 0, 0, err
	}
	for _, h := range hashes {
		obj, _, err := s.Blobs.Open(h)
		if err != nil {
			return 0, 0, fmt.Errorf("the backup is incomplete: %w", err)
		}
		_, err = dst.PutFrom(h, obj)
		obj.Close()
		if err != nil {
			return 0, 0, err
		}
	}
	// No other backup can have put a database here: none could claim the
	// directory while this one held it. Were one there all the same, it
	// stays.
	if _, err := os.Lstat(name); err == nil {
		return 0, 0, fmt.Errorf("%s already holds a backup", dir)
	}
	if err := os.Rename(part, name); err != nil {
		return 0, 0, err
	}
	return rev, len(hashes), nil
}

// snapshotObjects returns the objects the database file name, a copy of
// this repository's, refers to and its head revision.
func (s *Store) snapshotObjects(name string) (hashes []string, rev int64, err error) {
	db, err := sql.Open("sqlite", "file:"+dsnPath(name)+"?mode=ro")
	if err != nil {
		return nil, 0, err
	}
	defer db.Close()
	if err := s.admit(db); err != nil {
		return nil, 0, err
	}
	if rev, _, err = head(db); err != nil {
		return nil, 0, err
	}
	rows, err := db.Query("SELECT hash FROM blobs ORDER BY hash")
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, 0, err
		}
		hashes = append(hashes, h)
	}
	return hashes, rev, rows.Err()
}

func syncFile(name string) error {
	f, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
