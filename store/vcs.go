package store

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/ryanbarlow97/willow/core"
	"github.com/ryanbarlow97/willow/diff"
)

// FileChange is one file entry of a changeset.
type FileChange struct {
	Path   string `json:"path"`
	Action string `json:"action"` // A, M or D
	Blob   string `json:"blob"`   // empty for deletes
	Size   int64  `json:"size"`
	// Exec is the executable flag (svn:executable, git's 100755): a working
	// copy on Linux or macOS checks the file out executable.
	Exec bool `json:"exec,omitempty"`
	// From and FromRev make an add a copy with history, as svn copy does: a
	// rename is such an add plus a delete of From in the same changeset, and
	// history and blame continue through From as of FromRev.
	From    string `json:"from,omitempty"`
	FromRev int64  `json:"from_rev,omitempty"`
}

// Changeset is Willow's unit of history: a server-created, hash-chained record
// of the files one commit changed relative to its parent.
type Changeset struct {
	Rev       int64        `json:"rev"`
	ID        string       `json:"id"`
	ParentID  string       `json:"parent_id"`
	Author    string       `json:"author"`
	Message   string       `json:"message"`
	CreatedAt string       `json:"created_at"`
	Changes   []FileChange `json:"changes,omitempty"`
	// Version is the hashed encoding the id was computed with (see
	// changesetID).
	Version int `json:"v"`

	// others holds the paths of changes Log left out because they are
	// outside the requested prefix, so RedactChangeset still sees every file
	// the revision touched.
	others []string
}

type changesetHashInput struct {
	Version   int    `json:"v"`
	Rev       int64  `json:"rev"`
	Parent    string `json:"parent"`
	Author    string `json:"author"`
	Message   string `json:"message"`
	CreatedAt string `json:"created_at"`
	Changes   any    `json:"changes"` // []fileChangeV1 or []fileChangeV2
}

// fileChangeV1 is a file change as version 1 changesets hash it.
type fileChangeV1 struct {
	Path   string `json:"path"`
	Action string `json:"action"`
	Blob   string `json:"blob"`
	Size   int64  `json:"size"`
}

// fileChangeV2 adds the executable flag and the copy source. Every field is
// always encoded, so the encoding never depends on omitempty rules.
type fileChangeV2 struct {
	Path    string `json:"path"`
	Action  string `json:"action"`
	Blob    string `json:"blob"`
	Size    int64  `json:"size"`
	Exec    bool   `json:"exec"`
	From    string `json:"from"`
	FromRev int64  `json:"from_rev"`
}

// changesetHashVersion versions the hashed encoding new changesets use.
// Changing the fields or their order requires a new version, and
// verification must keep computing old versions the old way.
const changesetHashVersion = 2

func changesetID(c *Changeset) string {
	in := changesetHashInput{c.Version, c.Rev, c.ParentID, c.Author, c.Message, c.CreatedAt, nil}
	if c.Version == 1 {
		v1 := make([]fileChangeV1, len(c.Changes))
		for i, f := range c.Changes {
			v1[i] = fileChangeV1{f.Path, f.Action, f.Blob, f.Size}
		}
		in.Changes = v1
	} else {
		v2 := make([]fileChangeV2, len(c.Changes))
		for i, f := range c.Changes {
			v2[i] = fileChangeV2{f.Path, f.Action, f.Blob, f.Size, f.Exec, f.From, f.FromRev}
		}
		in.Changes = v2
	}
	return core.HashObject(in)
}

// Entry is a file as it exists at some revision.
type Entry struct {
	Path string `json:"path"`
	Blob string `json:"blob"`
	Size int64  `json:"size"`
	Rev  int64  `json:"rev"` // revision that last changed the file
	Exec bool   `json:"exec,omitempty"`
}

// ---------------------------------------------------------------- blobs

// PutBlob stores content uploaded by u after checking its hash, and records
// that u possesses it (see canAttach).
func (s *Store) PutBlob(u *User, hash string, data []byte) error {
	return s.PutBlobFrom(u, hash, bytes.NewReader(data))
}

// PutBlobFrom is PutBlob for content that arrives as a stream, as an upload
// does: it is stored as it is read and never held in memory whole.
func (s *Store) PutBlobFrom(u *User, hash string, r io.Reader) error {
	if err := requireWriter(u); err != nil {
		return err
	}
	if s.readOnly {
		return errReadOnly // before any of r is read
	}
	size, err := s.Blobs.PutFrom(hash, r)
	if err != nil {
		return err
	}
	// Recorded in a write transaction like every other write, which waits
	// its turn in this process. Written straight to the pool, each upload
	// would hold a connection while it waited for the database's write
	// lock, and a commit's worth of uploads would leave none for anyone.
	return s.tx(func(t *sql.Tx) error {
		if _, err := t.Exec("INSERT OR IGNORE INTO blobs(hash, size, created_at) VALUES (?,?,?)", hash, size, core.Now()); err != nil {
			return err
		}
		_, err := t.Exec("INSERT OR IGNORE INTO blob_uploads(hash, user_id) VALUES (?,?)", hash, u.ID)
		return err
	})
}

// PutContent stores content on behalf of u and returns its hash.
func (s *Store) PutContent(u *User, data []byte) (string, error) {
	h := core.HashBytes(data)
	return h, s.PutBlob(u, h, data)
}

// MissingBlobs returns the hashes u must upload: those the server lacks and
// those u has not shown it possesses. It never reveals whether other users'
// content exists.
func (s *Store) MissingBlobs(u *User, hashes []string) []string {
	out := []string{}
	for _, h := range hashes {
		if !s.Blobs.Has(h) || !s.canAttach(s.db, u, h) {
			out = append(out, h)
		}
	}
	return out
}

