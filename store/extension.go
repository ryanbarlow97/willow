package store

// A server built on Willow may keep tables of its own in the repository's
// database, so that what it changes there commits with what Willow changes
// and with the audit event that records both. Grove, the web platform, keeps
// its browser sign-in this way: two-factor codes, security keys, trusted
// browsers, linked accounts and email confirmations are its code and its
// tables, and Willow knows only that a repository has an extension.
//
// The rules: Willow's rules and writes stay in this package. An extension
// changes its own tables, and the meta keys it sets, only through Update,
// with the audit event in the same transaction, and never writes Willow's
// tables. It reads Willow's tables through the store's methods.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/ryanbarlow97/willow/core"
)

// An Extension is what a server built on Willow adds to a repository.
type Extension struct {
	// Name is the server's name, which is also its command's: "grove".
	// A repository an extension has opened is marked with it, and from then
	// on is opened only with that extension.
	Name string
	// Tables are the tables the extension keeps in the repository's
	// database. A repository holding rows in any other table that is not
	// Willow's is refused.
	Tables []string
	// Init runs in the one transaction in which Open checks who may use the
	// repository, brings Willow's schema up to date and marks the
	// repository as this extension's. It creates the extension's tables.
	Init func(t *Tx) error
	// Open runs after that transaction has committed and before Open
	// returns, for what cannot be in it (a key file). (*Store).Dir gives it
	// the data directory.
	Open func(s *Store) error
	// AccountChanged runs in the transaction that changes or resets u's
	// password, deactivates u, or sets u's email address; by is who did it.
	AccountChanged func(t *Tx, by, u *User, what AccountChange) error
	// Verify runs in the snapshot Verify reads, and reports what it finds
	// and how much it checked.
	Verify func(q Querier, r *VerifyReport) error
}

// An AccountChange is what happened to the account in AccountChanged.
type AccountChange int

const (
	PasswordChanged AccountChange = iota + 1 // by the user (SetPassword)
	PasswordReset                            // by an administrator (ResetPassword)
	Deactivated                              // SetUserActive(false)
	EmailSet                                 // at once, by an administrator (SetEmail, SetOwnEmail)
)

// Option changes how Open and OpenExisting open a repository.
type Option func(*openOptions)

type openOptions struct {
	program string
	ext     *Extension
}

// CommandName names the command an administrator runs on this server, where
// a message tells them what to run. Without it that is "willow", or the name
// of the extension the repository is opened with.
func CommandName(name string) Option { return func(o *openOptions) { o.program = name } }

// WithExtension opens the repository as the server that has extension e.
func WithExtension(e *Extension) Option { return func(o *openOptions) { o.ext = e } }

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// check refuses an extension that is not well formed.
func (e *Extension) check() error {
	if e == nil {
		return nil
	}
	if !nameRe.MatchString(e.Name) {
		return fmt.Errorf("store: %q is not a name for an extension", e.Name)
	}
	for _, t := range e.Tables {
		if !nameRe.MatchString(t) || willowTables[t] {
			return fmt.Errorf("store: extension %s cannot keep a table named %q", e.Name, t)
		}
	}
	return nil
}

func (e *Extension) owns(table string) bool {
	if e == nil {
		return false
	}
	for _, t := range e.Tables {
		if t == table {
			return true
		}
	}
	return false
}

// admit refuses, within q, a repository this store may not use: one that
// another extension (or, for a store with none, any extension) is marked as
// running, and one that holds rows in a table that is neither Willow's nor
// this store's extension's. The first release made the tables of Grove's
// sign-in in every repository and has no mark, so only their rows tell
// whether a server has used them; and that release deleted those rows
// itself, in the transactions that now call AccountChanged, which a store
// without the extension cannot do.
//
// It is asked when the repository is opened and again where it matters that
// the answer has not changed since: in the account transactions
// (accountChanged), in the snapshot Verify reads and of the copy Backup
// makes.
func (s *Store) admit(q Querier) error {
	rows, err := q.Query("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		return err
	}
	var others []string
	meta := false
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		if n == "meta" {
			meta = true
		}
		if !willowTables[n] && !s.ext.owns(n) {
			others = append(others, n)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	name, mark := "", ""
	if s.ext != nil {
		name = s.ext.Name
	}
	if meta {
		if err := q.QueryRow("SELECT value FROM meta WHERE key = 'extension'").Scan(&mark); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if mark != "" && mark != name {
		return core.StateError("this repository is run by %s: use '%s <command>' on it, not '%s'", mark, mark, s.program)
	}
	for _, n := range others {
		var used bool
		if err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM "` + strings.ReplaceAll(n, `"`, `""`) + `")`).Scan(&used); err != nil {
			return err
		}
		if used {
			return core.StateError("this repository is run by a server built on Willow, which keeps data in it that '%s' does not (table %s): use that server's own command on it",
				s.program, n)
		}
	}
	return nil
}

// accountChanged runs, in the transaction t that changes or resets u's
// password, deactivates u or sets u's email address, what the repository's
// extension does then. It first checks that the repository is still this
// store's to change: a command left waiting at a prompt must not change a
// password after another server has begun to use the repository.
func (s *Store) accountChanged(t *sql.Tx, by, u *User, what AccountChange) error {
	if err := s.admit(t); err != nil {
		return err
	}
	if s.ext == nil || s.ext.AccountChanged == nil {
		return nil
	}
	return s.ext.AccountChanged(&Tx{t: t, s: s}, by, u, what)
}

// ---------------------------------------------------------------- transactions

// Update runs fn in a write transaction, one at a time with every other
// write to the repository: fn's statements, the audit events it appends and
// what it asks of Willow through t all commit together, or not at all.
func (s *Store) Update(fn func(t *Tx) error) error {
	return s.tx(func(t *sql.Tx) error { return fn(&Tx{t: t, s: s}) })
}

// Reader reads the repository's database on a read-only connection, outside
// any transaction: for an extension's reads of its own tables.
func (s *Store) Reader() Querier { return s.ro }

// Scrub is Update for a transaction that overwrites values which must not
// stay readable in the database file: the space they held is zeroed.
// TruncateWAL then removes the copies in the write-ahead log.
func (s *Store) Scrub(fn func(t *Tx) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var was int
	if err := conn.QueryRowContext(ctx, "PRAGMA secure_delete").Scan(&was); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA secure_delete = ON"); err != nil {
		return err
	}
	if was == 0 {
		defer conn.ExecContext(ctx, "PRAGMA secure_delete = OFF")
	}
	t, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(&Tx{t: t, s: s}); err != nil {
		t.Rollback()
		return err
	}
	return t.Commit()
}

