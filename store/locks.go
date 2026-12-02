package store

import (
	"database/sql"
	"errors"
	"strings"

	"github.com/ryanbarlow97/willow/core"
)

// Lock is an exclusive claim on one file path. Willow requires the committer to
// hold the lock on every existing file they modify or delete (as SVN does for
// svn:needs-lock files), which matches how statistical programming teams assign
// one programmer to one program and removes merge conflicts entirely.
type Lock struct {
	Path       string `json:"path"`
	Owner      string `json:"owner"`
	OwnerName  string `json:"owner_name"`
	Comment    string `json:"comment"`
	AcquiredAt string `json:"acquired_at"`
}

func lockOwner(q querier, path string) (int64, string, error) {
	var id int64
	var name string
	err := q.QueryRow("SELECT l.user_id, u.username FROM locks l JOIN users u ON u.id = l.user_id WHERE l.path = ?", path).Scan(&id, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", nil
	}
	return id, name, err
}

func checkCommitLock(q querier, u *User, path, action string) error {
	owner, name, err := lockOwner(q, path)
	if err != nil {
		return err
	}
	if owner != 0 && owner != u.ID {
		return core.LockConflict("%s is locked by %s", path, name)
	}
	if owner == 0 && action != "A" {
		return core.LockConflict("you must lock %s before changing it (wlw lock %s)", path, path)
	}
	if action == "A" {
		// A new file: nobody else may have reserved its name, in any spelling.
		return reservedByOther(q, u, path, "add")
	}
	return nil
}

// reservedByOther refuses path if someone else holds a lock on a name that
// differs from it only in letter case or Unicode normalisation: a lock names
// a file, and on a Windows desktop both names are one file.
func reservedByOther(q querier, u *User, path, verb string) error {
	rows, err := q.Query(`SELECT l.path, u.username FROM locks l JOIN users u ON u.id = l.user_id
		WHERE l.user_id != ? AND l.path != ? AND willow_fold(l.path) = ?`, u.ID, path, pathFold(path))
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		var other, name string
		if err := rows.Scan(&other, &name); err != nil {
			return err
		}
		return core.LockConflict("cannot %s %s: %s has locked %s, which differs only in letter case or Unicode normalisation", verb, path, name, other)
	}
	return rows.Err()
}

// LockRequest asks for exclusive locks. A working-copy client must state, in
// Bases, the content hash it has for every path ("" for a file it does not
// have), and the lock is refused if that copy is out of date, so nobody starts
// editing an old version. Callers without a working copy (the web UI) lock
// the head version explicitly with Head. Force and Reason are for an
// administrator releasing someone else's lock.
type LockRequest struct {
	Paths   []string          `json:"paths"`
	Bases   map[string]string `json:"bases,omitempty"`
	Head    bool              `json:"head,omitempty"`
	Comment string            `json:"comment"`
	Force   bool              `json:"force"`
	Reason  string            `json:"reason"`
}

