package store

import (
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ryanbarlow97/willow/blob"
	"github.com/ryanbarlow97/willow/core"
)

// notes is an extension as a server built on Willow has one: a table of its
// own (one note per user), which it clears, with an audit event, when the
// user's password changes. It records what AccountChanged was told.
type notes struct {
	told []string
	fail error // what AccountChanged answers, when set
}

func (n *notes) extension() *Extension {
	return &Extension{
		Name:   "notes",
		Tables: []string{"notes"},
		Init: func(t *Tx) error {
			_, err := t.Exec("CREATE TABLE IF NOT EXISTS notes (user_id INTEGER PRIMARY KEY REFERENCES users(id), note TEXT NOT NULL)")
			return err
		},
		AccountChanged: func(t *Tx, by, u *User, what AccountChange) error {
			n.told = append(n.told, by.Username+" "+u.Username+" "+[]string{"", "changed", "reset", "deactivated", "email"}[what])
			if n.fail != nil {
				return n.fail
			}
			res, err := t.Exec("DELETE FROM notes WHERE user_id = ?", u.ID)
			if err != nil {
				return err
			}
			if gone, _ := res.RowsAffected(); gone > 0 {
				return t.Audit(by, "notes.drop", u.Username, map[string]any{})
			}
			return nil
		},
		Verify: func(q Querier, r *VerifyReport) error {
			var all, orphans int
			if err := q.QueryRow("SELECT COUNT(*), COALESCE(SUM(u.id IS NULL), 0) FROM notes n LEFT JOIN users u ON u.id = n.user_id").Scan(&all, &orphans); err != nil {
				return err
			}
			r.Count("notes", all)
			if orphans > 0 {
				r.Problem("%d notes belong to no user", orphans)
			}
			return nil
		},
	}
}

