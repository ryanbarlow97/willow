// Package store is the authoritative Willow repository engine. It owns the
// SQLite metadata database and the blob store, and implements every operation
// the server exposes: commits, trees, history, blame, locks, the program QC
// lifecycle, electronic signatures, output provenance and the audit trail.
package store

import (
	"container/list"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/scrypt"
	"modernc.org/sqlite"

	"github.com/ryanbarlow97/willow/blob"
	"github.com/ryanbarlow97/willow/core"
)

const schema = `
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS users (
	id INTEGER PRIMARY KEY,
	username TEXT NOT NULL UNIQUE,
	full_name TEXT NOT NULL,
	email TEXT NOT NULL DEFAULT '',
	email_key TEXT NOT NULL DEFAULT '',
	password_hash TEXT NOT NULL,
	role TEXT NOT NULL DEFAULT 'programmer' CHECK (role IN ('admin','programmer','viewer')),
	active INTEGER NOT NULL DEFAULT 1,
	created_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS users_email_key ON users(email_key) WHERE email_key != '';
CREATE TABLE IF NOT EXISTS tokens (
	token_hash TEXT PRIMARY KEY,
	user_id INTEGER NOT NULL REFERENCES users(id),
	label TEXT NOT NULL,
	created_at TEXT NOT NULL,
	expires_at TEXT NOT NULL,
	key_id INTEGER NOT NULL DEFAULT 0,
	external_id INTEGER NOT NULL DEFAULT 0 -- the origin Tx.IssueToken was given
);
CREATE TABLE IF NOT EXISTS ssh_keys (
	id INTEGER PRIMARY KEY,
	user_id INTEGER NOT NULL REFERENCES users(id),
	title TEXT NOT NULL,
	key_type TEXT NOT NULL,
	public_key TEXT NOT NULL,
	fingerprint TEXT NOT NULL UNIQUE,
	created_at TEXT NOT NULL,
	last_used_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS ssh_keys_user ON ssh_keys(user_id);
CREATE TABLE IF NOT EXISTS auth_failures (
	user_id INTEGER NOT NULL REFERENCES users(id),
	scope TEXT NOT NULL,
	at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS auth_failures_user ON auth_failures(user_id, scope, at);
CREATE TABLE IF NOT EXISTS name_failures (
	name TEXT NOT NULL,
	at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS name_failures_name ON name_failures(name, at);
CREATE INDEX IF NOT EXISTS name_failures_at ON name_failures(at);
CREATE TABLE IF NOT EXISTS blobs (hash TEXT PRIMARY KEY, size INTEGER NOT NULL, created_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS blob_uploads (
	hash TEXT NOT NULL,
	user_id INTEGER NOT NULL,
	PRIMARY KEY (hash, user_id)
);
CREATE TABLE IF NOT EXISTS changesets (
	rev INTEGER PRIMARY KEY,
	id TEXT NOT NULL UNIQUE,
	parent_id TEXT NOT NULL,
	author_id INTEGER NOT NULL REFERENCES users(id),
	author TEXT NOT NULL,
	message TEXT NOT NULL,
	created_at TEXT NOT NULL,
	v INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE IF NOT EXISTS file_changes (
	rev INTEGER NOT NULL REFERENCES changesets(rev),
	path TEXT NOT NULL,
	action TEXT NOT NULL CHECK (action IN ('A','M','D')),
	blob TEXT NOT NULL DEFAULT '',
	size INTEGER NOT NULL DEFAULT 0,
	exec INTEGER NOT NULL DEFAULT 0,
	from_path TEXT NOT NULL DEFAULT '',
	from_rev INTEGER NOT NULL DEFAULT 0,
	fold TEXT NOT NULL DEFAULT '', -- pathFold(path), kept to be indexed
	PRIMARY KEY (rev, path)
);
CREATE INDEX IF NOT EXISTS file_changes_path ON file_changes(path, rev);
CREATE INDEX IF NOT EXISTS file_changes_fold ON file_changes(fold, path);
CREATE TABLE IF NOT EXISTS locks (
	path TEXT PRIMARY KEY,
	user_id INTEGER NOT NULL REFERENCES users(id),
	comment TEXT NOT NULL DEFAULT '',
	acquired_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS areas (
	path TEXT PRIMARY KEY,
	kind TEXT NOT NULL,
	title TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	restricted INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	everyone TEXT NOT NULL DEFAULT 'contributor' CHECK (everyone IN ('contributor','reader'))
);
CREATE TABLE IF NOT EXISTS area_members (
	path TEXT NOT NULL REFERENCES areas(path),
	user_id INTEGER NOT NULL REFERENCES users(id),
	role TEXT NOT NULL DEFAULT 'contributor' CHECK (role IN ('admin','contributor','reader')),
	PRIMARY KEY (path, user_id)
);
CREATE TABLE IF NOT EXISTS programs (
	path TEXT PRIMARY KEY,
	state TEXT NOT NULL,
	state_rev INTEGER NOT NULL DEFAULT 0,
	validated_rev INTEGER NOT NULL DEFAULT 0,
	qc_path TEXT NOT NULL DEFAULT '',
	role TEXT NOT NULL DEFAULT 'production' CHECK (role IN ('production','qc')),
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS programs_qc ON programs(qc_path);
CREATE TABLE IF NOT EXISTS program_deps (
	path TEXT NOT NULL,
	dep_path TEXT NOT NULL,
	PRIMARY KEY (path, dep_path)
);
CREATE INDEX IF NOT EXISTS program_deps_dep ON program_deps(dep_path);
CREATE TABLE IF NOT EXISTS reviews (
	id INTEGER PRIMARY KEY,
	path TEXT NOT NULL,
	rev INTEGER NOT NULL,
	blob TEXT NOT NULL,
	since_rev INTEGER NOT NULL DEFAULT 0,
	scope TEXT NOT NULL,
	scope_hash TEXT NOT NULL,
	title TEXT NOT NULL,
	requester_id INTEGER NOT NULL REFERENCES users(id),
	reviewer_id INTEGER NOT NULL REFERENCES users(id),
	state TEXT NOT NULL,
	created_at TEXT NOT NULL,
	closed_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS reviews_path ON reviews(path);
CREATE TABLE IF NOT EXISTS review_comments (
	id INTEGER PRIMARY KEY,
	review_id INTEGER NOT NULL REFERENCES reviews(id),
	user_id INTEGER NOT NULL REFERENCES users(id),
	line INTEGER NOT NULL DEFAULT 0,
	body TEXT NOT NULL,
	created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS signatures (
	id INTEGER PRIMARY KEY,
	user_id INTEGER NOT NULL REFERENCES users(id),
	signer TEXT NOT NULL,
	signer_name TEXT NOT NULL,
	meaning TEXT NOT NULL,
	path TEXT NOT NULL,
	rev INTEGER NOT NULL,
	blob TEXT NOT NULL,
	review_id INTEGER NOT NULL DEFAULT 0,
	scope TEXT NOT NULL,
	scope_hash TEXT NOT NULL,
	comment TEXT NOT NULL DEFAULT '',
	signed_at TEXT NOT NULL,
	hash TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS outputs (
	id INTEGER PRIMARY KEY,
	path TEXT NOT NULL,
	hash TEXT NOT NULL,
	program_path TEXT NOT NULL,
	program_rev INTEGER NOT NULL,
	program_blob TEXT NOT NULL,
	deps TEXT NOT NULL DEFAULT '[]',
	log_blob TEXT NOT NULL DEFAULT '',
	inputs TEXT NOT NULL DEFAULT '{}',
	environment TEXT NOT NULL DEFAULT '{}',
	user_id INTEGER NOT NULL REFERENCES users(id),
	recorded_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS outputs_path ON outputs(path, id);
CREATE INDEX IF NOT EXISTS outputs_program ON outputs(program_path);
CREATE TABLE IF NOT EXISTS audit (
	seq INTEGER PRIMARY KEY,
	at TEXT NOT NULL,
	user_id INTEGER NOT NULL,
	username TEXT NOT NULL,
	action TEXT NOT NULL,
	target TEXT NOT NULL,
	detail TEXT NOT NULL,
	prev_hash TEXT NOT NULL,
	hash TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS derived (
	kind TEXT NOT NULL,
	key TEXT NOT NULL,
	value BLOB NOT NULL,
	PRIMARY KEY (kind, key)
);
`