// AcquireLocks locks paths for u, all or nothing.
func (s *Store) AcquireLocks(u *User, req LockRequest) ([]Lock, error) {
	if err := requireWriter(u); err != nil {
		return nil, err
	}
	paths, comment := req.Paths, req.Comment
	if len(paths) == 0 {
		return nil, core.BadRequest("no paths given")
	}
	bases := map[string]string{}
	for k, v := range req.Bases {
		n, err := core.NormPath(k)
		if err != nil {
			return nil, err
		}
		bases[n] = v
	}
	err := s.tx(func(t *sql.Tx) error {
		h, _, err := head(t)
		if err != nil {
			return err
		}
		for _, raw := range paths {
			p, err := core.MustFilePath(raw)
			if err != nil {
				return err
			}
			if err := requireLevel(t, u, LevelContribute, p); err != nil {
				return err
			}
			if dir, err := isDirAt(t, p, h); err != nil {
				return err
			} else if dir {
				return core.BadRequest("%s is a directory; lock individual files", p)
			}
			base, ok := bases[p]
			if !ok && !req.Head {
				return core.BadRequest("lock %s: state the version you have (bases) or lock the head version explicitly", p)
			}
			cur, err := fileAt(t, p, h)
			if err != nil {
				return err
			}
			curBlob := ""
			if cur != nil {
				curBlob = cur.Blob
			}
			if ok && curBlob != base {
				return core.OutOfDate("your copy of %s is out of date; run 'wlw update' before locking it", p)
			}
			if cur == nil {
				// A lock on a path with no file reserves the name for a new
				// one, so it must be a name a commit could add. Without
				// this, "ADAM/adsl.sas" could be locked beside the lock
				// someone else holds on adam/adsl.sas, and on a Windows
				// desktop both are the same file.
				if err := checkNewPath(t, p, h, nil); err != nil {
					var ce *core.Error
					if errors.As(err, &ce) {
						return core.BadRequest("cannot lock %s: %s", p, strings.TrimPrefix(ce.Message, "cannot add "+p+": "))
					}
					return err
				}
				if err := reservedByOther(t, u, p, "lock"); err != nil {
					return err
				}
			}
			owner, name, err := lockOwner(t, p)
			if err != nil {
				return err
			}
			if owner == u.ID {
				continue
			}
			if owner != 0 {
				return core.LockConflict("%s is already locked by %s", p, name)
			}
			if _, err := t.Exec("INSERT INTO locks(path, user_id, comment, acquired_at) VALUES (?,?,?,?)", p, u.ID, comment, core.Now()); err != nil {
				return err
			}
			if err := appendAudit(t, u, "lock.acquire", p, map[string]any{"comment": comment}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var out []Lock
	for _, raw := range paths {
		p, _ := core.NormPath(raw)
		ls, err := s.Locks(p)
		if err != nil {
			return nil, err
		}
		for _, l := range ls {
			if l.Path == p {
				out = append(out, l)
			}
		}
	}
	return out, nil
}

// ReleaseLocks unlocks paths held by u (or by anyone, for an admin of the
// project with Force and a Reason).
func (s *Store) ReleaseLocks(u *User, req LockRequest) error {
	paths, force := req.Paths, req.Force
	return s.tx(func(t *sql.Tx) error {
		acc, err := loadAccess(t, u)
		if err != nil {
			return err
		}
		for _, raw := range paths {
			p, err := core.MustFilePath(raw)
			if err != nil {
				return err
			}
			owner, name, err := lockOwner(t, p)
			if err != nil {
				return err
			}
			// Your own lock you can always give up; of a file you cannot
			// see you are not told whether it is locked, or by whom.
			if owner != u.ID && !acc.Can(p) {
				return core.NotFound("%s not found", p)
			}
			if owner == 0 {
				return core.BadRequest("%s is not locked", p)
			}
			if owner != u.ID && !force {
				return core.LockConflict("%s is locked by %s, not you", p, name)
			}
			if owner != u.ID && (u.readOnly() || !acc.CanManage(p)) {
				return core.Forbidden("only administrators of the project can release other users' locks")
			}
			if _, err := t.Exec("DELETE FROM locks WHERE path = ?", p); err != nil {
				return err
			}
			action := "lock.release"
			if owner != u.ID {
				action = "lock.break"
				if strings.TrimSpace(req.Reason) == "" {
					return core.BadRequest("a reason is required to release another user's lock")
				}
			}
			if err := appendAudit(t, u, action, p, map[string]any{"owner": name, "reason": req.Reason}); err != nil {
				return err
			}
		}
		return nil
	})
}

// Locks lists locks at or under prefix.
func (s *Store) Locks(prefix string) ([]Lock, error) {
	p, err := core.NormPath(prefix)
	if err != nil {
		return nil, err
	}
	frag, args := underPrefix("l.path", p)
	rows, err := s.db.Query(`SELECT l.path, u.username, u.full_name, l.comment, l.acquired_at
		FROM locks l JOIN users u ON u.id = l.user_id WHERE `+frag+` ORDER BY l.path`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Lock
	for rows.Next() {
		var l Lock
		if err := rows.Scan(&l.Path, &l.Owner, &l.OwnerName, &l.Comment, &l.AcquiredAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
