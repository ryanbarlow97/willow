package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/ryanbarlow97/willow/blob"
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
// Nothing else is copied. The secret key is left out on purpose: a backup
// with both the database and the key lets whoever holds it read the
// two-factor secrets.
func (s *Store) Backup(dir string) (rev int64, objects int, err error) {
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		return 0, 0, fmt.Errorf("%s is not empty; a backup is written to a new directory", dir)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, 0, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, 0, err
	}
	name := filepath.Join(dir, "willow.db")
	if _, err := s.db.Exec("VACUUM INTO ?", name); err != nil {
		return 0, 0, fmt.Errorf("copying the database: %w", err)
	}
	if err := os.Chmod(name, 0o600); err != nil {
		return 0, 0, err
	}
	if err := syncFile(name); err != nil {
		return 0, 0, err
	}
	hashes, rev, err := snapshotObjects(name)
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
	return rev, len(hashes), nil
}

// snapshotObjects returns the objects the database file name refers to and
// its head revision.
func snapshotObjects(name string) (hashes []string, rev int64, err error) {
	db, err := sql.Open("sqlite", "file:"+dsnPath(name)+"?mode=ro")
	if err != nil {
		return nil, 0, err
	}
	defer db.Close()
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