// TruncateWAL moves everything committed into willow.db and empties the
// write-ahead log beside it. It reports whether it could: it cannot while
// another connection is reading, and is then worth trying again later.
func (s *Store) TruncateWAL() (bool, error) {
	var busy, logged, moved int
	if err := s.db.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logged, &moved); err != nil {
		return false, err
	}
	return busy == 0, nil
}

// Tx is a write transaction on the repository's database (Update), for the
// tables of an extension. It also does, inside the transaction, the things
// of Willow's that an extension's changes must commit with.
type Tx struct {
	t *sql.Tx
	s *Store
}

func (t *Tx) Exec(query string, args ...any) (sql.Result, error) { return t.t.Exec(query, args...) }
func (t *Tx) Query(query string, args ...any) (*sql.Rows, error) { return t.t.Query(query, args...) }
func (t *Tx) QueryRow(query string, args ...any) *sql.Row        { return t.t.QueryRow(query, args...) }

// Audit appends an event to the audit trail.
func (t *Tx) Audit(actor *User, action, target string, detail map[string]any) error {
	return appendAudit(t.t, actor, action, target, detail)
}

// User returns the user with this id as the transaction sees them.
func (t *Tx) User(id int64) (*User, error) {
	return scanUser(t.t.QueryRow("SELECT "+userCols+" FROM users WHERE id = ?", id))
}

// StillSignedIn fails with ErrSignInExpired if u is bound to a password
// (Authenticate, CheckPassword, ConfirmPassword, BindPassword) that is no
// longer the account's: it has been changed or reset since. A change made
// on the strength of a password check asks this in its own transaction,
// because the check itself is too slow to make there.
func (t *Tx) StillSignedIn(u *User) error { return stillSignedIn(t.t, u) }

// IssueToken creates a session token for u and returns it (shown once),
// unless u is no longer signed in (StillSignedIn) or has been deactivated.
// origin, if not 0, is a number of the caller's that RevokeTokensFrom ends
// the token by: Grove gives the account link a sign-in came through.
func (t *Tx) IssueToken(u *User, label string, ttl time.Duration, origin int64) (string, error) {
	if origin < 0 {
		return "", fmt.Errorf("store: a token's origin cannot be negative")
	}
	var active bool
	if err := t.t.QueryRow("SELECT active FROM users WHERE id = ?", u.ID).Scan(&active); err != nil {
		return "", err
	}
	if !active {
		return "", ErrSignInExpired
	}
	return newToken(t.t, u, label, nil, time.Now().UTC().Add(ttl), origin, map[string]any{"label": label})
}

// RevokeTokensFrom ends every token issued with this origin and returns how
// many there were. The caller audits it.
func (t *Tx) RevokeTokensFrom(origin int64) (int64, error) {
	if origin <= 0 {
		return 0, fmt.Errorf("store: tokens are revoked by an origin they were given")
	}
	res, err := t.t.Exec("DELETE FROM tokens WHERE external_id = ?", origin)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RevokeIssuedTokens ends every token IssueToken gave u except keep, and
// leaves the ones wlw got with an SSH key. The caller audits it.
func (t *Tx) RevokeIssuedTokens(u *User, keep string) error {
	_, err := t.t.Exec("DELETE FROM tokens WHERE user_id = ? AND key_id = 0 AND token_hash != ?", u.ID, core.HashBytes([]byte(keep)))
	return err
}

// EmailAvailable refuses an address that another account than u has.
func (t *Tx) EmailAvailable(u *User, email string) error { return emailTaken(t.t, email, u.ID) }

// SetEmail makes email u's address, for a server that has confirmed that u
// holds it. The caller audits it.
func (t *Tx) SetEmail(u *User, email string) error {
	email, err := normEmail(email)
	if err != nil {
		return err
	}
	if err := emailTaken(t.t, email, u.ID); err != nil {
		return err
	}
	_, err = t.t.Exec("UPDATE users SET email = ?, email_key = ? WHERE id = ?", email, emailKey(email), u.ID)
	return uniqueEmail(err, email)
}