func blobSize(q querier, h string) (int64, bool) {
	var n int64
	if err := q.QueryRow("SELECT size FROM blobs WHERE hash = ?", h).Scan(&n); err != nil {
		return 0, false
	}
	return n, true
}

// ---------------------------------------------------------------- reads

func head(q querier) (int64, string, error) {
	var rev int64
	var id string
	err := q.QueryRow("SELECT rev, id FROM changesets ORDER BY rev DESC LIMIT 1").Scan(&rev, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, GenesisHash, nil
	}
	return rev, id, err
}

// Head returns the latest revision number (0 for an empty repository).
func (s *Store) Head() (int64, error) {
	r, _, err := head(s.db)
	return r, err
}

func (s *Store) resolveRev(rev int64) (int64, error) {
	h, err := s.Head()
	if err != nil {
		return 0, err
	}
	if rev <= 0 || rev > h {
		if rev > h {
			return 0, core.NotFound("revision r%d does not exist (head is r%d)", rev, h)
		}
		return h, nil
	}
	return rev, nil
}

// fileChangeCols are the columns scanFileChange reads, in its order.
const fileChangeCols = "path, action, blob, size, exec, from_path, from_rev"

func scanFileChange(row interface{ Scan(...any) error }, f *FileChange, extra ...any) error {
	return row.Scan(append([]any{&f.Path, &f.Action, &f.Blob, &f.Size, &f.Exec, &f.From, &f.FromRev}, extra...)...)
}

// lastChange returns the latest change (any action) to path at or before
// rev, and the revision it was made in (0 and no error if there is none).
func lastChange(q querier, path string, rev int64) (FileChange, int64, error) {
	var f FileChange
	var at int64
	err := scanFileChange(q.QueryRow(`SELECT `+fileChangeCols+`, rev FROM file_changes WHERE path = ? AND rev <= ? ORDER BY rev DESC LIMIT 1`,
		path, rev), &f, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return FileChange{}, 0, nil
	}
	return f, at, err
}

// fileAt returns the file at path as of rev, or nil if it does not exist.
func fileAt(q querier, path string, rev int64) (*Entry, error) {
	f, at, err := lastChange(q, path, rev)
	if err != nil || at == 0 || f.Action == "D" {
		return nil, err
	}
	return &Entry{Path: path, Blob: f.Blob, Size: f.Size, Rev: at, Exec: f.Exec}, nil
}

// isDirAt reports whether any file exists strictly below path at rev.
func isDirAt(q querier, path string, rev int64) (bool, error) {
	entries, err := tree(q, path+"/", rev, 1)
	return len(entries) > 0, err
}

func tree(q querier, prefix string, rev int64, limit int) ([]Entry, error) {
	var where string
	var args []any
	if dir, ok := strings.CutSuffix(prefix, "/"); ok { // strictly-below form used by isDirAt
		where, args = "path >= ? AND path < ?", []any{prefix, dir + "0"}
	} else {
		where, args = underPrefix("path", prefix)
	}
	q2 := `SELECT path, action, blob, size, exec, MAX(rev) FROM file_changes WHERE rev <= ? AND ` + where + ` GROUP BY path ORDER BY path`
	rows, err := q.Query(q2, append([]any{rev}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		var e Entry
		var action string
		if err := rows.Scan(&e.Path, &action, &e.Blob, &e.Size, &e.Exec, &e.Rev); err != nil {
			return nil, err
		}
		if action == "D" {
			continue
		}
		out = append(out, e)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, rows.Err()
}

// Tree lists every file at or under prefix as of rev (0 = head).
func (s *Store) Tree(prefix string, rev int64) (int64, []Entry, error) {
	p, err := core.NormPath(prefix)
	if err != nil {
		return 0, nil, err
	}
	r, err := s.resolveRev(rev)
	if err != nil {
		return 0, nil, err
	}
	entries, err := tree(s.db, p, r, 0)
	return r, entries, err
}

// Listing is one directory level.
type Listing struct {
	Rev   int64    `json:"rev"`
	Path  string   `json:"path"`
	Dirs  []string `json:"dirs"`
	Files []Entry  `json:"files"`
}

// List returns the immediate children of a directory at rev.
func (s *Store) List(dir string, rev int64) (*Listing, error) {
	r, entries, err := s.Tree(dir, rev)
	if err != nil {
		return nil, err
	}
	d, _ := core.NormPath(dir)
	l := &Listing{Rev: r, Path: d}
	seen := map[string]bool{}
	for _, e := range entries {
		if e.Path == d {
			return nil, core.BadRequest("%s is a file", d)
		}
		rest := strings.TrimPrefix(e.Path, d)
		rest = strings.TrimPrefix(rest, "/")
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			if name := rest[:i]; !seen[name] {
				seen[name] = true
				l.Dirs = append(l.Dirs, name)
			}
			continue
		}
		l.Files = append(l.Files, e)
	}
	if d != "" && len(entries) == 0 {
		return nil, core.NotFound("%s does not exist at r%d", d, r)
	}
	return l, nil
}

// Stat returns the file at path and rev (0 = head), or a not-found error.
func (s *Store) Stat(path string, rev int64) (*Entry, error) {
	p, err := core.MustFilePath(path)
	if err != nil {
		return nil, err
	}
	r, err := s.resolveRev(rev)
	if err != nil {
		return nil, err
	}
	e, err := fileAt(s.db, p, r)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, core.NotFound("%s does not exist at r%d", p, r)
	}
	return e, nil
}

