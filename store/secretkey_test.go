package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// signInWithCode completes a password and TOTP sign-in for u with the code
// for the time step after last_step, so it is never a replay.
func signInWithCode(t *testing.T, s *Store, u *User, secret string) error {
	t.Helper()
	var last uint64
	s.db.QueryRow("SELECT last_step FROM two_factor WHERE user_id = ?", u.ID).Scan(&last)
	step := totpStep(time.Now())
	if last >= step {
		step = last + 1
	}
	key, err := b32.DecodeString(secret)
	if err != nil {
		t.Fatal(err)
	}
	tk, err := s.BeginSecondFactor(u)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.CompleteSecondFactor(tk, Factor{Code: hotp(key, step, totpDigits)}, "192.0.2.1")
	return err
}

func auditCount(s *Store, action string) int {
	var n int
	s.db.QueryRow("SELECT COUNT(*) FROM audit WHERE action = ?", action).Scan(&n)
	return n
}

func storedSecret(t *testing.T, s *Store, u *User) string {
	t.Helper()
	var v string
	if err := s.db.QueryRow("SELECT secret FROM two_factor WHERE user_id = ?", u.ID).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestTwoFactorSecretsEncrypted(t *testing.T) {
	f := setup(t)
	secret, _ := f.enable2FA(f.alice)
	v := storedSecret(t, f.s, f.alice)
	if !strings.HasPrefix(v, sealedPrefix) || strings.Contains(v, secret) {
		t.Fatalf("secret stored as %q", v)
	}
	st, err := os.Stat(filepath.Join(f.s.dir, SecretKeyName))
	if err != nil {
		t.Fatal(err)
	}
	// Windows has no file modes: the folder's access list protects the key.
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode %v", st.Mode())
	}
	db, _ := os.ReadFile(filepath.Join(f.s.dir, "willow.db"))
	if strings.Contains(string(db), secret) {
		t.Fatal("the database file holds the secret in clear")
	}
	if err := signInWithCode(t, f.s, f.alice, secret); err != nil {
		t.Fatalf("sign-in: %v", err)
	}

	// A set-up waiting for confirmation is sealed too, and shown in clear.
	pending, err := f.s.BeginTwoFactor(f.bob)
	if err != nil {
		t.Fatal(err)
	}
	if v := storedSecret(t, f.s, f.bob); !strings.HasPrefix(v, sealedPrefix) {
		t.Fatalf("pending secret stored as %q", v)
	}
	if st, _ := f.s.TwoFactorStatus(f.bob); st.Pending != pending {
		t.Fatalf("pending %q, want %q", st.Pending, pending)
	}

	// Each secret is bound to its user: moved to another row it does not open,
	// and the sign-in fails rather than skipping the second factor.
	f.enable2FA(f.carol)
	f.s.db.Exec("UPDATE two_factor SET secret = ? WHERE user_id = ?", v, f.carol.ID)
	if err := signInWithCode(t, f.s, f.carol, secret); err == nil {
		t.Fatal("alice's sealed secret worked for carol")
	}
	if on, _ := f.s.SecondFactorRequired(f.carol); !on {
		t.Fatal("two-factor turned off by an unreadable secret")
	}
	rep, err := f.s.Verify(nil)
	if err != nil {
		t.Fatal(err)
	}
	if rep.TwoFactor != 3 || len(rep.Problems) != 1 || !strings.Contains(rep.Problems[0], "carol") || !strings.Contains(rep.Problems[0], "does not decrypt") {
		t.Fatalf("verify: %d secrets, %v", rep.TwoFactor, rep.Problems)
	}
	f.s.db.Exec("UPDATE two_factor SET secret = 'JBSWY3DPEHPK3PXP' WHERE user_id = ?", f.carol.ID)
	if rep, _ := f.s.Verify(nil); len(rep.Problems) != 1 || !strings.Contains(rep.Problems[0], "not encrypted") {
		t.Fatalf("verify of a plain-text secret: %v", rep.Problems)
	}
}