// setupWith is setup for a repository opened with an extension.
func setupWith(t *testing.T, e *Extension) *fixture {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(dir, WithExtension(e))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	f := &fixture{t: t, s: s}
	mk := func(name, role string) *User {
		u, err := s.CreateUser(nil, name, strings.ToUpper(name[:1])+name[1:]+" Example", name+"@example.org", pw, role)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	f.admin, f.alice, f.bob, f.carol, f.vic = mk("admin", RoleAdmin), mk("alice", RoleProgrammer), mk("bob", RoleProgrammer), mk("carol", RoleProgrammer), mk("vic", RoleViewer)
	return f
}

func (f *fixture) note(u *User, text string) {
	f.t.Helper()
	err := f.s.Update(func(t *Tx) error {
		_, err := t.Exec("INSERT INTO notes(user_id, note) VALUES (?, ?) ON CONFLICT(user_id) DO UPDATE SET note = excluded.note", u.ID, text)
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) noteOf(u *User) string {
	var text string
	err := f.s.Reader().QueryRow("SELECT note FROM notes WHERE user_id = ?", u.ID).Scan(&text)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		f.t.Fatal(err)
	}
	return text
}

// rawDB opens the repository's database as another program would.
func rawDB(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+dsnPath(filepath.Join(dir, "willow.db"))+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// TestAccountChangedRunsInTheTransaction: what the extension does when an
// account changes commits with the change and its audit event, by the same
// actor, and fails it when it fails.
func TestAccountChangedRunsInTheTransaction(t *testing.T) {
	n := &notes{}
	f := setupWith(t, n.extension())
	f.note(f.alice, "one")
	keep, _ := f.s.IssueToken(f.alice, "here", webTTL)
	if err := f.s.SetPassword(f.alice, pw, "alice's new passphrase", keep); err != nil {
		t.Fatal(err)
	}
	if f.noteOf(f.alice) != "" {
		t.Fatal("the note survived a password change")
	}
	if got := f.actions("alice"); strings.Join(got[len(got)-2:], " ") != "notes.drop user.password" {
		t.Fatalf("audit after a password change: %v", got)
	}

	f.note(f.alice, "two")
	if err := f.s.ResetPassword(f.admin, "alice", "a reset passphrase"); err != nil {
		t.Fatal(err)
	}
	evs, _ := f.s.Audit(AuditQuery{Target: "alice", Limit: 2})
	if f.noteOf(f.alice) != "" || evs[1].Action != "notes.drop" || evs[1].Username != "admin" || evs[0].Action != "user.password_reset" {
		t.Fatalf("after a reset: note %q, audit %+v", f.noteOf(f.alice), evs)
	}

	f.note(f.bob, "three")
	if err := f.s.SetEmail(f.admin, "bob", "robert@example.org"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetOwnEmail(f.admin, pw, "root@example.org"); err != nil {
		t.Fatal(err)
	}
	f.note(f.carol, "four")
	if err := f.s.SetUserActive(f.admin, "carol", false); err != nil {
		t.Fatal(err)
	}
	// Reactivating changes nothing an extension keeps.
	if err := f.s.SetUserActive(f.admin, "carol", true); err != nil {
		t.Fatal(err)
	}
	want := "alice alice changed, admin alice reset, admin bob email, admin admin email, admin carol deactivated"
	if got := strings.Join(n.told, ", "); got != want {
		t.Fatalf("AccountChanged was told:\n%s\nwant:\n%s", got, want)
	}

	// A hook that fails, fails the change: nothing of it is kept.
	n.fail = errors.New("the extension could not")
	before := len(f.actions("bob"))
	tok, _ := f.s.IssueToken(f.bob, "here", webTTL)
	if err := f.s.ResetPassword(f.admin, "bob", "a reset passphrase"); err != n.fail {
		t.Fatalf("reset with a failing hook: %v", err)
	}
	if err := f.s.SetPassword(f.bob, pw, "bob's new passphrase", tok); err != n.fail {
		t.Fatalf("change with a failing hook: %v", err)
	}
	if err := f.s.SetUserActive(f.admin, "bob", false); err != n.fail {
		t.Fatalf("deactivation with a failing hook: %v", err)
	}
	if err := f.s.SetEmail(f.admin, "bob", "bobby@example.org"); err != n.fail {
		t.Fatalf("email with a failing hook: %v", err)
	}
	if _, err := f.s.Authenticate("robert@example.org", pw, "192.0.2.1"); err != nil {
		t.Fatalf("the password, address or account changed although the hook failed: %v", err)
	}
	if _, err := f.s.UserForToken(tok); err != nil {
		t.Fatal("a session ended although the hook failed")
	}
	if got := f.actions("bob"); len(got) != before+1 || got[len(got)-1] != "token.issue" {
		t.Fatalf("audit records changes that did not happen: %v", got[before:])
	}
	n.fail = nil
	if rep, err := f.s.Verify(nil); err != nil || len(rep.Problems) > 0 {
		t.Fatalf("verify: %v %v", err, rep)
	}
}

// TestRepositoryIsItsExtensions: a repository that an extension has opened
// is marked, and is then opened with that extension or not at all.
func TestRepositoryIsItsExtensions(t *testing.T) {
	n := &notes{}
	dir := t.TempDir()
	s, err := Open(dir, WithExtension(n.extension()))
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	for name, open := range map[string]func() (*Store, error){
		"Open":         func() (*Store, error) { return Open(dir) },
		"OpenExisting": func() (*Store, error) { return OpenExisting(dir, CommandName("willow")) },
		"another extension": func() (*Store, error) {
			return OpenExisting(dir, WithExtension(&Extension{Name: "other", Tables: []string{"notes"}}), CommandName("other"))
		},
	} {
		s, err := open()
		if err == nil {
			s.Close()
			t.Fatalf("%s opened a repository that notes runs", name)
		}
		if !strings.Contains(err.Error(), "run by notes: use 'notes <command>'") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if s, err = OpenExisting(dir, WithExtension(n.extension())); err != nil {
		t.Fatalf("its own extension: %v", err)
	}
	s.Close()

	// Extensions that could not be told apart from Willow are refused.
	for _, bad := range []*Extension{{Name: ""}, {Name: "Notes"}, {Name: "notes", Tables: []string{"users"}}, {Name: "notes", Tables: []string{"my notes"}}} {
		if s, err := Open(t.TempDir(), WithExtension(bad)); err == nil {
			s.Close()
			t.Fatalf("extension %+v accepted", bad)
		}
	}
}

// firstRelease makes dir a repository as the first release left one that a
// server had used for its sign-in: no mark, the tables Willow made then
// for that server, and (when used) a row in one of them.
func firstRelease(t *testing.T, dir string, used bool) {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.CreateUser(nil, "alice", "Alice Example", "alice@example.org", pw, RoleProgrammer)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	db := rawDB(t, dir)
	for _, q := range []string{
		"CREATE TABLE trusted_devices (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL REFERENCES users(id), token_hash TEXT NOT NULL UNIQUE, created_at TEXT NOT NULL, used_at INTEGER NOT NULL)",
		"CREATE TABLE two_factor (user_id INTEGER PRIMARY KEY REFERENCES users(id), secret TEXT NOT NULL)",
		"CREATE TABLE recovery_codes (user_id INTEGER NOT NULL REFERENCES users(id), code_hash TEXT NOT NULL)",
		"CREATE TABLE security_keys (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL)",
		"CREATE TABLE external_accounts (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL)",
		"INSERT INTO meta(key, value) VALUES ('two_factor', '1'), ('security_keys', '1'), ('external_accounts', '1')",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if used {
		if _, err := db.Exec("INSERT INTO trusted_devices (user_id, token_hash, created_at, used_at) VALUES (?, 'h', 'then', 1)", u.ID); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
}

// TestFirstReleaseRepository: the first release had no mark, and made the
// sign-in tables of a server built on Willow in every repository. Where
// they are empty the repository is Willow's; where a server used them, a
// store that does not keep them leaves the repository alone, and writes
// nothing to it.
func TestFirstReleaseRepository(t *testing.T) {
	dir := t.TempDir()
	firstRelease(t, dir, false)
	s, err := OpenExisting(dir)
	if err != nil {
		t.Fatalf("a repository whose sign-in tables were never used: %v", err)
	}
	if err := s.ResetPassword(System, "alice", "a reset passphrase"); err != nil {
		t.Fatal(err)
	}
	s.Close()

	dir = t.TempDir()
	firstRelease(t, dir, true)
	before, _ := os.ReadFile(filepath.Join(dir, "willow.db"))
	if s, err := OpenExisting(dir); err == nil || !strings.Contains(err.Error(), "table trusted_devices") || !strings.Contains(err.Error(), "'willow' does not") {
		if s != nil {
			s.Close()
		}
		t.Fatalf("a repository a server used: %v", err)
	}
	var audit int
	db := rawDB(t, dir)
	db.QueryRow("SELECT COUNT(*) FROM audit").Scan(&audit)
	var marks int
	db.QueryRow("SELECT COUNT(*) FROM meta WHERE key = 'extension'").Scan(&marks)
	db.Close()
	if after, _ := os.ReadFile(filepath.Join(dir, "willow.db")); string(after) != string(before) || marks != 0 {
		t.Fatal("the refused repository was written to")
	}
	// The server that keeps those tables opens it, and it is then marked.
	server := &Extension{Name: "grove", Tables: []string{"trusted_devices", "two_factor", "recovery_codes", "security_keys", "external_accounts"}}
	if s, err = OpenExisting(dir, WithExtension(server)); err != nil {
		t.Fatalf("its server: %v", err)
	}
	s.Close()
	if s, err := OpenExisting(dir); err == nil || !strings.Contains(err.Error(), "run by grove") {
		if s != nil {
			s.Close()
		}
		t.Fatalf("after its server opened it: %v", err)
	}
	// A server that does not keep one of the tables in use is refused too.
	dir = t.TempDir()
	firstRelease(t, dir, true)
	if s, err := OpenExisting(dir, WithExtension(&Extension{Name: "grove", Tables: []string{"two_factor"}})); err == nil {
		s.Close()
		t.Fatal("a server opened a repository with rows in a table it does not keep")
	}
}

// TestLegacyTablesStayRequired: a repository marked as having had the
// two-factor tables, the security keys or the linked accounts is refused
// without them, whoever made them; one from before them is complete.
func TestLegacyTablesStayRequired(t *testing.T) {
	for _, c := range []struct {
		drop, unmark []string
		missing      string
	}{
		{[]string{"two_factor"}, nil, "two_factor"},
		{[]string{"recovery_codes"}, []string{"two_factor"}, "recovery_codes"}, // its pair survives
		{[]string{"two_factor", "recovery_codes"}, nil, "recovery_codes, two_factor"},
		{[]string{"security_keys"}, nil, "security_keys"},
		{[]string{"external_accounts"}, nil, "external_accounts"},
		{[]string{"two_factor", "recovery_codes"}, []string{"two_factor"}, ""},
		{[]string{"security_keys", "external_accounts"}, []string{"security_keys", "external_accounts"}, ""},
		{[]string{"trusted_devices"}, nil, ""}, // never required
	} {
		dir := t.TempDir()
		firstRelease(t, dir, false)
		db := rawDB(t, dir)
		for _, tbl := range c.drop {
			if _, err := db.Exec("DROP TABLE " + tbl); err != nil {
				t.Fatal(err)
			}
		}
		for _, k := range c.unmark {
			db.Exec("DELETE FROM meta WHERE key = ?", k)
		}
		db.Close()
		s, err := OpenExisting(dir)
		if s != nil {
			s.Close()
		}
		switch {
		case c.missing == "" && err != nil:
			t.Errorf("without %v (marks %v removed): %v", c.drop, c.unmark, err)
		case c.missing != "" && (err == nil || !strings.Contains(err.Error(), "missing tables: "+c.missing+")")):
			t.Errorf("without %v: %v", c.drop, err)
		}
	}
}

// TestRepositoryTakenOverWhileOpen: a store that opened a repository before
// a server made it its own changes no account in it afterwards, and neither
// verifies nor copies it.
func TestRepositoryTakenOverWhileOpen(t *testing.T) {
	dir := t.TempDir()
	firstRelease(t, dir, false)
	plain, err := OpenExisting(dir) // as 'willow user set-password', waiting at its prompt
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	admin, err := plain.CreateUser(nil, "admin", "Admin Example", "admin@example.org", pw, RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	alice, _ := plain.UserByName("alice")

	n := &notes{}
	server, err := OpenExisting(dir, WithExtension(n.extension()))
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	tok, err := server.IssueToken(alice, "web", webTTL)
	if err != nil {
		t.Fatal(err)
	}

	refused := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "run by notes") {
			t.Errorf("%s after the repository was taken over: %v", what, err)
		}
	}
	refused("ResetPassword", plain.ResetPassword(System, "alice", "a reset passphrase"))
	refused("SetPassword", plain.SetPassword(alice, pw, "alice's new passphrase", ""))
	refused("SetUserActive", plain.SetUserActive(System, "alice", false))
	refused("SetEmail", plain.SetEmail(System, "alice", "ali@example.org"))
	refused("SetOwnEmail", plain.SetOwnEmail(admin, pw, "root@example.org"))
	_, err = plain.Verify(nil)
	refused("Verify", err)
	out := filepath.Join(t.TempDir(), "copy")
	_, _, err = plain.Backup(out)
	refused("Backup", err)
	if left, _ := os.ReadDir(out); len(left) != 0 {
		t.Errorf("the refused backup left %v", left)
	}
	if u, err := server.Authenticate("alice@example.org", pw, "192.0.2.1"); err != nil || !u.Active {
		t.Fatalf("the account changed: %v", err)
	}
	if _, err := server.UserForToken(tok); err != nil {
		t.Fatal("a refused change ended a session")
	}
	// The server itself goes on as before.
	if err := server.ResetPassword(System, "alice", "a reset passphrase"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := server.Backup(filepath.Join(t.TempDir(), "copy")); err != nil {
		t.Fatal(err)
	}
}

// TestVerifyAsksTheExtension: the extension's check reads the snapshot the
// rest of the verification reads, and its counts and problems are reported.
func TestVerifyAsksTheExtension(t *testing.T) {
	n := &notes{}
	f := setupWith(t, n.extension())
	f.note(f.alice, "one")
	f.note(f.bob, "two")
	rep, err := f.s.Verify(nil)
	if err != nil || len(rep.Problems) > 0 || len(rep.Extension) != 1 || rep.Extension[0] != (Counted{"notes", 2}) {
		t.Fatalf("verify: %+v %v", rep, err)
	}
	db := rawDB(t, f.s.Dir())
	if _, err := db.Exec("PRAGMA foreign_keys = OFF; INSERT INTO notes(user_id, note) VALUES (999, 'whose?')"); err != nil {
		t.Fatal(err)
	}
	rep, err = f.s.Verify(nil)
	if err != nil || len(rep.Problems) != 1 || rep.Problems[0] != "1 notes belong to no user" {
		t.Fatalf("verify: %+v %v", rep, err)
	}
}

// TestUpdateCommitsTogether: an extension's statements, its audit event and
// what it asks of Willow commit together or not at all, and its reads go
// through a connection that cannot write.
func TestUpdateCommitsTogether(t *testing.T) {
	n := &notes{}
	f := setupWith(t, n.extension())
	boom := errors.New("refused after all")
	var tok string
	err := f.s.Update(func(t *Tx) (err error) {
		if _, err := t.Exec("INSERT INTO notes(user_id, note) VALUES (?, 'x')", f.alice.ID); err != nil {
			return err
		}
		if err := t.Audit(f.alice, "notes.write", "alice", map[string]any{}); err != nil {
			return err
		}
		if tok, err = t.IssueToken(f.alice, "web", webTTL, 7); err != nil {
			return err
		}
		return boom
	})
	if err != boom {
		t.Fatal(err)
	}
	if _, err := f.s.UserForToken(tok); err == nil || f.noteOf(f.alice) != "" || contains(f.actions("alice"), "notes.write") || contains(f.actions("alice"), "token.issue") {
		t.Fatal("part of a failed update was kept")
	}
	if _, err := f.s.Reader().Query("DELETE FROM users"); err == nil {
		t.Fatal("the read-only connection wrote")
	}
	if us, _ := f.s.Users(); len(us) != 5 {
		t.Fatalf("%d users", len(us))
	}
	if u, err := f.s.Reader().Query("SELECT 1"); err != nil {
		t.Fatal(err)
	} else {
		u.Close()
	}
	err = f.s.Update(func(t *Tx) error {
		u, err := t.User(f.alice.ID)
		if err != nil || u.Username != "alice" || !u.Active {
			f.t.Errorf("Tx.User = %+v, %v", u, err)
		}
		if _, err := t.User(999); code(err) != "not_found" {
			f.t.Errorf("Tx.User of nobody: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestTokensOfAnOrigin: a server ends together the sessions that came
// through one of its account links, and the browser sessions of a user who
// has just turned a second factor on, leaving wlw's.
func TestTokensOfAnOrigin(t *testing.T) {
	f := setup(t)
	issue := func(u *User, origin int64) string {
		t.Helper()
		var tok string
		err := f.s.Update(func(t *Tx) (err error) {
			tok, err = t.IssueToken(u, "web", webTTL, origin)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	alive := func(tok string) bool { _, err := f.s.UserForToken(tok); return err == nil }
	plain, linked, linked2, other := issue(f.alice, 0), issue(f.alice, 7), issue(f.alice, 7), issue(f.bob, 8)
	key := newSigner(t)
	f.s.AddSSHKey(f.alice, f.alice, "Laptop", pubLine(key))
	u, k, err := f.sshLogin(key, "h", "h")
	if err != nil {
		t.Fatal(err)
	}
	wlw, _, _ := f.s.IssueKeyToken(u, k, "wlw@laptop")

	var ended int64
	if err := f.s.Update(func(t *Tx) (err error) { ended, err = t.RevokeTokensFrom(7); return err }); err != nil || ended != 2 {
		t.Fatalf("RevokeTokensFrom: %d, %v", ended, err)
	}
	if alive(linked) || alive(linked2) || !alive(plain) || !alive(other) || !alive(wlw) {
		t.Fatal("RevokeTokensFrom ended the wrong sessions")
	}
	if err := f.s.Update(func(t *Tx) error { _, err := t.RevokeTokensFrom(0); return err }); err == nil {
		t.Fatal("RevokeTokensFrom(0) would end every session that came through no link")
	}
	if !alive(plain) {
		t.Fatal("RevokeTokensFrom(0) ended sessions")
	}
	keep := issue(f.alice, 0)
	if err := f.s.Update(func(t *Tx) error { return t.RevokeIssuedTokens(f.alice, keep) }); err != nil {
		t.Fatal(err)
	}
	if alive(plain) || !alive(keep) || !alive(wlw) || !alive(other) {
		t.Fatal("RevokeIssuedTokens ended the wrong sessions")
	}

	// No token for a user deactivated, or whose password changed, since.
	bound, _, err := f.s.AuthenticateWith("bob", pw, "192.0.2.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.s.SetUserActive(f.admin, "carol", false)
	if err := f.s.Update(func(t *Tx) error { _, err := t.IssueToken(f.carol, "web", webTTL, 0); return err }); err != ErrSignInExpired {
		t.Fatalf("a token for a deactivated user: %v", err)
	}
	if err := f.s.ResetPassword(f.admin, "bob", "a reset passphrase"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Update(func(t *Tx) error { _, err := t.IssueToken(bound, "web", webTTL, 0); return err }); err != ErrSignInExpired {
		t.Fatalf("a token for the replaced password: %v", err)
	}
	if err := f.s.Update(func(t *Tx) error { return t.StillSignedIn(bound) }); err != ErrSignInExpired {
		t.Fatalf("StillSignedIn with the replaced password: %v", err)
	}
	if err := f.s.Update(func(t *Tx) error { return t.StillSignedIn(f.bob) }); err != nil {
		t.Fatalf("StillSignedIn of a user bound to no password: %v", err)
	}
}

// TestScrub: a scrubbing transaction is a transaction like any other, and
// the log can be emptied after it.
func TestScrub(t *testing.T) {
	n := &notes{}
	f := setupWith(t, n.extension())
	f.note(f.alice, "a value that must not stay readable")
	boom := errors.New("stop")
	err := f.s.Scrub(func(t *Tx) error {
		t.Exec("UPDATE notes SET note = 'sealed'")
		return boom
	})
	if err != boom || f.noteOf(f.alice) != "a value that must not stay readable" {
		t.Fatalf("a failed scrub: %v, note %q", err, f.noteOf(f.alice))
	}
	if err := f.s.Scrub(func(t *Tx) error { _, err := t.Exec("UPDATE notes SET note = 'sealed'"); return err }); err != nil {
		t.Fatal(err)
	}
	// The reader's connection would hold the log open.
	deadline := time.Now().Add(10 * time.Second)
	for {
		done, err := f.s.TruncateWAL()
		if err != nil {
			t.Fatal(err)
		}
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the log was never emptied")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st, err := os.Stat(filepath.Join(f.s.Dir(), "willow.db-wal")); err != nil || st.Size() != 0 {
		t.Fatalf("the log after TruncateWAL: %v, %v", st, err)
	}
	for _, name := range []string{"willow.db", "willow.db-wal"} {
		if b, _ := os.ReadFile(filepath.Join(f.s.Dir(), name)); strings.Contains(string(b), "must not stay readable") {
			t.Fatalf("%s still holds the value", name)
		}
	}
	if f.noteOf(f.alice) != "sealed" {
		t.Fatal(f.noteOf(f.alice))
	}
	// Later writes are ordinary ones again.
	f.note(f.bob, "plain")
}

// TestOpenToVerify: someone with Willow and not the server that runs a
// repository can still verify what is Willow's in it. Nothing is written,
// and the report says what was not checked.
func TestOpenToVerify(t *testing.T) {
	// A repository the first release left, which a server had used.
	dir := t.TempDir()
	firstRelease(t, dir, true)
	before, _ := os.ReadFile(filepath.Join(dir, "willow.db"))
	s, err := OpenToVerify(dir)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := s.Verify(nil)
	if err != nil || len(rep.Problems) != 0 || rep.Audit == 0 {
		t.Fatalf("verify: %v, %+v", err, rep)
	}
	if !strings.Contains(rep.NotChecked, "table trusted_devices") {
		t.Fatalf("not checked: %q", rep.NotChecked)
	}
	// Every change is refused.
	if err := s.ResetPassword(System, "alice", "a reset passphrase"); !errors.Is(err, errReadOnly) {
		t.Fatalf("a password reset: %v", err)
	}
	if err := s.Update(func(t *Tx) error { return nil }); !errors.Is(err, errReadOnly) {
		t.Fatalf("Update: %v", err)
	}
	if err := s.Scrub(func(t *Tx) error { return nil }); !errors.Is(err, errReadOnly) {
		t.Fatalf("Scrub: %v", err)
	}
	if _, err := s.TruncateWAL(); !errors.Is(err, errReadOnly) {
		t.Fatalf("TruncateWAL: %v", err)
	}
	if _, _, err := s.Backup(filepath.Join(t.TempDir(), "copy")); !errors.Is(err, errReadOnly) {
		t.Fatalf("Backup: %v", err)
	}
	alice, err := s.UserByName("alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutBlobFrom(alice, core.HashBytes([]byte("x")), unread{t}); !errors.Is(err, errReadOnly) {
		t.Fatalf("an upload: %v", err)
	}
	if _, err := s.Blobs.Put([]byte("an object")); !errors.Is(err, blob.ErrReadOnly) {
		t.Fatalf("an object stored: %v", err)
	}
	if err := s.Blobs.PutVerified(core.HashBytes([]byte("an object")), []byte("an object")); !errors.Is(err, blob.ErrReadOnly) {
		t.Fatalf("an object stored: %v", err)
	}
	if s.Blobs.Has(core.HashBytes([]byte("an object"))) {
		t.Fatal("the object is there")
	}
	s.Close()
	if after, _ := os.ReadFile(filepath.Join(dir, "willow.db")); string(after) != string(before) {
		t.Fatal("the repository was written to")
	}

	// One its server has marked: the report names the server, and a
	// damaged audit event is still found.
	server := &Extension{Name: "grove", Tables: []string{"trusted_devices", "two_factor", "recovery_codes", "security_keys", "external_accounts"},
		Verify: func(q Querier, r *VerifyReport) error { r.Count("rows", 1); return nil }}
	if s, err = OpenExisting(dir, WithExtension(server)); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := OpenExisting(dir); !errors.Is(err, ErrOtherServer) {
		t.Fatalf("opened without its server: %v", err)
	}
	if s, err = OpenToVerify(dir); err != nil {
		t.Fatal(err)
	}
	if rep, err = s.Verify(nil); err != nil || len(rep.Problems) != 0 || len(rep.Extension) != 0 ||
		rep.NotChecked != "what grove keeps in this repository ('grove verify' checks it)" {
		t.Fatalf("verify of grove's repository: %v, %+v", err, rep)
	}
	s.Close()
	db := rawDB(t, dir)
	if _, err := db.Exec("UPDATE audit SET username = 'mallory' WHERE seq = 1"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if s, err = OpenToVerify(dir); err != nil {
		t.Fatal(err)
	}
	if rep, err = s.Verify(nil); err != nil || len(rep.Problems) == 0 {
		t.Fatalf("verify of a damaged audit trail: %v, %+v", err, rep)
	}
	s.Close()

	// A repository that is Willow's own has nothing left unchecked, and
	// the server itself does not open its repository this way.
	dir = t.TempDir()
	firstRelease(t, dir, false)
	if s, err = OpenToVerify(dir); err != nil {
		t.Fatal(err)
	}
	if rep, err = s.Verify(nil); err != nil || len(rep.Problems) != 0 || rep.NotChecked != "" {
		t.Fatalf("verify of Willow's own repository: %v, %+v", err, rep)
	}
	s.Close()
	if s, err := OpenToVerify(dir, WithExtension(server)); err == nil {
		s.Close()
		t.Fatal("opened to verify with an extension")
	}
	if _, err := OpenToVerify(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Fatal("opened a repository that does not exist")
	}
}

// TestExtensionTablesStayRequired: a repository that has lost a table its
// extension kept in it is incomplete, and is not opened with the table made
// again, empty. A table the extension keeps from a later version on is
// made, and required from then on.
func TestExtensionTablesStayRequired(t *testing.T) {
	n := &notes{}
	dir := t.TempDir()
	s, err := Open(dir, WithExtension(n.extension()))
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	later := n.extension()
	later.Tables = []string{"notes", "more_notes"}
	init := later.Init
	later.Init = func(t *Tx) error {
		if _, err := t.Exec("CREATE TABLE IF NOT EXISTS more_notes (note TEXT NOT NULL)"); err != nil {
			return err
		}
		return init(t)
	}
	if s, err = OpenExisting(dir, WithExtension(later)); err != nil {
		t.Fatalf("a later version with one more table: %v", err)
	}
	s.Close()
	// The earlier version, run on the repository again, does not make it
	// forget the table made since.
	if s, err = OpenExisting(dir, WithExtension(n.extension())); err != nil {
		t.Fatalf("the earlier version again: %v", err)
	}
	s.Close()
	for _, lost := range []string{"more_notes", "notes"} {
		for name, open := range map[string]func(string, ...Option) (*Store, error){"Open": Open, "OpenExisting": OpenExisting} {
			for version, e := range map[string]*Extension{"the later version": later, "the earlier version": n.extension()} {
				// Each in a copy of the repository that has lost this
				// table alone.
				// The copy is made by the earlier version, the last to
				// have opened the repository: what it recorded is what
				// the copy holds.
				copyDir := filepath.Join(t.TempDir(), "copy")
				if s, err = OpenExisting(dir, WithExtension(n.extension())); err != nil {
					t.Fatal(err)
				}
				_, _, err := s.Backup(copyDir)
				s.Close()
				if err != nil {
					t.Fatal(err)
				}
				db := rawDB(t, copyDir)
				if _, err := db.Exec("DROP TABLE " + lost); err != nil {
					t.Fatal(err)
				}
				db.Close()
				s, err := open(copyDir, WithExtension(e))
				if err == nil {
					s.Close()
					t.Fatalf("%s, %s, opened a repository without its table %s", name, version, lost)
				}
				if !strings.Contains(err.Error(), "incomplete Willow repository (missing tables: "+lost+")") {
					t.Fatalf("%s, %s, without %s: %v", name, version, lost, err)
				}
				var made int
				db = rawDB(t, copyDir)
				db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE name = ?", lost).Scan(&made)
				db.Close()
				if made != 0 {
					t.Fatalf("%s, %s: the lost table %s was made again", name, version, lost)
				}
			}
		}
	}
}

// unread is an upload that must not be read.
type unread struct{ t *testing.T }

func (u unread) Read([]byte) (int, error) {
	u.t.Fatal("the upload was read")
	return 0, io.EOF
}

// TestExtensionWritesOnlyInItsRepository: what an extension writes while it
// opens a repository, before the repository is marked as its own, is
// refused once another server has taken the repository: the one that lost
// leaves no row behind to lock the other out.
func TestExtensionWritesOnlyInItsRepository(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	other := &Extension{Name: "other", Tables: []string{"others"}, Init: func(t *Tx) error {
		_, err := t.Exec("CREATE TABLE IF NOT EXISTS others (n INTEGER)")
		return err
	}}
	n := &notes{}
	e := n.extension()
	init := e.Init
	e.Init = func(t *Tx) error {
		if _, err := t.Exec("CREATE TABLE IF NOT EXISTS started (n INTEGER)"); err != nil {
			return err
		}
		return init(t)
	}
	e.Tables = []string{"notes", "started"}
	var wrote error
	e.Open = func(s *Store) error {
		// The other server opens the repository, and marks it, while this
		// one is still starting.
		o, err := OpenExisting(dir, WithExtension(other))
		if err != nil {
			t.Fatalf("the other server: %v", err)
		}
		o.Close()
		wrote = s.Update(func(t *Tx) error {
			_, err := t.Exec("INSERT INTO started VALUES (1)")
			return err
		})
		if err := s.Scrub(func(t *Tx) error {
			_, err := t.Exec("INSERT INTO started VALUES (2)")
			return err
		}); !errors.Is(err, ErrOtherServer) {
			t.Fatalf("Scrub in a repository another server took: %v", err)
		}
		return wrote
	}
	if s, err := OpenExisting(dir, WithExtension(e)); !errors.Is(err, ErrOtherServer) || !errors.Is(wrote, ErrOtherServer) {
		if s != nil {
			s.Close()
		}
		t.Fatalf("the server that lost: %v (its write: %v)", err, wrote)
	}
	if s, err = OpenExisting(dir, WithExtension(other)); err != nil {
		t.Fatalf("the server that took the repository, opening it again: %v", err)
	}
	s.Close()
}

// TestUnreadableRepositoryIsNotCalledSomethingElse: a database that cannot
// be read is reported as that, not as a file that is no repository.
func TestUnreadableRepositoryIsNotCalledSomethingElse(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs a file its owner cannot read")
	}
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	p := filepath.Join(dir, "willow.db")
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(p, 0o600)
	for name, open := range map[string]func(string, ...Option) (*Store, error){"OpenExisting": OpenExisting, "OpenToVerify": OpenToVerify} {
		s, err := open(dir)
		if err == nil {
			s.Close()
			t.Fatalf("%s opened a database it cannot read", name)
		}
		if strings.Contains(err.Error(), "is not a Willow repository") || !strings.Contains(err.Error(), "read "+p) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// TestExtensionThatCannotOpenLeavesNoMark: a server that could not start on
// a repository has not taken it over, and Willow goes on running it.
func TestExtensionThatCannotOpenLeavesNoMark(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateUser(nil, "alice", "Alice Example", "alice@example.org", pw, RoleProgrammer); err != nil {
		t.Fatal(err)
	}
	s.Close()
	n := &notes{}
	e := n.extension()
	e.Open = func(*Store) error { return errors.New("no key") }
	if s, err := OpenExisting(dir, WithExtension(e)); err == nil || err.Error() != "no key" {
		if s != nil {
			s.Close()
		}
		t.Fatalf("an extension that cannot open: %v", err)
	}
	if s, err = OpenExisting(dir); err != nil {
		t.Fatalf("willow, after a server failed to start on its repository: %v", err)
	}
	if err := s.ResetPassword(System, "alice", "a reset passphrase"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	// Once it opens, the repository is its own.
	e.Open = func(s *Store) error { return s.Update(func(t *Tx) error { return nil }) }
	if s, err = OpenExisting(dir, WithExtension(e)); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := OpenExisting(dir); !errors.Is(err, ErrOtherServer) {
		t.Fatalf("willow, after the server started: %v", err)
	}
}

// TestRefusedRepositoryIsNotWritten: a backup's database is not yet in the
// mode a running repository's is, and opening it to write would change the
// file. A store that may not use it leaves every byte as it was.
func TestRefusedRepositoryIsNotWritten(t *testing.T) {
	n := &notes{}
	f := setupWith(t, n.extension())
	f.note(f.alice, "a note")
	copyDir := filepath.Join(t.TempDir(), "copy")
	if _, _, err := f.s.Backup(copyDir); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(copyDir, "willow.db"))
	for name, open := range map[string]func(string, ...Option) (*Store, error){"Open": Open, "OpenExisting": OpenExisting} {
		if s, err := open(copyDir); !errors.Is(err, ErrOtherServer) {
			if s != nil {
				s.Close()
			}
			t.Fatalf("%s of another server's backup: %v", name, err)
		}
	}
	after, _ := os.ReadFile(filepath.Join(copyDir, "willow.db"))
	if string(after) != string(before) {
		t.Fatal("the refused backup was written to")
	}
	for _, f := range []string{"willow.db-wal", "willow.db-shm"} {
		if _, err := os.Stat(filepath.Join(copyDir, f)); err == nil {
			t.Fatalf("the refused backup gained %s", f)
		}
	}

	// A table whose name only looks like one of SQLite's own is another
	// server's all the same.
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	db := rawDB(t, dir)
	for _, q := range []string{"CREATE TABLE sqliteextra (n INTEGER)", "INSERT INTO sqliteextra VALUES (1)"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	if s, err := OpenExisting(dir); !errors.Is(err, ErrOtherServer) || !strings.Contains(err.Error(), "table sqliteextra") {
		if s != nil {
			s.Close()
		}
		t.Fatalf("a repository with rows in sqliteextra: %v", err)
	}
}

// TestBackupDoesNotReplaceABackup: a backup that found its directory empty,
// and then waited while another was written there, or while a repository
// was made there, leaves what it finds alone.
func TestBackupDoesNotReplaceABackup(t *testing.T) {
	f := setup(t)
	dir := filepath.Join(t.TempDir(), "copy")
	if _, _, err := f.s.Backup(dir); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, "willow.db"))
	if _, err := f.s.CreateUser(nil, "dave", "Dave Example", "dave@example.org", pw, RoleProgrammer); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.backupTo(dir); err == nil || !strings.Contains(err.Error(), "is not empty") {
		t.Fatalf("a second backup into the directory: %v", err)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "willow.db")); string(after) != string(before) {
		t.Fatal("the first backup was replaced")
	}
	if _, err := os.Stat(filepath.Join(dir, "willow.db.part")); err == nil {
		t.Fatal("the refused backup left its part behind")
	}

	// A repository being made there (init claims the name, as a backup
	// does, before it asks for a password) is left to its maker.
	dir = filepath.Join(t.TempDir(), "claimed")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "willow.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.backupTo(dir); err == nil || !strings.Contains(err.Error(), "is not empty") {
		t.Fatalf("a backup where a repository is being made: %v", err)
	}
	if st, err := os.Stat(filepath.Join(dir, "willow.db")); err != nil || st.Size() != 0 {
		t.Fatalf("the other command's claim: %v", err)
	}

	// What an unfinished backup left is not tidied by the next, which
	// takes nothing there for its own.
	dir = filepath.Join(t.TempDir(), "unfinished")
	if err := os.MkdirAll(filepath.Join(dir, "objects"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "willow.db.part"), []byte("part of a copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.backupTo(dir); err == nil || !strings.Contains(err.Error(), "is not empty") {
		t.Fatalf("a backup where one was left unfinished: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "willow.db.part")); string(b) != "part of a copy" {
		t.Fatal("the unfinished backup's part was removed")
	}
	if _, err := os.Stat(filepath.Join(dir, "willow.db")); err == nil {
		t.Fatal("the refused backup left its claim behind")
	}

	// A backup's claim, while the backup is being written, is no repository
	// and no place to make one: nothing opens it, and it is left as it is.
	dir = filepath.Join(t.TempDir(), "held")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	held := filepath.Join(dir, "willow.db")
	if err := os.WriteFile(held, []byte(backupClaim), 0o600); err != nil {
		t.Fatal(err)
	}
	ext := &Extension{Name: "grove", Tables: []string{"grove_notes"}, Init: func(t *Tx) error {
		_, err := t.Exec("CREATE TABLE IF NOT EXISTS grove_notes (note TEXT NOT NULL)")
		return err
	}}
	for name, open := range map[string]func() (*Store, error){
		"Open":                  func() (*Store, error) { return Open(dir) },
		"Open, by an extension": func() (*Store, error) { return Open(dir, WithExtension(ext)) },
		"OpenExisting":          func() (*Store, error) { return OpenExisting(dir) },
		"OpenToVerify":          func() (*Store, error) { return OpenToVerify(dir) },
	} {
		s, err := open()
		if err == nil {
			s.Close()
			t.Fatalf("%s opened a backup's claim", name)
		}
		if errors.Is(err, ErrOtherServer) {
			t.Fatalf("%s took a backup's claim for another server's repository: %v", name, err)
		}
		if b, _ := os.ReadFile(held); string(b) != backupClaim {
			t.Fatalf("%s wrote to a backup's claim", name)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			t.Fatalf("%s left something beside a backup's claim: %v", name, entries)
		}
	}
	if _, _, err := f.s.backupTo(dir); err == nil || !strings.Contains(err.Error(), "is not empty") {
		t.Fatalf("a backup where another is being written: %v", err)
	}
	if b, _ := os.ReadFile(held); string(b) != backupClaim {
		t.Fatal("the other backup's claim was replaced")
	}

	// The finished backup is a repository.
	src := setup(t)
	alice, _ := src.s.UserByName("alice")
	if _, err := src.s.PutContent(alice, []byte("an object")); err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(t.TempDir(), "whole")
	if _, _, err := src.s.Backup(dir); err != nil {
		t.Fatal(err)
	}
	if s, err := OpenExisting(dir); err != nil {
		t.Fatalf("the finished backup: %v", err)
	} else {
		s.Close()
	}
}

// TestAccountChangedSeesTheNewAddress: the extension is told of the user as
// they are after the change, and the audit event keeps the old address.
func TestAccountChangedSeesTheNewAddress(t *testing.T) {
	n := &notes{}
	e := n.extension()
	var told string
	e.AccountChanged = func(t *Tx, by, u *User, what AccountChange) error {
		if what == EmailSet {
			told = u.Email
		}
		return nil
	}
	f := setupWith(t, e)
	if err := f.s.SetEmail(f.admin, "alice", "alice.new@example.org"); err != nil {
		t.Fatal(err)
	}
	if told != "alice.new@example.org" {
		t.Fatalf("the extension was told of %q", told)
	}
	var detail string
	if err := f.s.db.QueryRow("SELECT detail FROM audit WHERE action = 'user.email' AND target = 'alice'").Scan(&detail); err != nil ||
		!strings.Contains(detail, `"from":"alice@example.org"`) || !strings.Contains(detail, `"to":"alice.new@example.org"`) {
		t.Fatalf("audit: %v %s", err, detail)
	}
}