// ReadFile returns the content of path at rev.
func (s *Store) ReadFile(path string, rev int64) ([]byte, *Entry, error) {
	e, err := s.Stat(path, rev)
	if err != nil {
		return nil, nil, err
	}
	data, err := s.Blobs.Get(e.Blob)
	return data, e, err
}

// changesetCols are the columns scanChangeset reads, in its order.
const changesetCols = "rev, id, parent_id, author, message, created_at, v"

func scanChangeset(row interface{ Scan(...any) error }) (*Changeset, error) {
	var c Changeset
	if err := row.Scan(&c.Rev, &c.ID, &c.ParentID, &c.Author, &c.Message, &c.CreatedAt, &c.Version); err != nil {
		return nil, err
	}
	return &c, nil
}

func changes(q querier, rev int64) ([]FileChange, error) {
	rows, err := q.Query("SELECT "+fileChangeCols+" FROM file_changes WHERE rev = ? ORDER BY path", rev)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FileChange
	for rows.Next() {
		var f FileChange
		if err := scanFileChange(rows, &f); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Changeset returns one revision with its file changes.
func (s *Store) Changeset(rev int64) (*Changeset, error) {
	c, err := scanChangeset(s.db.QueryRow("SELECT "+changesetCols+" FROM changesets WHERE rev = ?", rev))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NotFound("revision r%d does not exist", rev)
	}
	if err != nil {
		return nil, err
	}
	c.Changes, err = changes(s.db, rev)
	return c, err
}

// Log returns changesets touching prefix, newest first. Changes are filtered
// to the prefix. When prefix names a file that was renamed, the log follows
// it back through its earlier paths, as svn log does. A nil a follows every
// rename; otherwise only those from paths a can see.
func (s *Store) Log(prefix string, limit int, before int64, a *Access) ([]Changeset, error) {
	p, err := core.NormPath(prefix)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	if p != "" {
		h, _, err := head(s.db)
		if err != nil {
			return nil, err
		}
		// A file, also one since deleted, has a lineage; a directory has
		// none, unless it stands where a file once was.
		if dir, err := isDirAt(s.db, p, h); err != nil {
			return nil, err
		} else if !dir {
			vs, err := lineage(s.db, p, h, a)
			if err != nil {
				return nil, err
			}
			for _, v := range vs {
				if v.Path != p {
					return s.logOf(vs, limit, before)
				}
			}
		}
	}
	frag, args := underPrefix("f.path", p)
	q := `SELECT DISTINCT c.rev, c.id, c.parent_id, c.author, c.message, c.created_at, c.v FROM changesets c
		JOIN file_changes f ON f.rev = c.rev WHERE ` + frag
	if before > 0 {
		q += " AND c.rev < ?"
		args = append(args, before)
	}
	q += " ORDER BY c.rev DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	var out []Changeset
	for rows.Next() {
		c, err := scanChangeset(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, *c)
	}
	rows.Close()
	for i := range out {
		all, err := changes(s.db, out[i].Rev)
		if err != nil {
			return nil, err
		}
		for _, f := range all {
			if core.UnderPrefix(f.Path, p) {
				out[i].Changes = append(out[i].Changes, f)
			} else {
				out[i].others = append(out[i].others, f.Path)
			}
		}
	}
	return out, nil
}

// logOf turns a file's lineage into a log, newest first: each changeset
// keeps only the change to the file under the path it had then.
func (s *Store) logOf(vs []Version, limit int, before int64) ([]Changeset, error) {
	var out []Changeset
	for i := len(vs) - 1; i >= 0 && len(out) < limit; i-- {
		v := vs[i]
		if before > 0 && v.Rev >= before {
			continue
		}
		if len(out) > 0 && out[len(out)-1].Rev == v.Rev {
			continue
		}
		c, err := s.Changeset(v.Rev)
		if err != nil {
			return nil, err
		}
		all := c.Changes
		c.Changes = nil
		for _, f := range all {
			if f.Path == v.Path {
				c.Changes = append(c.Changes, f)
			} else {
				c.others = append(c.others, f.Path)
			}
		}
		out = append(out, *c)
	}
	return out, nil
}

// Version is one entry of a file's history.
type Version struct {
	FileChange
	Rev       int64  `json:"rev"`
	Author    string `json:"author"`
	Message   string `json:"message"`
	CreatedAt string `json:"created_at"`
}

// History returns every change to one path up to rev, oldest first, and,
// if the path was last created by a rename, the history of the path it was
// renamed from (see Log for a).
func (s *Store) History(path string, rev int64, a *Access) ([]Version, error) {
	p, err := core.MustFilePath(path)
	if err != nil {
		return nil, err
	}
	r, err := s.resolveRev(rev)
	if err != nil {
		return nil, err
	}
	return lineage(s.db, p, r, a)
}

func history(q querier, p string, r int64) ([]Version, error) {
	rows, err := q.Query(`SELECT `+fileChangeCols+`, c.rev, c.author, c.message, c.created_at
		FROM file_changes f JOIN changesets c ON c.rev = f.rev WHERE f.path = ? AND f.rev <= ? ORDER BY f.rev`, p, r)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Version
	for rows.Next() {
		var v Version
		if err := scanFileChange(rows, &v.FileChange, &v.Rev, &v.Author, &v.Message, &v.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// lifeStart returns the index of the first version since the path was last
// (re)created: the one after its last delete.
func lifeStart(hist []Version) int {
	start := 0
	for i, v := range hist {
		if v.Action == "D" {
			start = i + 1
		}
	}
	return start
}

// copiedFrom returns the version a path's current life was copied from, if
// it is one a may follow (a nil a follows every copy).
func copiedFrom(life []Version, a *Access) (string, int64, bool) {
	if len(life) == 0 || life[0].Action != "A" || life[0].From == "" || (a != nil && !a.Can(life[0].From)) {
		return "", 0, false
	}
	return life[0].From, life[0].FromRev, true
}

// lineage is a path's history up to r, oldest first. If the path was last
// created by a rename, it is the file's own history instead: its versions
// since then and, before them, those under the names it had (blameChain).
func lineage(q querier, p string, r int64, a *Access) ([]Version, error) {
	hist, err := history(q, p, r)
	if err != nil {
		return nil, err
	}
	// A deletion that ends the history ends the file's last life, and is
	// part of it: a deleted file is followed back as a living one is.
	alive := hist
	if n := len(hist); n > 0 && hist[n-1].Action == "D" {
		alive = hist[:n-1]
	}
	start := lifeStart(alive)
	from, fromRev, ok := copiedFrom(alive[start:], a)
	if !ok {
		return hist, nil
	}
	anc, err := blameChain(q, from, fromRev, a)
	if err != nil {
		return nil, err
	}
	return append(anc, hist[start:]...), nil
}

// blameChain is the sequence of versions whose content leads to p at r:
// those since p was last created and, through a rename, those of the file it
// was renamed from. Copies always point to an earlier revision, so the
// recursion ends.
func blameChain(q querier, p string, r int64, a *Access) ([]Version, error) {
	hist, err := history(q, p, r)
	if err != nil {
		return nil, err
	}
	life := hist[lifeStart(hist):]
	from, fromRev, ok := copiedFrom(life, a)
	if !ok {
		return life, nil
	}
	anc, err := blameChain(q, from, fromRev, a)
	if err != nil {
		return nil, err
	}
	return append(anc, life...), nil
}

// ---------------------------------------------------------------- commit

// ChangeRequest is one file of a commit request. BaseRev is the revision the
// client's copy of the file was based on; the change is rejected if the file
// changed on the server after it.
//
// Op states the client's intent explicitly ("add", "modify", "delete" or
// "move") and BaseBlob the content it expects to replace (empty for add), so
// the server never has to guess and a stale or sparse client can never
// overwrite content it has not seen. A move renames From to Path, keeping its
// history, as svn move does; BaseRev and BaseBlob then describe From, and
// Blob is the content under the new name (it may have been edited too).
type ChangeRequest struct {
	Path     string `json:"path"`
	Op       string `json:"op"`
	Blob     string `json:"blob,omitempty"`
	BaseRev  int64  `json:"base_rev"`
	BaseBlob string `json:"base_blob,omitempty"`
	// Exec sets the executable flag. Left out, a modify or move keeps the
	// file's flag and an add is not executable.
	Exec *bool  `json:"exec,omitempty"`
	From string `json:"from,omitempty"`
}

type CommitRequest struct {
	Message      string          `json:"message"`
	Changes      []ChangeRequest `json:"changes"`
	ReleaseLocks bool            `json:"release_locks"`
}

type CommitResult struct {
	Changeset   *Changeset `json:"changeset"`
	Invalidated []string   `json:"invalidated,omitempty"` // programs whose validation this commit revoked
}

// Attributes returns the repository's line-ending policy as of rev (0 =
// head): the AttributesFile at the root, or no rules if there is none.
func (s *Store) Attributes(rev int64) (*core.Attributes, error) {
	r, err := s.resolveRev(rev)
	if err != nil {
		return nil, err
	}
	return s.attributesAt(s.db, r)
}

func (s *Store) attributesAt(q querier, rev int64) (*core.Attributes, error) {
	e, err := fileAt(q, core.AttributesFile, rev)
	if err != nil || e == nil {
		return nil, err
	}
	data, err := s.Blobs.Get(e.Blob)
	if err != nil {
		return nil, err
	}
	return core.ParseAttributes(data)
}

// Commit creates a changeset on the server. See Documentation/technical/design.md, "Commits".
func (s *Store) Commit(u *User, req CommitRequest) (*CommitResult, error) {
	if err := requireWriter(u); err != nil {
		return nil, err
	}
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		return nil, core.BadRequest("a commit message (reason for change) is required")
	}
	if len(req.Changes) == 0 {
		return nil, core.BadRequest("nothing to commit")
	}
	var paths []string
	// leaving holds the paths this commit deletes or renames away, which a
	// new name may differ from only in letter case (a case-only rename).
	leaving := map[string]bool{}
	for _, ch := range req.Changes {
		p, err := core.MustFilePath(ch.Path)
		if err == nil {
			paths = append(paths, p)
		}
		if ch.Op == "move" {
			if p, err = core.MustFilePath(ch.From); err == nil {
				paths = append(paths, p)
			}
		}
		if err == nil && (ch.Op == "delete" || ch.Op == "move") {
			leaving[p] = true
		}
	}
	var res *CommitResult
	err := s.tx(func(t *sql.Tx) error {
		// Every file changed needs the contributor role where it is.
		if err := requireLevel(t, u, LevelContribute, paths...); err != nil {
			return err
		}
		headRev, headID, err := head(t)
		if err != nil {
			return err
		}
		// A policy that does not parse (it could only have been stored
		// before policies were checked) is not enforced, so it can be fixed.
		attrs, _ := s.attributesAt(t, headRev)
		seen := map[string]bool{}
		var fcs []FileChange
		names := &newNames{q: t, rev: headRev, leaving: leaving}
		var moved [][2]string
		for _, ch := range req.Changes {
			p, err := core.MustFilePath(ch.Path)
			if err != nil {
				return err
			}
			if seen[p] {
				return core.BadRequest("%s appears twice in the commit", p)
			}
			seen[p] = true
			cur, last, err := lastChange(t, p, headRev)
			if err != nil {
				return err
			}
			exists := last > 0 && cur.Action != "D"
			if ch.BaseRev < 0 || ch.BaseRev > headRev {
				return core.BadRequest("%s: base revision r%d does not exist (head is r%d)", p, ch.BaseRev, headRev)
			}
			if last > ch.BaseRev {
				return core.OutOfDate("%s changed in r%d after your base r%d; run 'wlw update' first", p, last, ch.BaseRev)
			}
			fc := FileChange{Path: p}
			sameContent := false // the blob is one the repository already holds at this path or its source
			switch ch.Op {
			case "add", "move":
				if exists {
					return core.OutOfDate("cannot add %s: it already exists on the server; run 'wlw update' first", p)
				}
				if err := names.add(p); err != nil {
					return err
				}
				fc.Action = "A"
				if ch.Op == "move" {
					from, err := core.MustFilePath(ch.From)
					if err != nil {
						return err
					}
					if from == p {
						return core.BadRequest("cannot move %s onto itself", p)
					}
					if seen[from] {
						return core.BadRequest("%s appears twice in the commit", from)
					}
					seen[from] = true
					src, srcLast, err := lastChange(t, from, headRev)
					if err != nil {
						return err
					}
					if srcLast == 0 || src.Action == "D" {
						return core.OutOfDate("cannot move %s: it does not exist on the server", from)
					}
					if srcLast > ch.BaseRev {
						return core.OutOfDate("%s changed in r%d after your base r%d; run 'wlw update' first", from, srcLast, ch.BaseRev)
					}
					if src.Blob != ch.BaseBlob {
						return core.OutOfDate("%s on the server is not the version you renamed; run 'wlw update' first", from)
					}
					if err := checkCommitLock(t, u, from, "D"); err != nil {
						return err
					}
					fcs = append(fcs, FileChange{Path: from, Action: "D"})
					fc.From, fc.FromRev, fc.Exec = from, srcLast, src.Exec
					sameContent = ch.Blob == src.Blob
					moved = append(moved, [2]string{from, p})
				}
			case "modify", "delete":
				if !exists {
					return core.OutOfDate("cannot %s %s: it does not exist on the server", ch.Op, p)
				}
				if cur.Blob != ch.BaseBlob {
					return core.OutOfDate("%s on the server is not the version you edited; run 'wlw update' first", p)
				}
				fc.Action = "M"
				if ch.Op == "delete" {
					fc.Action = "D"
				}
				fc.Exec = cur.Exec
				sameContent = ch.Blob == cur.Blob
			default:
				return core.BadRequest("%s: op must be add, modify, delete or move", p)
			}
			if fc.Action != "D" {
				if ch.Exec != nil {
					fc.Exec = *ch.Exec
				}
				if !core.IsHash(ch.Blob) {
					return core.BadRequest("invalid content id for %s", p)
				}
				size, ok := blobSize(t, ch.Blob)
				if !ok || !s.Blobs.Has(ch.Blob) || !s.canAttach(t, u, ch.Blob) {
					return core.BadRequest("content for %s has not been uploaded", p)
				}
				if fc.Action == "M" && sameContent && cur.Exec == fc.Exec {
					continue // unchanged
				}
				// Content new to this path is checked against the policy. A
				// rename brings old content to a new path: that is checked
				// too if the old path was not stored normalised, and always
				// if it becomes the policy file.
				if (attrs != nil || p == core.AttributesFile) && (!sameContent || ch.Op == "move") {
					data, err := s.Blobs.Get(ch.Blob)
					if err != nil {
						return err
					}
					if !sameContent || !attrs.Normalised(fc.From, data) {
						if err := attrs.CheckStored(p, data); err != nil {
							return err
						}
					}
					if p == core.AttributesFile {
						if _, err := core.ParseAttributes(data); err != nil {
							return err
						}
					}
				}
				fc.Blob, fc.Size = ch.Blob, size
			}
			if err := checkCommitLock(t, u, p, fc.Action); err != nil {
				return err
			}
			fcs = append(fcs, fc)
		}
		if len(fcs) == 0 {
			return core.BadRequest("nothing to commit: all files are unchanged")
		}
		sort.Slice(fcs, func(i, j int) bool { return fcs[i].Path < fcs[j].Path })
		cs := &Changeset{Rev: headRev + 1, ParentID: headID, Author: u.Username, Message: msg, CreatedAt: core.Now(), Changes: fcs, Version: changesetHashVersion}
		cs.ID = changesetID(cs)
		if _, err := t.Exec(`INSERT INTO changesets(rev, id, parent_id, author_id, author, message, created_at, v) VALUES (?,?,?,?,?,?,?,?)`,
			cs.Rev, cs.ID, cs.ParentID, u.ID, cs.Author, cs.Message, cs.CreatedAt, cs.Version); err != nil {
			return err
		}
		for _, fc := range fcs {
			if _, err := t.Exec(`INSERT INTO file_changes(rev, path, action, blob, size, exec, from_path, from_rev, fold) VALUES (?,?,?,?,?,?,?,?,?)`,
				cs.Rev, fc.Path, fc.Action, fc.Blob, fc.Size, fc.Exec, fc.From, fc.FromRev, pathFold(fc.Path)); err != nil {
				return err
			}
		}
		invalidated, err := lifecycleOnCommit(t, u, cs)
		if err != nil {
			return err
		}
		if req.ReleaseLocks {
			for _, fc := range fcs {
				if _, err := t.Exec("DELETE FROM locks WHERE path = ? AND user_id = ?", fc.Path, u.ID); err != nil {
					return err
				}
			}
		} else {
			// Your lock moves with the file you renamed, so you can carry on
			// editing it. Its comment stays behind: it was written for
			// readers of the old path, who may not be those of the new one.
			for _, m := range moved {
				if _, err := t.Exec("DELETE FROM locks WHERE path = ? AND user_id = ?", m[1], u.ID); err != nil {
					return err
				}
				if _, err := t.Exec("UPDATE locks SET path = ?, comment = '' WHERE path = ? AND user_id = ?", m[1], m[0], u.ID); err != nil {
					return err
				}
			}
		}
		paths := make([]string, len(fcs))
		for i, fc := range fcs {
			paths[i] = fc.Action + " " + fc.Path
			if fc.From != "" {
				paths[i] += fmt.Sprintf(" (from %s@r%d)", fc.From, fc.FromRev)
			}
		}
		if err := appendAudit(t, u, "commit", fmt.Sprintf("r%d", cs.Rev), map[string]any{
			"id": cs.ID, "message": cs.Message, "changes": paths, "released_locks": req.ReleaseLocks,
		}); err != nil {
			return err
		}
		res = &CommitResult{Changeset: cs, Invalidated: invalidated}
		return nil
	})
	return res, err
}

// ---------------------------------------------------------------- diff & blame

// FileDiff is the diff of one file within a changeset or between revisions.
type FileDiff struct {
	Path    string      `json:"path"`
	Action  string      `json:"action"`
	OldRev  int64       `json:"old_rev"`
	NewRev  int64       `json:"new_rev"`
	Binary  bool        `json:"binary"`
	Hunks   []diff.Hunk `json:"hunks"`
	Unified string      `json:"unified"`
	Notes   []string    `json:"notes,omitempty"` // line ending, end-of-file and executable flag changes
	Added   int         `json:"added"`
	Removed int         `json:"removed"`
	// From is the path an added file was renamed from; the diff is then
	// against that file's last version.
	From string `json:"from,omitempty"`
}

func (s *Store) blobText(h string) ([]byte, error) {
	if h == "" {
		return nil, nil
	}
	return s.Blobs.Get(h)
}

// fileDiff diffs oldPath's oldBlob (oldPath is path, unless the file was
// renamed) against path's newBlob.
func (s *Store) fileDiff(oldPath, path, action string, oldRev, newRev int64, oldBlob, newBlob string) (*FileDiff, error) {
	a, err := s.blobText(oldBlob)
	if err != nil {
		return nil, err
	}
	b, err := s.blobText(newBlob)
	if err != nil {
		return nil, err
	}
	fd := &FileDiff{Path: path, Action: action, OldRev: oldRev, NewRev: newRev, Notes: diff.Notes(a, b)}
	if oldBlob == newBlob {
		return fd, nil // identical content: no change, binary or not
	}
	if diff.IsBinary(a) || diff.IsBinary(b) {
		fd.Binary = true
		return fd, nil
	}
	fd.Hunks = diff.Hunks(diff.SplitLines(string(a)), diff.SplitLines(string(b)), 3)
	for _, h := range fd.Hunks {
		for _, l := range h.Lines {
			switch l.Kind {
			case diff.Insert:
				fd.Added++
			case diff.Delete:
				fd.Removed++
			}
		}
	}
	oldName, newName := fmt.Sprintf("%s@r%d", oldPath, oldRev), fmt.Sprintf("%s@r%d", path, newRev)
	fd.Unified = diff.Unified(oldName, newName, a, b)
	return fd, nil
}

// execNotes describes a change of the executable flag.
func execNotes(was, is bool) []string {
	switch {
	case is && !was:
		return []string{"the file is now executable"}
	case was && !is:
		return []string{"the file is no longer executable"}
	}
	return nil
}

// ChangesetDiff returns the diffs of every file a revision changed. A
// renamed file is diffed against the file it was renamed from, and the
// delete of that file is left out, unless a (nil: anyone) cannot see both
// paths: then the two halves stay separate, an added file to a reader of the
// new path and a deleted one to a reader of the old.
func (s *Store) ChangesetDiff(rev int64, a *Access) ([]FileDiff, error) {
	c, err := s.Changeset(rev)
	if err != nil {
		return nil, err
	}
	renamed := map[string]bool{}
	for _, fc := range c.Changes {
		if fc.From != "" && (a == nil || (a.Can(fc.From) && a.Can(fc.Path))) {
			renamed[fc.From] = true
		}
	}
	var out []FileDiff
	for _, fc := range c.Changes {
		if fc.Action == "D" && renamed[fc.Path] {
			continue
		}
		var prev *Entry
		if fc.From != "" && renamed[fc.From] {
			prev, err = fileAt(s.db, fc.From, fc.FromRev)
		} else {
			prev, err = fileAt(s.db, fc.Path, rev-1)
		}
		if err != nil {
			return nil, err
		}
		var oldBlob string
		var oldRev int64
		var oldExec bool
		oldPath := fc.Path
		if prev != nil {
			oldPath, oldBlob, oldRev, oldExec = prev.Path, prev.Blob, prev.Rev, prev.Exec
		}
		fd, err := s.fileDiff(oldPath, fc.Path, fc.Action, oldRev, rev, oldBlob, fc.Blob)
		if err != nil {
			return nil, err
		}
		if fc.Action != "D" {
			fd.Notes = append(fd.Notes, execNotes(oldExec, fc.Exec)...)
		}
		if prev != nil && fc.From != "" {
			fd.From = fc.From
		}
		out = append(out, *fd)
	}
	return out, nil
}

// DiffRevs diffs one file between two revisions (either may be 0 = absent/head
// as documented by the caller; from 0 means "empty").
func (s *Store) DiffRevs(path string, from, to int64) (*FileDiff, error) {
	p, err := core.MustFilePath(path)
	if err != nil {
		return nil, err
	}
	to, err = s.resolveRev(to)
	if err != nil {
		return nil, err
	}
	var oldBlob, newBlob string
	var oldRev, newRev int64
	var oldExec, newExec bool
	if from > 0 {
		if e, err := fileAt(s.db, p, from); err != nil {
			return nil, err
		} else if e != nil {
			oldBlob, oldRev, oldExec = e.Blob, e.Rev, e.Exec
		}
	}
	if e, err := fileAt(s.db, p, to); err != nil {
		return nil, err
	} else if e != nil {
		newBlob, newRev, newExec = e.Blob, e.Rev, e.Exec
	}
	action := "M"
	switch {
	case oldBlob == "" && newBlob == "":
		return nil, core.NotFound("%s does not exist at either revision", p)
	case oldBlob == "":
		action = "A"
	case newBlob == "":
		action = "D"
	}
	fd, err := s.fileDiff(p, p, action, oldRev, newRev, oldBlob, newBlob)
	if err == nil && action == "M" {
		fd.Notes = append(fd.Notes, execNotes(oldExec, newExec)...)
	}
	return fd, err
}

// BlameLine attributes one line of a file to the revision that last changed it.
type BlameLine struct {
	Line      int    `json:"line"`
	Rev       int64  `json:"rev"`
	Author    string `json:"author"`
	CreatedAt string `json:"created_at"`
	Text      string `json:"text"`
}

// Blame attributes every line of path at rev, following renames (see Log
// for a). It is derived data: each version's attribution is computed from
// its parent version's attribution and cached, so repeated blames only do
// work for new revisions.
func (s *Store) Blame(path string, rev int64, a *Access) ([]BlameLine, error) {
	p, err := core.MustFilePath(path)
	if err != nil {
		return nil, err
	}
	r, err := s.resolveRev(rev)
	if err != nil {
		return nil, err
	}
	hist, err := blameChain(s.db, p, r, a)
	if err != nil {
		return nil, err
	}
	if len(hist) == 0 {
		return nil, core.NotFound("%s does not exist at r%d", p, r)
	}
	// An attribution depends on every version before it, so the cache key
	// names where the chain starts: a reader who cannot follow a rename gets
	// a different (shorter) chain, and never another reader's attribution.
	key := func(v Version) string {
		return blameKey(v.Path, v.Rev) + "<" + blameKey(hist[0].Path, hist[0].Rev)
	}
	// Walk back to the newest cached attribution.
	var tags []int64
	from := 0
	for i := len(hist) - 1; i >= 0; i-- {
		if t, ok := s.derivedGet("blame", key(hist[i])); ok && json.Unmarshal(t, &tags) == nil {
			from = i + 1
			break
		}
		tags = nil
	}
	var prevLines []string
	if from > 0 {
		b, err := s.Blobs.Get(hist[from-1].Blob)
		if err != nil {
			return nil, err
		}
		if diff.IsBinary(b) {
			return nil, core.BadRequest("%s is a binary file", p)
		}
		prevLines = diff.SplitLines(string(b))
	}
	for i := from; i < len(hist); i++ {
		b, err := s.Blobs.Get(hist[i].Blob)
		if err != nil {
			return nil, err
		}
		if diff.IsBinary(b) {
			if i == len(hist)-1 {
				return nil, core.BadRequest("%s is a binary file", p)
			}
			// The file was binary here and is text now: no line is older
			// than the first text version after this one.
			prevLines, tags = nil, nil
			continue
		}
		lines := diff.SplitLines(string(b))
		tags = diff.Attribute(prevLines, tags, lines, hist[i].Rev)
		s.derivedPut("blame", key(hist[i]), core.Canonical(tags))
		prevLines = lines
	}
	meta := map[int64]Version{}
	for _, v := range hist {
		meta[v.Rev] = v
	}
	// Lines attributed to revisions from before a delete cannot occur, but
	// cached tags can reference any revision of this path, so fill lazily.
	out := make([]BlameLine, len(prevLines))
	for i, l := range prevLines {
		v, ok := meta[tags[i]]
		if !ok {
			if c, err := s.Changeset(tags[i]); err == nil {
				v = Version{Rev: c.Rev, Author: c.Author, CreatedAt: c.CreatedAt}
				meta[c.Rev] = v
			}
		}
		out[i] = BlameLine{Line: i + 1, Rev: tags[i], Author: v.Author, CreatedAt: v.CreatedAt, Text: l}
	}
	return out, nil
}

func blameKey(p string, rev int64) string { return fmt.Sprintf("%s@%d", p, rev) }

func (s *Store) derivedGet(kind, key string) ([]byte, bool) {
	var v []byte
	if err := s.db.QueryRow("SELECT value FROM derived WHERE kind = ? AND key = ?", kind, key).Scan(&v); err != nil {
		return nil, false
	}
	return v, true
}

func (s *Store) derivedPut(kind, key string, v []byte) {
	// Derived data is a cache; failures to store it are not errors.
	s.tx(func(t *sql.Tx) error {
		_, err := t.Exec("INSERT OR REPLACE INTO derived(kind, key, value) VALUES (?,?,?)", kind, key, v)
		return err
	})
}

// newNames keeps the repository namespace portable. A new file may not
// collide, ignoring letter case and Unicode normalisation, with an existing
// file or directory (Windows and macOS file systems would map both to one
// file) or with another file of the same commit, may not sit below a file,
// and may not replace a directory. Paths in leaving are being deleted or
// renamed by the same commit, so they are no obstacle.
//
// One value checks all the names of a commit, in the order they are added,
// and remembers what it learnt of each directory: a commit that adds a
// thousand files to a directory looks at that directory once.
type newNames struct {
	q       querier
	rev     int64
	leaving map[string]bool
	clash   map[string]string // a name or directory of a new path -> the existing name it collides with, "" for none
	added   map[string]string // the folded form of every added path and of each directory above it -> the first path added there
	files   map[string]bool   // the folded forms that are added paths themselves
}

func checkNewPath(q querier, p string, rev int64, leaving map[string]bool) error {
	return (&newNames{q: q, rev: rev, leaving: leaving}).add(p)
}

// add checks p against the repository and against the paths added before it.
func (n *newNames) add(p string) error {
	if !core.IsNFC(p) {
		return core.BadRequest("cannot add %s: new names must be in Unicode normalisation form C (wlw add converts them)", p)
	}
	if dir, err := isDirAt(n.q, p, n.rev); err != nil {
		return err
	} else if dir {
		return core.BadRequest("%s is a directory", p)
	}
	if n.clash == nil {
		n.clash, n.added, n.files = map[string]string{}, map[string]string{}, map[string]bool{}
	}
	segs := strings.Split(p, "/")
	folds := make([]string, len(segs))
	for i := 1; i <= len(segs); i++ {
		prefix := strings.Join(segs[:i], "/")
		last := i == len(segs)
		if !last && !n.leaving[prefix] {
			if e, err := fileAt(n.q, prefix, n.rev); err != nil {
				return err
			} else if e != nil {
				return core.BadRequest("cannot add %s: %s is a file", p, prefix)
			}
		}
		other, known := n.clash[prefix]
		if !known {
			var err error
			if other, err = n.existing(prefix, i, !last); err != nil {
				return err
			}
			n.clash[prefix] = other
		}
		if other != "" {
			return core.BadRequest("cannot add %s: it differs only in letter case or Unicode normalisation from existing %s", p, other)
		}
		// against the paths this commit has added so far
		f := pathFold(prefix)
		folds[i-1] = f
		first, taken := n.added[f]
		switch {
		case !taken:
		case n.files[f] || last:
			return core.BadRequest("cannot add both %s and %s: one would be inside the other or they differ only in letter case or Unicode normalisation", p, first)
		default:
			if theirs := strings.Split(first, "/")[i-1]; theirs != segs[i-1] {
				return core.BadRequest("cannot add both %s and %s: %s and %s differ only in letter case or Unicode normalisation", p, first, segs[i-1], theirs)
			}
		}
	}
	for _, f := range folds {
		if _, taken := n.added[f]; !taken {
			n.added[f] = p
		}
	}
	n.files[folds[len(folds)-1]] = true
	return nil
}

// existing returns a name in the repository that the first depth segments
// of a new path, prefix, collide with: one equal to prefix ignoring letter
// case and normalisation but spelled differently. It returns "" if there is
// none.
func (n *newNames) existing(prefix string, depth int, isDir bool) (string, error) {
	if isDir {
		// A directory that holds a file under this very spelling has no
		// other: every name in it passed this check when it was added.
		// This is the common case, and it spares reading what a large
		// directory holds.
		live, err := n.holdsFile(prefix)
		if err != nil || live {
			return "", err
		}
	}
	f := pathFold(prefix)
	rows, err := n.q.Query(`SELECT DISTINCT path FROM file_changes WHERE rev <= ? AND fold = ?
		UNION SELECT DISTINCT path FROM file_changes WHERE rev <= ? AND fold >= ? AND fold < ?`,
		n.rev, f, n.rev, f+"/", f+"0")
	if err != nil {
		return "", err
	}
	var cands []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			rows.Close()
			return "", err
		}
		cands = append(cands, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", err
	}
	for _, c := range cands {
		cs := strings.Split(c, "/")
		if len(cs) < depth || n.leaving[c] {
			continue
		}
		spelled := strings.Join(cs[:depth], "/")
		if spelled == prefix {
			continue
		}
		if e, err := fileAt(n.q, c, n.rev); err != nil {
			return "", err
		} else if e != nil {
			return spelled, nil
		}
	}
	return "", nil
}

// holdsFile reports whether a file that is not leaving exists below dir.
func (n *newNames) holdsFile(dir string) (bool, error) {
	rows, err := n.q.Query(`SELECT path, action, MAX(rev) FROM file_changes WHERE rev <= ? AND path >= ? AND path < ? GROUP BY path ORDER BY path`,
		n.rev, dir+"/", dir+"0")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var p, action string
		var rev int64
		if err := rows.Scan(&p, &action, &rev); err != nil {
			return false, err
		}
		if action != "D" && !n.leaving[p] {
			return true, nil
		}
	}
	return false, rows.Err()
}