// Store is a Willow repository: metadata in SQLite, contents in a blob store.
type Store struct {
	db       *sql.DB
	Blobs    *blob.Store
	writeMu  sync.Mutex // serialises write transactions within this process
	dir      string
	ro       *sql.DB    // a read-only connection pool (Reader)
	ext      *Extension // what the server built on Willow adds (extension.go), or nil
	program  string     // the server command named in messages to administrators (CommandName)
	readOnly bool       // opened only to be read (OpenToVerify): nothing is written

	clients  *window              // recent failed sign-ins per client address (throttle.go)
	nets     *window              // recent failed sign-ins per IPv6 /48 network
	names    *window              // recent failed sign-ins per unknown user name (stored in name_failures)
	acctMu   sync.Mutex           // guards checking
	checking map[accountScope]int // account password checks in progress
	now      func() time.Time     // the clock for account lockouts (tests move it)
	dummy    string               // password hash compared for unknown users (constant timing)

	chMu       sync.Mutex
	challenges map[string]*challenge // outstanding SSH sign-in challenges
	chPerNet   map[string]int        // outstanding challenges per client network (challengeLimits)
	chOrder    *list.List            // keys of s.challenges in the order issued, so of expiry

	passwordChecked func() // tests: runs after a password check succeeds, before its result is used (written)
}

// Password attempt limits (Part 11 §11.300(d)): after MaxFailures failed
// sign-ins, or MaxFailures failed signatures and other in-session password
// checks, within FailureWindow, the account is refused for the rest of the
// window and the lockout is audited. throttle.go has the details.
const (
	MaxFailures   = 5
	FailureWindow = 15 * time.Minute
	maxLoginLen   = 254 // the longest email address
)

// Open opens (creating if needed) the repository rooted at dir.
func Open(dir string, opts ...Option) (*Store, error) {
	var o openOptions
	for _, f := range opts {
		f(&o)
	}
	if err := o.ext.check(); err != nil {
		return nil, err
	}
	if o.program == "" {
		o.program = "willow"
		if o.ext != nil {
			o.program = o.ext.Name
		}
	}
	if o.readOnly && o.ext != nil {
		return nil, errors.New("store: a repository is opened to verify without an extension")
	}
	pragmas := "?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(10000)&_pragma=synchronous(FULL)&_txlock=immediate"
	if o.readOnly {
		pragmas = "?mode=ro&_pragma=busy_timeout(10000)"
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		// A new repository's directory is its owner's alone, like what goes in it.
		return nil, err
	}
	if !o.readOnly {
		// A repository this store may not use is refused before the
		// connection that writes is opened: that connection alone changes a
		// database file that is not yet in WAL mode, as a backup is not.
		// The transaction below asks again, and decides.
		if err := (&Store{ext: o.ext, program: o.program}).admitFile(filepath.Join(dir, "willow.db")); errors.Is(err, ErrOtherServer) {
			return nil, fmt.Errorf("open the repository: %w", err)
		}
	}
	db, err := sql.Open("sqlite", "file:"+dsnPath(filepath.Join(dir, "willow.db"))+pragmas)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(8)
	dummy, err := hashPassword("willow-timing-equaliser")
	if err != nil {
		db.Close()
		return nil, err
	}
	// Reads for a caller's own tables (Reader) connect apart from the pool,
	// read-only.
	ro, err := sql.Open("sqlite", "file:"+dsnPath(filepath.Join(dir, "willow.db"))+"?mode=ro&_pragma=busy_timeout(10000)")
	if err != nil {
		db.Close()
		return nil, err
	}
	ro.SetMaxOpenConns(4)
	s := &Store{db: db, ro: ro, dir: dir, ext: o.ext, program: o.program, readOnly: o.readOnly, dummy: dummy, now: time.Now,
		clients: newWindow(MaxClientFailures), nets: newWindow(MaxNetworkFailures), names: newWindow(MaxFailures), checking: map[accountScope]int{},
		challenges: map[string]*challenge{}, chPerNet: map[string]int{}, chOrder: list.New()}
	s.names.persist = true
	if s.readOnly {
		// As it is: no upgrade, no mark, and whoever runs it.
		if s.Blobs, err = blob.OpenReadOnly(filepath.Join(dir, "objects")); err != nil {
			s.Close()
			return nil, fmt.Errorf("%s is an incomplete Willow repository (no objects directory); restore it completely", dir)
		}
		return s, nil
	}
	// One transaction, so an upgrade interrupted part way leaves the
	// repository as it was and can simply be run again, and so nothing is
	// written to a repository this store may not use.
	var dropped []string
	err = s.tx(func(t *sql.Tx) (err error) {
		dropped, err = s.initSchema(t)
		return err
	})
	if err != nil {
		s.Close()
		return nil, fmt.Errorf("open the repository: %w", err)
	}
	for _, d := range dropped {
		log.Printf("upgrade: %s", d)
	}
	// Only now, in a repository that is this store's to use.
	if s.Blobs, err = blob.Open(filepath.Join(dir, "objects")); err != nil {
		s.Close()
		return nil, err
	}
	if err := s.loadNames(); err != nil {
		s.Close()
		return nil, err
	}
	if s.ext == nil {
		return s, nil
	}
	if s.ext.Open != nil {
		if err := s.ext.Open(s); err != nil {
			s.Close()
			return nil, err
		}
	}
	// The repository is the extension's from here: only once all of it
	// could be opened, so that a server that could not start on a
	// repository leaves it to the one that could.
	if err := s.tx(s.mark); err != nil {
		s.Close()
		return nil, fmt.Errorf("open the repository: %w", err)
	}
	return s, nil
}

