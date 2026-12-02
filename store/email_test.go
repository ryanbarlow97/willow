package store

import (
	"strings"
	"testing"
)

// Email addresses match ignoring case in any script, not just ASCII:
// sign-in, uniqueness, email changes and the unknown-name throttle all agree.
func TestNonASCIIEmailCase(t *testing.T) {
	f := setup(t)
	elodie, err := f.s.CreateUser(nil, "elodie", "Élodie Exemple", "élodie@exemple.fr", pw, RoleProgrammer)
	if err != nil {
		t.Fatal(err)
	}
	if u, err := f.s.Authenticate("ÉLODIE@EXEMPLE.FR", pw, "192.0.2.1"); err != nil || u.Username != "elodie" {
		t.Fatalf("sign-in in another case: %v", err)
	}
	// NFD spelling of the same address (E + combining acute).
	if u, err := f.s.Authenticate("E\u0301lodie@exemple.fr", pw, "192.0.2.1"); err != nil || u.Username != "elodie" {
		t.Fatalf("sign-in in another normalisation form: %v", err)
	}
	if _, err := f.s.CreateUser(nil, "elodie2", "É Two", "ÉLODIE@exemple.fr", pw, RoleProgrammer); err == nil {
		t.Fatal("case-variant duplicate accepted")
	}
	if _, err := f.s.CheckNewEmail(f.bob, "Élodie@Exemple.fr"); err == nil {
		t.Fatal("email change took another user's address in another case")
	}
	if _, err := f.s.CheckNewEmail(elodie, "ÉLODIE@exemple.fr"); err == nil {
		t.Fatal("changing to your own address in another case accepted")
	}
	if err := f.s.SetEmail(f.admin, "bob", "ÉLODIE@exemple.fr"); err == nil {
		t.Fatal("admin set-email took another user's address in another case")
	}

	// Internationalised domains: Unicode and A-label spellings, any case.
	if _, err := f.s.CreateUser(nil, "jorg", "Jörg", "jörg@bücher.de", pw, RoleProgrammer); err != nil {
		t.Fatal(err)
	}
	for _, login := range []string{"JÖRG@BÜCHER.DE", "jörg@xn--bcher-kva.de", "JÖRG@XN--BCHER-KVA.DE"} {
		if u, err := f.s.Authenticate(login, pw, "192.0.2.1"); err != nil || u.Username != "jorg" {
			t.Fatalf("sign-in as %s: %v", login, err)
		}
	}
	if _, err := f.s.CreateUser(nil, "jorg2", "J Two", "Jörg@XN--BCHER-KVA.de", pw, RoleProgrammer); err == nil {
		t.Fatal("A-label duplicate accepted")
	}

	// An address confirmed later is checked as it is matched, against the
	// accounts there are by then.
	if _, err := f.s.CheckNewEmail(f.carol, "zoë@example.org"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.CreateUser(nil, "zoe", "Zoë", "ZOË@example.org", pw, RoleProgrammer); err != nil {
		t.Fatal(err)
	}
	err = f.s.Update(func(t *Tx) error {
		if err := t.EmailAvailable(f.carol, "zoë@example.org"); err == nil {
			f.t.Error("an address another account now has in another case is available")
		}
		return t.SetEmail(f.carol, "zoë@example.org")
	})
	if err == nil {
		t.Fatal("confirmed an address another account now has in another case")
	}
}

// A repository from before email keys: its users table has no email_key
// column and a unique index that folds ASCII only, so it can hold addresses
// that differ only in non-ASCII case. Opening it adds the keys; the oldest
// account keeps a shared address and the others lose it, audited and
// reported, and nothing is merged.
func TestUpgradeAddsEmailKeys(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range [][2]string{{"elodie", "élodie@exemple.fr"}, {"elodie2", "other@exemple.fr"}, {"jorg", "jörg@bücher.de"}, {"jorg2", "x@y.de"}} {
		if _, err := s.CreateUser(nil, u[0], "Someone", u[1], pw, RoleProgrammer); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		"DROP INDEX users_email_key",
		"ALTER TABLE users DROP COLUMN email_key",
		"UPDATE users SET email = 'ÉLODIE@exemple.fr' WHERE username = 'elodie2'",
		"UPDATE users SET email = 'JÖRG@xn--bcher-kva.de' WHERE username = 'jorg2'",
		"CREATE UNIQUE INDEX users_email ON users(email COLLATE NOCASE) WHERE email != ''",
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	s.Close()
	if s, err = OpenExisting(dir); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	defer s.Close()
	for login, want := range map[string]string{"ÉLODIE@EXEMPLE.FR": "elodie", "jörg@XN--BCHER-KVA.DE": "jorg"} {
		if u, err := s.Authenticate(login, pw, "192.0.2.1"); err != nil || u.Username != want {
			t.Fatalf("%s: oldest account keeps the address: %v", login, err)
		}
	}
	for _, name := range []string{"elodie2", "jorg2"} {
		if u, _ := s.UserByName(name); u.Email != "" {
			t.Fatalf("%s kept a duplicate: %q", name, u.Email)
		}
		evs, err := s.Audit(AuditQuery{Target: name})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, e := range evs {
			found = found || e.Action == "user.email" && strings.Contains(string(e.Detail), "unique ignoring case")
		}
		if !found {
			t.Fatalf("%s: dropped address not audited: %+v", name, evs)
		}
	}
	var idx int
	s.db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'users_email'").Scan(&idx)
	if idx != 0 {
		t.Fatal("ASCII-only index kept")
	}
	if _, err := s.CreateUser(nil, "elodie3", "E", "Élodie@exemple.fr", pw, RoleProgrammer); err == nil {
		t.Fatal("duplicate accepted after upgrade")
	}
	if rep, err := s.Verify(nil); err != nil || len(rep.Problems) > 0 {
		t.Fatalf("verify after upgrade: %v %v", err, rep.Problems)
	}
}

func TestEmailKey(t *testing.T) {
	for _, c := range [][2]string{
		{"ÉLODIE@EXEMPLE.FR", "élodie@exemple.fr"},
		{"E\u0301lodie@exemple.fr", "élodie@exemple.fr"},
		{"Jörg@Bücher.DE", "jörg@xn--bcher-kva.de"},
		{"jörg@XN--BCHER-KVA.DE", "jörg@xn--bcher-kva.de"},
		{"ΣΊΣΥΦΟΣ@example.org", "σίσυφοσ@example.org"},
		{" Alice@Example.org ", "alice@example.org"},
	} {
		if got := emailKey(c[0]); got != c[1] {
			t.Errorf("emailKey(%q) = %q, want %q", c[0], got, c[1])
		}
	}
	if emailKey("a@b.org") == emailKey("b@a.org") {
		t.Error("different addresses share a key")
	}
}

// A repository from before email keys in which no account has an address
// still gets the column and opens.
func TestUpgradeWithoutEmails(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.CreateUser(nil, "pat", "Pat", "pat@example.org", pw, RoleProgrammer)
	for _, q := range []string{"UPDATE users SET email = ''", "DROP INDEX users_email_key", "ALTER TABLE users DROP COLUMN email_key"} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	s.Close()
	if s, err = OpenExisting(dir); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	defer s.Close()
	if err := s.SetEmail(System, "pat", "pat@example.org"); err != nil {
		t.Fatal(err)
	}
	if u, err := s.Authenticate("PAT@example.org", pw, "192.0.2.1"); err != nil || u.Username != "pat" {
		t.Fatalf("sign-in after upgrade: %v", err)
	}
}