// pr8Repository makes a repository as Grove from PR #8 left it: two-factor
// secrets in plain text, no secret key and no record of one. alice has
// two-factor on and bob has a set-up waiting for confirmation.
func pr8Repository(t *testing.T) (dir, aliceSecret, bobSecret string) {
	t.Helper()
	dir = t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	alice, _ := s.CreateUser(nil, "alice", "Alice Example", "alice@example.org", pw, RoleProgrammer)
	bob, _ := s.CreateUser(nil, "bob", "Bob Example", "bob@example.org", pw, RoleProgrammer)
	aliceSecret, bobSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", "MFRGGZDFMZTWQ2LKNNWG23TPOBYXE43U"
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{"DELETE FROM meta WHERE key = 'secret_key_id'", nil},
		{"INSERT INTO two_factor(user_id, secret, enabled_at, last_step, created_at) VALUES (?, ?, '2026-11-01T00:00:00Z', 0, '2026-11-01T00:00:00Z')", []any{alice.ID, aliceSecret}},
		{"INSERT INTO two_factor(user_id, secret, created_at) VALUES (?, ?, '2026-11-01T00:00:00Z')", []any{bob.ID, bobSecret}},
	} {
		if _, err := s.db.Exec(q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	if err := os.Remove(filepath.Join(dir, SecretKeyName)); err != nil {
		t.Fatal(err)
	}
	return dir, aliceSecret, bobSecret
}

// TestUpgradeEncryptsPlainSecrets opens a repository from PR #8, whose
// secrets are in plain text: they are sealed under a new key and keep working.
func TestUpgradeEncryptsPlainSecrets(t *testing.T) {
	dir, aliceSecret, bobSecret := pr8Repository(t)
	s, err := OpenExisting(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := os.Stat(filepath.Join(dir, SecretKeyName)); err != nil {
		t.Fatalf("no key made: %v", err)
	}
	for _, f := range []string{"willow.db", "willow.db-wal"} {
		b, _ := os.ReadFile(filepath.Join(dir, f))
		if strings.Contains(string(b), aliceSecret) || strings.Contains(string(b), bobSecret) {
			t.Fatalf("%s still holds a plain-text secret", f)
		}
	}
	alice, _ := s.UserByName("alice")
	bob, _ := s.UserByName("bob")
	for _, u := range []*User{alice, bob} {
		if v := storedSecret(t, s, u); !isSealed(v) {
			t.Fatalf("%s's secret left as %q", u.Username, v)
		}
	}
	if on, _ := s.SecondFactorRequired(alice); !on {
		t.Fatal("upgrade turned two-factor off")
	}
	if err := signInWithCode(t, s, alice, aliceSecret); err != nil {
		t.Fatalf("sign-in after upgrade: %v", err)
	}
	if st, _ := s.TwoFactorStatus(bob); st.Pending != bobSecret {
		t.Fatalf("pending set-up after upgrade: %q", st.Pending)
	}
	if n := auditCount(s, "user.2fa_secret_encrypt"); n != 2 {
		t.Fatalf("%d encryption events", n)
	}
	if rep, err := s.Verify(nil); err != nil || len(rep.Problems) > 0 || rep.TwoFactor != 2 {
		t.Fatalf("verify: %v %v", err, rep.Problems)
	}
	// Opening again finds nothing left to seal.
	s.Close()
	s, err = OpenExisting(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if n := auditCount(s, "user.2fa_secret_encrypt"); n != 2 {
		t.Fatalf("%d encryption events after reopening", n)
	}
}

// TestSecretKeyMissingOrWrong: a repository whose secrets are sealed refuses
// to open without the right key, changes nothing, and says how to recover.
func TestSecretKeyMissingOrWrong(t *testing.T) {
	f := setup(t)
	secret, _ := f.enable2FA(f.alice)
	dir := f.s.dir
	f.s.Close()
	keyFile := filepath.Join(dir, SecretKeyName)
	good, _ := os.ReadFile(keyFile)
	os.Rename(keyFile, keyFile+".bak")

	var ke *SecretKeyError
	_, err := OpenExisting(dir)
	if !errors.As(err, &ke) || !strings.Contains(err.Error(), "not at "+keyFile) || !strings.Contains(err.Error(), "reset-2fa --all") ||
		!strings.Contains(err.Error(), "of the 1 user who has it on") {
		t.Fatalf("missing key: %v", err)
	}
	if _, err := os.Stat(keyFile); err == nil {
		t.Fatal("a new key was made over sealed secrets")
	}
	other := filepath.Join(t.TempDir(), "other.key")
	elsewhere, err := Open(t.TempDir(), SecretKeyFile(other))
	if err != nil {
		t.Fatal(err)
	}
	elsewhere.Close() // Windows cannot remove a database that is still open
	if _, err := Open(dir, SecretKeyFile(other)); !errors.As(err, &ke) || !strings.Contains(err.Error(), "is not the secret key") {
		t.Fatalf("wrong key: %v", err)
	}
	os.WriteFile(keyFile, []byte("not a key\n"), 0o600)
	if _, err := Open(dir); !errors.As(err, &ke) || !strings.Contains(err.Error(), "is not a Willow secret key") || !strings.Contains(err.Error(), "reset-2fa --all") {
		t.Fatalf("garbled key: %v", err)
	}

	// The right key, named with SecretKeyFile, works.
	os.Remove(keyFile)
	s, err := Open(dir, SecretKeyFile(keyFile+".bak"))
	if err != nil {
		t.Fatal(err)
	}
	alice, _ := s.UserByName("alice")
	if err := signInWithCode(t, s, alice, secret); err != nil {
		t.Fatalf("sign-in with the restored key: %v", err)
	}
	s.Close()
	if b, _ := os.ReadFile(keyFile + ".bak"); string(b) != string(good) {
		t.Fatal("key file changed")
	}

	// Lost for good: reset everyone's two-factor without the key, after
	// which a new key is made.
	s, err = OpenExisting(dir, WithoutSecretKey())
	if err != nil {
		t.Fatal(err)
	}
	bob, _ := s.UserByName("bob")
	if _, err := s.BeginTwoFactor(bob); !errors.Is(err, ErrNoSecretKey) {
		t.Fatalf("set-up without a key: %v", err)
	}
	if _, _, err := s.ResetAllTwoFactor(alice); err == nil {
		t.Fatal("a programmer reset everyone's two-factor")
	}
	names, kept, err := s.ResetAllTwoFactor(System)
	if err != nil || len(names) != 1 || names[0] != "alice" || len(kept) != 0 {
		t.Fatalf("reset all: %v %v %v", names, kept, err)
	}
	s.Close()
	s, err = OpenExisting(dir)
	if err != nil {
		t.Fatalf("open after reset: %v", err)
	}
	defer s.Close()
	if on, _ := s.SecondFactorRequired(alice); on {
		t.Fatal("two-factor still on after reset")
	}
	if b, _ := os.ReadFile(keyFile); len(b) == 0 || string(b) == string(good) {
		t.Fatal("no new key made after reset")
	}
	if n := auditCount(s, "user.2fa_reset"); n != 1 {
		t.Fatalf("%d reset events", n)
	}
	if _, err := s.BeginTwoFactor(alice); err != nil {
		t.Fatalf("set-up after reset: %v", err)
	}
}

// TestSecretKeyAdoptedWhenNothingSealed: a key that seals nothing yet may
// change; only sealed secrets pin it.
func TestSecretKeyAdoptedWhenNothingSealed(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	other := filepath.Join(t.TempDir(), "k")
	if s, err = Open(dir, SecretKeyFile(other)); err != nil {
		t.Fatalf("new key for a repository with no secrets: %v", err)
	}
	s.Close()
}

// TestSecretKeyRebound: a process opened with another key while nothing is
// sealed does not leave the repository bound to it once this one seals.
func TestSecretKeyRebound(t *testing.T) {
	f := setup(t)
	dir := f.s.dir
	other, err := Open(dir, SecretKeyFile(filepath.Join(t.TempDir(), "other.key")))
	if err != nil {
		t.Fatal(err)
	}
	other.Close()
	secret, _ := f.enable2FA(f.alice)
	f.s.Close()
	s, err := OpenExisting(dir)
	if err != nil {
		t.Fatalf("reopen with the key that sealed: %v", err)
	}
	defer s.Close()
	if err := signInWithCode(t, s, f.alice, secret); err != nil {
		t.Fatal(err)
	}
}

// TestDamagedSealedSecretNotResealed: a sealed secret whose prefix is
// damaged is reported by verify, not taken for plain text and sealed again.
func TestDamagedSealedSecretNotResealed(t *testing.T) {
	f := setup(t)
	f.enable2FA(f.alice)
	v := storedSecret(t, f.s, f.alice)
	bad := "b" + v[1:]
	f.s.db.Exec("UPDATE two_factor SET secret = ? WHERE user_id = ?", bad, f.alice.ID)
	dir := f.s.dir
	f.s.Close()
	s, err := OpenExisting(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := storedSecret(t, s, f.alice); got != bad {
		t.Fatalf("damaged secret rewritten as %q", got)
	}
	if rep, _ := s.Verify(nil); len(rep.Problems) != 1 || !strings.Contains(rep.Problems[0], "not encrypted") {
		t.Fatalf("verify: %v", rep.Problems)
	}
	// Nor, when the key record is damaged to empty, is a base32-looking one.
	s.db.Exec("UPDATE two_factor SET secret = 'DAMAGEDBUTBASE32' WHERE user_id = ?", f.alice.ID)
	s.db.Exec("UPDATE meta SET value = '' WHERE key = 'secret_key_id'")
	s.Close()
	if s, err = OpenExisting(dir); err != nil {
		t.Fatal(err)
	}
	if got := storedSecret(t, s, f.alice); got != "DAMAGEDBUTBASE32" {
		t.Fatalf("damaged secret resealed under an empty key record: %q", got)
	}
	// Emptied, it is not sealed either, and it still pins the key.
	s.db.Exec("UPDATE two_factor SET secret = '' WHERE user_id = ?", f.alice.ID)
	s.Close()
	if _, err := Open(dir, SecretKeyFile(filepath.Join(t.TempDir(), "other.key"))); err == nil {
		t.Fatal("a damaged secret let another key take over")
	}
	s, err = OpenExisting(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := storedSecret(t, s, f.alice); got != "" {
		t.Fatalf("emptied secret rewritten as %q", got)
	}
	if rep, _ := s.Verify(nil); len(rep.Problems) != 1 {
		t.Fatalf("verify: %v", rep.Problems)
	}
}

// TestUpgradeCleanupRetried: when a reader stops the checkpoint that moves
// the sealed pages into willow.db, it is retried at the next open.
func TestUpgradeCleanupRetried(t *testing.T) {
	dir, aliceSecret, _ := pr8Repository(t)
	reader, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "willow.db"))
	if err != nil {
		t.Fatal(err)
	}
	tx, err := reader.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var n int
	tx.QueryRow("SELECT COUNT(*) FROM users").Scan(&n)
	s, err := OpenExisting(dir)
	if err != nil {
		t.Fatal(err)
	}
	var marks int
	s.db.QueryRow("SELECT COUNT(*) FROM meta WHERE key = 'secret_cleanup'").Scan(&marks)
	if marks != 1 {
		t.Fatal("blocked checkpoint not marked for retry")
	}
	tx.Rollback()
	s2, err := OpenExisting(dir)
	if err != nil {
		t.Fatal(err)
	}
	s2.db.QueryRow("SELECT COUNT(*) FROM meta WHERE key = 'secret_cleanup'").Scan(&marks)
	if marks != 0 {
		t.Fatal("checkpoint not retried")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "willow.db")); strings.Contains(string(b), aliceSecret) {
		t.Fatal("willow.db still holds the plain-text secret while open")
	}
	s2.Close()
	s.Close()
	reader.Close()
}

// TestSecretKeyPermissions: a key other users can read is refused.
func TestSecretKeyPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file modes")
	}
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	key := filepath.Join(dir, SecretKeyName)
	os.Chmod(key, 0o644)
	var ke *SecretKeyError
	if _, err := Open(dir); !errors.As(err, &ke) || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("readable key: %v", err)
	}
	os.Chmod(key, 0o400)
	if s, err = Open(dir); err != nil {
		t.Fatalf("read-only key: %v", err)
	}
	s.Close()
}