// initSchema brings the repository up to the current schema within t, for
// the store this process may use it as (admit): Willow's tables, and those
// of its extension. It returns what migrate reports.
func (s *Store) initSchema(t *sql.Tx) ([]string, error) {
	// First, before anything is written.
	if err := s.admit(t); err != nil {
		return nil, err
	}
	if err := s.complete(t); err != nil {
		return nil, err
	}
	dropped, err := migrate(t, s.program)
	if err != nil {
		return nil, err
	}
	if _, err := t.Exec(schema); err != nil {
		return nil, err
	}
	// Revisions made before the folded name was kept, or by an earlier
	// Willow run on this repository since, have none yet.
	if _, err := t.Exec("UPDATE file_changes SET fold = willow_fold(path) WHERE fold = ''"); err != nil {
		return nil, err
	}
	if s.ext != nil && s.ext.Init != nil {
		if err := s.ext.Init(&Tx{t: t, s: s}); err != nil {
			return nil, err
		}
	}
	return dropped, nil
}

// migrate brings a repository made by an earlier Willow up to the current
// schema before the schema itself is applied. Tables that are only added are
// created by the schema (and listed in addedTables); columns added to
// existing tables are added here. It returns one line for each thing an
// administrator should be told.
func migrate(t *sql.Tx, program string) ([]string, error) {
	// Columns added since the first release, with the definition that adds
	// them. Existing rows get the default, which keeps what they meant:
	// areas let every programmer contribute and members of restricted areas
	// were contributors.
	for _, c := range []struct{ table, column, def string }{
		{"tokens", "key_id", "INTEGER NOT NULL DEFAULT 0"},
		{"tokens", "external_id", "INTEGER NOT NULL DEFAULT 0"},
		{"areas", "everyone", "TEXT NOT NULL DEFAULT 'contributor' CHECK (everyone IN ('contributor','reader'))"},
		{"area_members", "role", "TEXT NOT NULL DEFAULT 'contributor' CHECK (role IN ('admin','contributor','reader'))"},
		// Changesets before these columns are version 1 (see changesetID):
		// no executable flags and no renames.
		{"changesets", "v", "INTEGER NOT NULL DEFAULT 1"},
		{"file_changes", "exec", "INTEGER NOT NULL DEFAULT 0"},
		{"file_changes", "from_path", "TEXT NOT NULL DEFAULT ''"},
		{"file_changes", "from_rev", "INTEGER NOT NULL DEFAULT 0"},
		{"file_changes", "fold", "TEXT NOT NULL DEFAULT ''"},
	} {
		cols := map[string]bool{}
		rows, err := t.Query("SELECT name FROM pragma_table_info(?)", c.table)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var n string
			rows.Scan(&n)
			cols[n] = true
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		if len(cols) > 0 && !cols[c.column] {
			if _, err := t.Exec("ALTER TABLE " + c.table + " ADD COLUMN " + c.column + " " + c.def); err != nil {
				return nil, fmt.Errorf("upgrade %s table: %w", c.table, err)
			}
		}
	}
	// Before the schema, which indexes users.email_key.
	return reconcileEmailKeys(t, program)
}

// addedTables are tables newer than the first schema. A repository from
// before them is complete without them; Open creates them. A table with a
// meta key is required once the repository has that key, so a restore
// missing two-factor tables (or the security keys) cannot silently turn
// two-factor off.
var addedTables = map[string]string{"ssh_keys": "", "auth_failures": "", "name_failures": "",
	"two_factor": "two_factor", "recovery_codes": "two_factor", "security_keys": "security_keys",
	"external_accounts": "external_accounts"}

// legacyTables are the tables with a meta key. The first release made them,
// and set their keys, in every repository, for the web sign-in that a server
// built on Willow now keeps as its Extension. Willow no longer makes or
// reads them; it still refuses a repository that has lost one.
var legacyTables = []string{"two_factor", "recovery_codes", "security_keys", "external_accounts"}

// willowTables are the tables of Willow's own schema.
var willowTables = func() map[string]bool {
	m := map[string]bool{}
	for _, t := range tableRe.FindAllStringSubmatch(schema, -1) {
		m[t[1]] = true
	}
	return m
}()

// OpenExisting opens a repository that must already exist: the database must
// hold Willow's tables, so a mistyped path or an unrelated SQLite file is never
// turned into an empty repository.
func OpenExisting(dir string, opts ...Option) (*Store, error) {
	p := filepath.Join(dir, "willow.db")
	if st, err := os.Stat(p); err != nil || st.Size() == 0 {
		return nil, fmt.Errorf("no Willow repository in %s (create one with 'willow init')", dir)
	}
	db, err := sql.Open("sqlite", "file:"+dsnPath(p)+"?mode=ro&_pragma=busy_timeout(10000)")
	if err != nil {
		return nil, err
	}
	// Every table must already exist: an incomplete restore must fail
	// rather than have its missing tables silently recreated empty (an empty
	// area_members table would quietly lift every restriction's membership).
	// The tables and the marks are read as of one moment, so a server that
	// is just making its tables and setting their marks is seen with both
	// or with neither.
	have, marked := map[string]bool{}, map[string]bool{}
	rt, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err == nil {
		defer rt.Rollback()
		var rows *sql.Rows
		if rows, err = rt.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`); err == nil {
			for rows.Next() && err == nil {
				var n string
				if err = rows.Scan(&n); err == nil {
					have[n] = true
				}
			}
			if err == nil {
				err = rows.Err()
			}
			rows.Close()
		}
	}
	if err == nil && have["meta"] {
		mrows, merr := rt.Query("SELECT key FROM meta")
		if merr != nil {
			db.Close()
			return nil, fmt.Errorf("read %s: %w", p, merr)
		}
		for mrows.Next() && merr == nil {
			var k string
			merr = mrows.Scan(&k)
			marked[k] = true
		}
		if merr == nil {
			merr = mrows.Err()
		}
		mrows.Close()
		if merr != nil {
			db.Close()
			return nil, fmt.Errorf("read %s: %w", p, merr)
		}
	}
	for t, key := range addedTables {
		if key != "" && have[t] {
			marked[key] = true // one surviving table of a set means the set existed
		}
	}
	if rt != nil {
		rt.Rollback()
	}
	db.Close()
	var missing []string
	names := append([]string(nil), legacyTables...)
	for _, t := range tableRe.FindAllStringSubmatch(schema, -1) {
		names = append(names, t[1])
	}
	sort.Strings(names)
	for _, t := range names {
		key, added := addedTables[t]
		if !have[t] && (!added || marked[key]) {
			missing = append(missing, t)
		}
	}
	var notDB *sqlite.Error
	if err != nil && !(errors.As(err, &notDB) && notDB.Code() == sqliteNotADB) {
		// It could not be read, which says nothing of what it is.
		return nil, fmt.Errorf("read %s: %w", p, err)
	}
	if err != nil || len(have) == 0 {
		return nil, fmt.Errorf("%s is not a Willow repository", dir)
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%s is an incomplete Willow repository (missing tables: %s); restore it completely", dir, strings.Join(missing, ", "))
	}
	return Open(dir, opts...)
}

// OpenToVerify opens a repository that must already exist only to read it,
// whichever server runs it: for Verify by someone who has Willow and not
// that server. Nothing is written to its database or its objects, not the
// upgrade of a repository an earlier release made and not a mark, and every
// change is refused. (Beside a database in WAL mode SQLite makes its -wal
// and -shm files for any reader, and so for this one.) Verify checks all
// that is Willow's, and reports as NotChecked what the server keeps there
// of its own.
func OpenToVerify(dir string, opts ...Option) (*Store, error) {
	return OpenExisting(dir, append(opts[:len(opts):len(opts)], func(o *openOptions) { o.readOnly = true })...)
}

// sqliteNotADB is SQLite's result code for a file that is not a database.
const sqliteNotADB = 26

var errReadOnly = errors.New("store: the repository is open only to be read")

var tableRe = regexp.MustCompile(`CREATE TABLE IF NOT EXISTS (\w+)`)

// dsnPath escapes the characters that would otherwise end a SQLite file:
// URI's path, so a data directory may contain #, ? or %.
func dsnPath(p string) string {
	return strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23").Replace(p)
}

func (s *Store) Close() error {
	s.ro.Close()
	return s.db.Close()
}

// Dir is the data directory the repository is in.
func (s *Store) Dir() string { return s.dir }

// tx runs fn inside a serialised write transaction.
func (s *Store) tx(fn func(*sql.Tx) error) error { return s.txUndo(fn, nil) }

// txUndo is tx that runs undo, if set, when the transaction fails, before
// the next write transaction can start.
func (s *Store) txUndo(fn func(*sql.Tx) error, undo func()) error {
	if s.readOnly {
		return errReadOnly
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	err := func() error {
		t, err := s.db.BeginTx(context.Background(), nil)
		if err != nil {
			return err
		}
		if err := fn(t); err != nil {
			t.Rollback()
			return err
		}
		return t.Commit()
	}()
	if err != nil && undo != nil {
		undo()
	}
	return err
}

// snapshot runs fn in a read transaction of its own connection: fn sees the
// repository as it was at its first query, whatever is committed meanwhile,
// and holds up no writer. Verification reads through it; it re-hashes every
// object, which takes long enough that nobody should have to wait for it.
func (s *Store) snapshot(fn func(*sql.Tx) error) error {
	// The pool's connections begin every transaction as a write (see Open),
	// so a reader that must not take the write lock connects apart from it.
	db, err := sql.Open("sqlite", "file:"+dsnPath(filepath.Join(s.dir, "willow.db"))+
		"?mode=ro&_pragma=busy_timeout(10000)")
	if err != nil {
		return err
	}
	defer db.Close()
	t, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer t.Rollback()
	return fn(t)
}

// querier is satisfied by *sql.DB and *sql.Tx.
type querier interface {
	Querier
	Exec(string, ...any) (sql.Result, error)
}

// Querier reads the repository's database: a transaction (Tx), a snapshot
// (Extension.Verify) or a read-only connection (Reader).
type Querier interface {
	QueryRow(string, ...any) *sql.Row
	Query(string, ...any) (*sql.Rows, error)
}

// ---------------------------------------------------------------- users

// Site roles (the account's role across the whole site; access.go has the
// project roles each area gives). Users are never deleted, only deactivated,
// so every audit entry and signature keeps resolving to a real person.
const (
	RoleAdmin      = "admin"      // site administrator: users, every project, its members and access; break locks
	RoleProgrammer = "programmer" // works in projects with the role they give (contributor unless they say otherwise)
	RoleViewer     = "viewer"     // read-only account: a reader at most, in every project (auditors, sponsors)
)

type User struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	FullName string `json:"full_name"`
	Email    string `json:"email"`
	Role     string `json:"role"`
	IsAdmin  bool   `json:"is_admin"`
	Active   bool   `json:"active"`

	// signedInWith is the password hash this user is bound to: the one
	// their password was checked against (Authenticate, CheckPassword,
	// ConfirmPassword) or the one they had when BindPassword was asked.
	// IssueToken and Tx.StillSignedIn refuse the user once the password has
	// been changed or reset since.
	signedInWith string
}

// samePassword fails with ErrSignInExpired unless the user's password hash
// is still ph: the password checked before a write transaction must not
// have been changed or reset in the meantime. Scrypt is too slow to run
// inside the transaction, so the check is done before it and this compares
// the hash it was done against.
func samePassword(q querier, id int64, ph string) error {
	var now string
	if err := q.QueryRow("SELECT password_hash FROM users WHERE id = ?", id).Scan(&now); err != nil {
		return err
	}
	if now != ph {
		return ErrSignInExpired
	}
	return nil
}

// CanWrite reports whether the user may change anything.
func (u *User) CanWrite() bool { return u.Active && u.Role != RoleViewer }

func requireWriter(u *User) error {
	if !u.CanWrite() {
		return core.Forbidden("%s has read-only access", u.Username)
	}
	return nil
}

// System is the pseudo user recorded for server-initiated audit events.
var System = &User{ID: 0, Username: "system", FullName: "Willow system", Role: RoleAdmin, IsAdmin: true, Active: true}

func hashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	const n, r, p = 1 << 15, 8, 1
	key, err := scrypt.Key([]byte(pw), salt, n, r, p, 32)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("scrypt$%d$%d$%d$%x$%x", n, r, p, salt, key), nil
}

func checkPassword(encoded, pw string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "scrypt" {
		return false
	}
	n, _ := strconv.Atoi(parts[1])
	r, _ := strconv.Atoi(parts[2])
	p, _ := strconv.Atoi(parts[3])
	salt, err1 := hex.DecodeString(parts[4])
	want, err2 := hex.DecodeString(parts[5])
	if err1 != nil || err2 != nil {
		return false
	}
	got, err := scrypt.Key([]byte(pw), salt, n, r, p, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

const userCols = "id, username, full_name, email, role, active"

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	defer func() { u.IsAdmin = u.Role == RoleAdmin }()
	if err := row.Scan(&u.ID, &u.Username, &u.FullName, &u.Email, &u.Role, &u.Active); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, core.NotFound("user not found")
		}
		return nil, err
	}
	return &u, nil
}

// normEmail checks an email address loosely (one @, something either side, no
// spaces) and trims it.
func normEmail(email string) (string, error) {
	email = strings.TrimSpace(email)
	at := strings.IndexByte(email, '@')
	if email == "" {
		return "", core.BadRequest("an email address is required")
	}
	if len(email) > maxLoginLen || at < 1 || at != strings.LastIndexByte(email, '@') || at == len(email)-1 ||
		strings.ContainsAny(email, " \t\r\n<>,;\"") {
		return "", core.BadRequest("%q is not a valid email address", email)
	}
	return email, nil
}

func uniqueEmail(err error, email string) error {
	if err != nil && strings.Contains(err.Error(), "UNIQUE") && strings.Contains(err.Error(), "email_key") {
		return core.BadRequest("%s is already used by another account", email)
	}
	return err
}

// CreateUser adds a user. actor is the administrator doing it (nil during init).
func (s *Store) CreateUser(actor *User, username, fullName, email, password, role string) (*User, error) {
	if actor != nil && !actor.IsAdmin {
		return nil, core.Forbidden("only administrators can create users")
	}
	if role == "" {
		role = RoleProgrammer
	}
	if role != RoleAdmin && role != RoleProgrammer && role != RoleViewer {
		return nil, core.BadRequest("role must be admin, programmer or viewer")
	}
	username = strings.TrimSpace(username)
	if username == "" || strings.ContainsAny(username, " /\\@:") {
		return nil, core.BadRequest("invalid username %q", username)
	}
	if strings.TrimSpace(fullName) == "" {
		return nil, core.BadRequest("full name is required (it is printed on electronic signatures)")
	}
	email, err := normEmail(email)
	if err != nil {
		return nil, err
	}
	if err := checkNewPassword(password, username, fullName, email); err != nil {
		return nil, err
	}
	ph, err := hashPassword(password)
	if err != nil {
		return nil, err
	}
	var u *User
	err = s.tx(func(t *sql.Tx) error {
		res, err := t.Exec(`INSERT INTO users(username, full_name, email, email_key, password_hash, role, created_at) VALUES (?,?,?,?,?,?,?)`,
			username, fullName, email, emailKey(email), ph, role, core.Now())
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") && strings.Contains(err.Error(), "username") {
				return core.BadRequest("user %q already exists", username)
			}
			return uniqueEmail(err, email)
		}
		id, _ := res.LastInsertId()
		u = &User{ID: id, Username: username, FullName: fullName, Email: email, Role: role, IsAdmin: role == RoleAdmin, Active: true}
		a := actor
		if a == nil {
			a = System
		}
		return appendAudit(t, a, "user.create", username, map[string]any{"full_name": fullName, "email": email, "role": role})
	})
	return u, err
}

// SetUserRole changes a user's site role. The last active site administrator
// cannot be demoted, so the site is never left without one.
func (s *Store) SetUserRole(actor *User, username, role string) error {
	if role != RoleAdmin && role != RoleProgrammer && role != RoleViewer {
		return core.BadRequest("role must be admin, programmer or viewer")
	}
	return s.tx(func(t *sql.Tx) error {
		// Checked here, so an administrator demoted meanwhile cannot.
		if cur, err := currentUser(t, actor); err != nil || !cur.IsAdmin {
			return core.Forbidden("only site administrators can change site roles")
		}
		u, err := scanUser(t.QueryRow("SELECT "+userCols+" FROM users WHERE username = ?", username))
		if err != nil {
			return core.NotFound("user %q not found", username)
		}
		if u.Role == role {
			return nil
		}
		if u.Role == RoleAdmin && u.Active {
			var n int
			if err := t.QueryRow("SELECT COUNT(*) FROM users WHERE role = 'admin' AND active = 1").Scan(&n); err != nil {
				return err
			}
			if n <= 1 {
				return core.StateError("%s is the only active site administrator; make someone else one first", username)
			}
		}
		if _, err := t.Exec("UPDATE users SET role = ? WHERE id = ?", role, u.ID); err != nil {
			return err
		}
		// Project memberships are kept: a read-only account is capped at
		// reader where roles are resolved, and gets them back if restored.
		return appendAudit(t, actor, "user.role", username, map[string]any{"from": u.Role, "role": role})
	})
}

// SetUserActive deactivates (or reactivates) a user and revokes their tokens.
func (s *Store) SetUserActive(actor *User, username string, active bool) error {
	if !actor.IsAdmin {
		return core.Forbidden("only administrators can deactivate users")
	}
	return s.tx(func(t *sql.Tx) error {
		u, err := scanUser(t.QueryRow("SELECT "+userCols+" FROM users WHERE username = ?", username))
		if err != nil {
			if isNotFound(err) {
				return core.NotFound("user %q not found", username)
			}
			return err
		}
		if _, err := t.Exec("UPDATE users SET active = ? WHERE id = ?", active, u.ID); err != nil {
			return err
		}
		u.Active = active
		if !active {
			if _, err := t.Exec("DELETE FROM tokens WHERE user_id = ?", u.ID); err != nil {
				return err
			}
			if err := s.accountChanged(t, actor, u, Deactivated); err != nil {
				return err
			}
		}
		return appendAudit(t, actor, "user.active", username, map[string]any{"active": active})
	})
}

// ResetPassword sets a user's password for them, for a user who has
// forgotten it. It revokes all of their tokens and sessions and clears their
// failed attempts. It does not reactivate a deactivated user.
func (s *Store) ResetPassword(actor *User, username, password string) error {
	if !actor.IsAdmin {
		return core.Forbidden("only administrators can reset passwords")
	}
	target, err := s.UserByName(username)
	if err != nil {
		if isNotFound(err) {
			return core.NotFound("user %q not found", username)
		}
		return err
	}
	if err := checkNewPassword(password, target.Username, target.FullName, target.Email); err != nil {
		return err
	}
	ph, err := hashPassword(password)
	if err != nil {
		return err
	}
	return s.tx(func(t *sql.Tx) error {
		var id int64
		if err := t.QueryRow("SELECT id FROM users WHERE username = ?", username).Scan(&id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return core.NotFound("user %q not found", username)
			}
			return err
		}
		if _, err := t.Exec("UPDATE users SET password_hash = ? WHERE id = ?", ph, id); err != nil {
			return err
		}
		if _, err := t.Exec("DELETE FROM tokens WHERE user_id = ?", id); err != nil {
			return err
		}
		if _, err := t.Exec("DELETE FROM auth_failures WHERE user_id = ?", id); err != nil {
			return err
		}
		if err := s.accountChanged(t, actor, target, PasswordReset); err != nil {
			return err
		}
		return appendAudit(t, actor, "user.password_reset", username, map[string]any{})
	})
}

func (s *Store) UserByName(name string) (*User, error) {
	return scanUser(s.db.QueryRow("SELECT "+userCols+" FROM users WHERE username = ?", name))
}

func (s *Store) UserByID(id int64) (*User, error) {
	return scanUser(s.db.QueryRow("SELECT "+userCols+" FROM users WHERE id = ?", id))
}

func (s *Store) Users() ([]User, error) {
	rows, err := s.db.Query("SELECT " + userCols + " FROM users ORDER BY username")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

// Authenticate checks a sign-in from client (its address, as api.ClientKey
// gives it): login is an email address or a user name. Failures are audited
// and throttled per account and per client (throttle.go), so the email address
// and user name share one allowance; unknown accounts cost the same scrypt
// work, and are audited and throttled the same way, as known ones. The user
// it returns is bound to the password that was checked: IssueToken refuses
// them once it has been changed or reset.
func (s *Store) Authenticate(login, password, client string) (*User, error) {
	u, scope, err := s.AuthenticateWith(login, password, client, nil)
	if err != nil {
		return nil, err
	}
	return u, s.ClearFailures(u, scope)
}

// AuthenticateWith is Authenticate for a server with more steps to its
// sign-in than the password, and allowances of its own.
//
// It does not clear the failures counted so far: the caller does, with
// ClearFailures and the scope returned, once the whole sign-in is complete.
// A password that is right must not buy more guesses at the step after it.
//
// allowance, if not nil, is asked about the account login names before
// anything is counted. It may name an allowance of the caller's own (a scope
// other than ScopeSignIn and ScopeSession): failures then count against
// that, with its own MaxFailures, instead of the account's sign-in allowance
// and the client's. A server gives one to a browser the account has signed
// in from before, so that strangers who lock the account's sign-in form do
// not lock its own user out. "" keeps the usual allowances.
func (s *Store) AuthenticateWith(login, password, client string, allowance func(u *User) (string, error)) (*User, string, error) {
	login = strings.TrimSpace(login)
	bad := core.Unauthorized("invalid email, user name or password")
	if len(login) > maxLoginLen || login == "" {
		return nil, "", bad
	}
	col, key := "username = ?", login
	if strings.Contains(login, "@") {
		col, key = "email_key = ? AND email_key != ''", emailKey(login)
	}
	detail := map[string]any{"client": client}
	scope := ScopeSignIn
	if allowance != nil {
		named, err := scanUser(s.db.QueryRow("SELECT "+userCols+" FROM users WHERE "+col, key))
		if err != nil && !isNotFound(err) {
			return nil, "", err
		}
		if err == nil {
			own, err := allowance(named)
			if err != nil {
				return nil, "", err
			}
			if own == ScopeSession {
				return nil, "", fmt.Errorf("store: %q is not an allowance for a sign-in", own)
			}
			if own != "" && own != ScopeSignIn {
				scope = own
				detail["allowance"] = own
			}
		}
	}
	var ca *attempt
	if scope == ScopeSignIn {
		var err error
		if ca, err = s.clientAttempt(client); err != nil {
			return nil, "", err
		}
		defer ca.done()
	}
	var id int64
	var name, ph string
	var active bool
	switch err := s.db.QueryRow("SELECT id, username, password_hash, active FROM users WHERE "+col, key).Scan(&id, &name, &ph, &active); {
	case errors.Is(err, sql.ErrNoRows):
		// No such account: the same work, audit events and answers as a
		// wrong password, so they do not reveal which names exist. Names
		// are matched as the lookup matches them: user names exactly, email
		// addresses by their key (ignoring case, in any script).
		name = key
		na, err := s.names.attempt(name)
		if err == errBlocked {
			err = tooManyAttempts()
		}
		if err != nil {
			return nil, "", err
		}
		defer na.done()
		checkPassword(s.dummy, password)
		if err := s.nameFailure(name, na, detail, ca.fail()); err != nil {
			return nil, "", err
		}
		return nil, "", bad
	case err != nil:
		return nil, "", err
	}
	release, locked, err := s.accountAttempt(id, scope)
	if err != nil {
		return nil, "", err
	}
	if locked {
		return nil, "", tooManyAttempts()
	}
	defer release()
	if ok := checkPassword(ph, password); !ok || !active {
		if err := s.accountFailure(id, name, scope, System, "auth.failure", detail, ca.fail()); err != nil {
			return nil, "", err
		}
		return nil, "", bad
	}
	if s.passwordChecked != nil {
		s.passwordChecked()
	}
	u, err := s.UserByName(name)
	if err != nil {
		return nil, "", err
	}
	u.signedInWith = ph
	return u, scope, nil
}

// sessionAttempt reserves an in-session password check by u (throttle.go).
func (s *Store) sessionAttempt(u *User) (release func(), err error) {
	release, locked, err := s.accountAttempt(u.ID, ScopeSession)
	if err == nil && locked {
		err = core.Unauthorized("too many failed attempts; try again in %d minutes", int(FailureWindow.Minutes()))
	}
	return release, err
}

// passwordFailure counts a failed in-session password check by u against
// the throttle and records it in the audit trail as action.
func (s *Store) passwordFailure(u *User, action, reason string) error {
	return s.accountFailure(u.ID, u.Username, ScopeSession, u, action, map[string]any{"reason": reason}, nil)
}

// confirmPassword checks the signed-in user's password before a change to
// their account (email or password). It returns the hash it checked against:
// the change's transaction must pass it to samePassword, so that a password
// changed or reset during the check does not let the change through.
func (s *Store) confirmPassword(u *User, password string) (string, error) {
	ph, err := s.passwordOf(u, password)
	if err != nil {
		return "", err
	}
	return ph, s.clearAccountFailures(u.ID, ScopeSession)
}

// passwordOf checks the signed-in user's password, counting a wrong one
// against their session allowance, and returns the hash it checked against.
// It leaves earlier failures on the count.
func (s *Store) passwordOf(u *User, password string) (string, error) {
	release, err := s.sessionAttempt(u)
	if err != nil {
		return "", err
	}
	defer release()
	var ph string
	if err := s.db.QueryRow("SELECT password_hash FROM users WHERE id = ?", u.ID).Scan(&ph); err != nil {
		return "", err
	}
	if !checkPassword(ph, password) {
		reason := "your current password is incorrect"
		if err := s.passwordFailure(u, "auth.failure", reason); err != nil {
			return "", err
		}
		return "", core.Unauthorized("%s", reason)
	}
	if s.passwordChecked != nil {
		s.passwordChecked()
	}
	return ph, nil
}

// reauthenticate executes the signing ceremony (Part 11 §11.200(a)): the
// signer re-enters both identification components, user name and password,
// at the moment of signing, independently of how the session authenticated.
func (s *Store) reauthenticate(u *User, username, password string) error {
	if err := requireWriter(u); err != nil {
		return err
	}
	release, err := s.sessionAttempt(u)
	if err != nil {
		return err
	}
	defer release()
	signatureFailure := func(reason string) error {
		if err := s.passwordFailure(u, "signature.auth_failure", reason); err != nil {
			return err
		}
		return core.Unauthorized("signature rejected: %s", reason)
	}
	if username != u.Username {
		return signatureFailure("user name does not match the signed-in user")
	}
	var ph string
	if err := s.db.QueryRow("SELECT password_hash FROM users WHERE id = ?", u.ID).Scan(&ph); err != nil {
		return err
	}
	if !checkPassword(ph, password) {
		return signatureFailure("password is incorrect")
	}
	return s.clearAccountFailures(u.ID, ScopeSession)
}

// SetPassword changes the signed-in user's password after checking the
// current one, and signs out every other session and API token: wlw gets a
// new token with its SSH key. keep is the token of the session making the
// change.
func (s *Store) SetPassword(u *User, current, next, keep string) error {
	if err := checkNewPassword(next, u.Username, u.FullName, u.Email); err != nil {
		return err
	}
	if next == current {
		return core.BadRequest("the new password must differ from the current one")
	}
	old, err := s.confirmPassword(u, current)
	if err != nil {
		return err
	}
	ph, err := hashPassword(next)
	if err != nil {
		return err
	}
	return s.tx(func(t *sql.Tx) error {
		// Only over the password just checked: not over an administrator's
		// reset or another change that landed meanwhile.
		res, err := t.Exec("UPDATE users SET password_hash = ? WHERE id = ? AND password_hash = ?", ph, u.ID, old)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return core.StateError("your password was changed while this change was being made; sign in again with the new password")
		}
		if _, err := t.Exec("DELETE FROM tokens WHERE user_id = ? AND token_hash != ?", u.ID, core.HashBytes([]byte(keep))); err != nil {
			return err
		}
		if err := s.accountChanged(t, u, u, PasswordChanged); err != nil {
			return err
		}
		return appendAudit(t, u, "user.password", u.Username, map[string]any{})
	})
}

// IssueToken creates a session token for a user and returns it (shown once).
// A user bound to a password (see Authenticate) gets none once that password
// has been changed or reset.
func (s *Store) IssueToken(u *User, label string, ttl time.Duration) (string, error) {
	return s.issueToken(u, label, nil, time.Now().UTC().Add(ttl), map[string]any{"label": label})
}

// issueToken creates a token; with key, one that the key's deletion revokes.
func (s *Store) issueToken(u *User, label string, key *SSHKey, exp time.Time, detail map[string]any) (string, error) {
	var tok string
	err := s.tx(func(t *sql.Tx) (err error) {
		tok, err = newToken(t, u, label, key, exp, 0, detail)
		return err
	})
	return tok, err
}

// newToken creates a token for u within t: with key, one that the key's
// deletion revokes; with origin, one that Tx.RevokeTokensFrom ends.
func newToken(t *sql.Tx, u *User, label string, key *SSHKey, exp time.Time, origin int64, detail map[string]any) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	tok := "wlw_" + hex.EncodeToString(raw)
	// The password must not have been changed or reset since it was checked.
	if err := stillSignedIn(t, u); err != nil {
		return "", err
	}
	var keyID int64
	if key != nil {
		// The key may have been deleted since it signed in: then no token.
		keyID = key.ID
		res, err := t.Exec("UPDATE ssh_keys SET last_used_at = ? WHERE id = ? AND user_id = ? AND fingerprint = ?",
			core.Now(), key.ID, u.ID, key.Fingerprint)
		if err != nil {
			return "", err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return "", core.Unauthorized("this SSH key has been deleted")
		}
	}
	// Expired tokens are never accepted; clear them out while here.
	if _, err := t.Exec("DELETE FROM tokens WHERE expires_at <= ?", core.Now()); err != nil {
		return "", err
	}
	if _, err := t.Exec("INSERT INTO tokens(token_hash, user_id, label, created_at, expires_at, key_id, external_id) VALUES (?,?,?,?,?,?,?)",
		core.HashBytes([]byte(tok)), u.ID, label, core.Now(), exp.Format("2006-01-02T15:04:05.000Z"), keyID, origin); err != nil {
		return "", err
	}
	return tok, appendAudit(t, u, "token.issue", u.Username, detail)
}

// stillSignedIn fails with ErrSignInExpired, within t, if u is bound to a
// password that is no longer the account's.
func stillSignedIn(t querier, u *User) error {
	if u.signedInWith == "" {
		return nil
	}
	return samePassword(t, u.ID, u.signedInWith)
}

// ErrSignInExpired means a sign-in was overtaken: the password it checked
// has been changed or reset since. Sign in again from the start.
var ErrSignInExpired = core.Unauthorized("your sign-in has expired; enter your password again")

// RevokeToken deletes a token (logout).
func (s *Store) RevokeToken(tok string) error {
	return s.tx(func(t *sql.Tx) error {
		_, err := t.Exec("DELETE FROM tokens WHERE token_hash = ?", core.HashBytes([]byte(tok)))
		return err
	})
}

// UserForToken resolves an API or session token.
func (s *Store) UserForToken(tok string) (*User, error) {
	u, err := scanUser(s.db.QueryRow(`SELECT u.id, u.username, u.full_name, u.email, u.role, u.active
		FROM tokens t JOIN users u ON u.id = t.user_id WHERE t.token_hash = ? AND t.expires_at > ?`, core.HashBytes([]byte(tok)), core.Now()))
	if err != nil || !u.Active {
		return nil, core.Unauthorized("invalid or expired token")
	}
	return u, nil
}

// ---------------------------------------------------------------- areas

// Area is a registered compound, study or reporting effort directory.
type Area struct {
	Path        string `json:"path"`
	Kind        string `json:"kind"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Restricted  bool   `json:"restricted"`
	// Everyone is what users who are not members may do in the area:
	// EveryoneContribute or EveryoneRead, or EveryoneNone when Restricted.
	Everyone string `json:"everyone"`
}

var areaKinds = map[string]bool{"compound": true, "study": true, "effort": true}

// CreateArea registers an area, or updates the kind, title and description of
// one already registered. Site administrators register areas anywhere; a
// project admin registers areas inside their project (and becomes an admin
// of a new one, so restricting it does not lock them out).
func (s *Store) CreateArea(actor *User, a Area) error {
	p, err := core.MustFilePath(a.Path)
	if err != nil {
		return err
	}
	if !areaKinds[a.Kind] {
		return core.BadRequest("area kind must be compound, study or effort")
	}
	return s.tx(func(t *sql.Tx) error {
		// One area per path in any letter case, as access checks match
		// paths: a case variant names the area already registered.
		asked, exists := p, false
		rows, err := t.Query("SELECT path FROM areas")
		if err != nil {
			return err
		}
		for rows.Next() {
			var x string
			rows.Scan(&x)
			// An exact match wins over a case variant an older repository may hold.
			if x == asked || (!exists && pathFold(x) == pathFold(asked)) {
				p, exists = x, true
			}
		}
		if err := rows.Close(); err != nil {
			return err
		}
		acc, err := loadAccess(t, actor)
		if err != nil {
			return err
		}
		// The same answer, in the caller's own words, whether or not a
		// hidden area is registered there.
		if !acc.Can(p) {
			return core.NotFound("%s not found", asked)
		}
		if !acc.CanManage(p) {
			return core.Forbidden("only site administrators, and administrators of an enclosing project, can register areas")
		}
		if _, err := t.Exec(`INSERT INTO areas(path, kind, title, description, restricted, created_at) VALUES (?,?,?,?,?,?)
			ON CONFLICT(path) DO UPDATE SET kind = excluded.kind, title = excluded.title, description = excluded.description`,
			p, a.Kind, a.Title, a.Description, a.Restricted, core.Now()); err != nil {
			return err
		}
		if !exists && !acc.IsAdmin() {
			if _, err := t.Exec("INSERT INTO area_members(path, user_id, role) VALUES (?,?,?)", p, actor.ID, ProjectAdmin); err != nil {
				return err
			}
		}
		return appendAudit(t, actor, "area.register", p, map[string]any{"kind": a.Kind, "title": a.Title, "restricted": a.Restricted})
	})
}

func (s *Store) Areas() ([]Area, error) {
	rows, err := s.db.Query("SELECT path, kind, title, description, restricted, everyone FROM areas ORDER BY path")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Area
	for rows.Next() {
		var a Area
		if err := rows.Scan(&a.Path, &a.Kind, &a.Title, &a.Description, &a.Restricted, &a.Everyone); err != nil {
			return nil, err
		}
		if a.Restricted {
			a.Everyone = EveryoneNone
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// underPrefix returns a SQL fragment and args matching paths at or under
// prefix. It compares bytes: a path is under "S/adam" if it sorts from
// "S/adam/" up to, not including, "S/adam0" ('0' is the byte after '/').
// LIKE would not do: it ignores the case of ASCII letters, so it would list
// the files of a directory "Dir" under "dir", and it cannot use the index.
func underPrefix(col, prefix string) (string, []any) {
	if prefix == "" {
		return "1=1", nil
	}
	return "(" + col + " = ? OR (" + col + " >= ? AND " + col + " < ?))", []any{prefix, prefix + "/", prefix + "0"}
}
