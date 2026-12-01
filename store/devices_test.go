package store

import (
	"fmt"
	"testing"
	"time"
)

// trust signs alice in fully in a new browser and returns its device cookie.
func (f *fixture) trust(u *User) string {
	f.t.Helper()
	tok, err := f.s.TrustDevice(u, "")
	if err != nil {
		f.t.Fatal(err)
	}
	return tok
}

// Strangers spread over many addresses who lock alice's sign-in form do not
// lock the browser she signs in with; that browser's own failures lock it
// alone, and its success does not lift the strangers' lockout.
func TestTrustedBrowserSurvivesDistributedLockout(t *testing.T) {
	f := setup(t)
	tok := f.trust(f.alice)
	for i := 0; i < MaxFailures; i++ {
		f.s.Authenticate("alice", "guess", fmt.Sprintf("203.0.113.%d", i))
	}
	if _, err := f.s.Authenticate("alice", pw, "198.51.100.1"); errCode(err) != CodeTooManyAttempts {
		t.Fatalf("an untrusted browser was not locked out: %v", err)
	}
	if _, err := f.s.AuthenticateDevice("alice", pw, "198.51.100.1", tok); err != nil {
		t.Fatalf("alice's own browser was locked out: %v", err)
	}
	if _, err := f.s.AuthenticateDevice("alice@Example.org", pw, "198.51.100.1", tok); err != nil {
		t.Fatalf("by email: %v", err)
	}
	if _, err := f.s.Authenticate("alice", pw, "198.51.100.2"); errCode(err) != CodeTooManyAttempts {
		t.Fatalf("the trusted browser's sign-in lifted the strangers' lockout: %v", err)
	}
	// The browser's own allowance: its failures lock it, not other browsers.
	other := f.trust(f.alice)
	for i := 0; i < MaxFailures; i++ {
		f.s.AuthenticateDevice("alice", "typo", "198.51.100.1", tok)
	}
	if _, err := f.s.AuthenticateDevice("alice", pw, "198.51.100.1", tok); errCode(err) != CodeTooManyAttempts {
		t.Fatalf("a browser's failures did not lock it: %v", err)
	}
	if _, err := f.s.AuthenticateDevice("alice", pw, "198.51.100.1", other); err != nil {
		t.Fatalf("one browser's failures locked another: %v", err)
	}
	if f.countAudit("auth.lockout") != 2 {
		t.Fatalf("lockouts audited: %d", f.countAudit("auth.lockout"))
	}
	if err := f.s.Unlock(System, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AuthenticateDevice("alice", pw, "198.51.100.1", tok); err != nil {
		t.Fatalf("unlock left the browser locked: %v", err)
	}
}

// A device cookie counts only for the account it was issued to, and only
// until it expires or the password changes: otherwise it is no cookie at all.
func TestTrustedBrowserBoundToAccount(t *testing.T) {
	f := setup(t)
	now := time.Now()
	f.s.now = func() time.Time { return now }
	tok := f.trust(f.alice)
	lockBob := func() {
		for i := 0; i < MaxFailures; i++ {
			f.s.Authenticate("bob", "guess", fmt.Sprintf("203.0.113.%d", i))
		}
	}
	lockBob()
	for _, c := range []string{tok, "wld_forged", ""} {
		if _, err := f.s.AuthenticateDevice("bob", pw, "198.51.100.1", c); errCode(err) != CodeTooManyAttempts {
			t.Fatalf("cookie %q let bob past his lockout: %v", c, err)
		}
	}
	// The cookie neither reveals nor affects names that are not accounts.
	if _, err := f.s.AuthenticateDevice("nobody", pw, "198.51.100.1", tok); errCode(err) != "unauthorized" {
		t.Fatal(err)
	}
	if !f.trusted("alice", tok) {
		t.Fatal("not trusted")
	}
	if _, err := f.s.TrustDevice(f.alice, tok); err != nil { // signing in again keeps it
		t.Fatal(err)
	}
	now = now.Add(DeviceTTL - time.Hour)
	if !f.trusted("alice", tok) {
		t.Fatal("a sign-in did not renew the browser's trust")
	}
	now = now.Add(2 * time.Hour)
	if f.trusted("alice", tok) {
		t.Fatal("trust outlived DeviceTTL")
	}
	if fresh, _ := f.s.TrustDevice(f.alice, tok); fresh == tok {
		t.Fatal("an expired cookie was renewed")
	}
	tok = f.trust(f.alice)
	if err := f.s.SetPassword(f.alice, pw, "a whole new passphrase", ""); err != nil {
		t.Fatal(err)
	}
	if f.trusted("alice", tok) {
		t.Fatal("a password change kept the browsers trusted")
	}
	tok = f.trust(f.bob)
	if err := f.s.ResetPassword(System, "bob", "another new passphrase"); err != nil {
		t.Fatal(err)
	}
	if f.trusted("bob", tok) {
		t.Fatal("a password reset kept the browsers trusted")
	}
	tok = f.trust(f.carol)
	if err := f.s.SetUserActive(System, "carol", false); err != nil {
		t.Fatal(err)
	}
	if f.trusted("carol", tok) {
		t.Fatal("deactivation kept the browsers trusted")
	}
	// Each account keeps its most recent maxDevices browsers.
	first := f.trust(f.vic)
	for i := 0; i < maxDevices+5; i++ {
		f.trust(f.vic)
	}
	var n int
	f.s.db.QueryRow("SELECT COUNT(*) FROM trusted_devices WHERE user_id = ?", f.vic.ID).Scan(&n)
	if n != maxDevices || f.trusted("vic", first) {
		t.Fatalf("%d browsers kept; oldest kept %v", n, f.trusted("vic", first))
	}
}

func (f *fixture) trusted(login, tok string) bool {
	f.t.Helper()
	id, err := f.s.trustedDevice(login, tok)
	if err != nil {
		f.t.Fatal(err)
	}
	return id != 0
}

// A trusted browser is not held back by its client's lockout either: other
// people at the same address cannot lock the user out, and the cookie is
// worth nothing for any other account.
func TestTrustedBrowserBehindLockedClient(t *testing.T) {
	f := setup(t)
	tok := f.trust(f.alice)
	const office = "203.0.113.50"
	for i := 0; i < MaxClientFailures; i++ {
		f.s.Authenticate(fmt.Sprintf("nobody%d", i), "guess", office)
	}
	if _, err := f.s.Authenticate("alice", pw, office); errCode(err) != CodeRateLimited {
		t.Fatalf("client not locked: %v", err)
	}
	if _, err := f.s.AuthenticateDevice("alice", pw, office, tok); err != nil {
		t.Fatalf("alice's browser was held back by her address: %v", err)
	}
	if _, err := f.s.AuthenticateDevice("bob", pw, office, tok); errCode(err) != CodeRateLimited {
		t.Fatalf("alice's cookie let bob past the client lockout: %v", err)
	}
}

// Two-factor sign-in: a trusted browser still needs the code, and wrong
// codes count against the browser's allowance, not the account's sign-in
// allowance, which strangers may have used up.
func TestTrustedBrowserTwoFactor(t *testing.T) {
	f := setup(t)
	secret, _ := f.enable2FA(f.alice)
	tok := f.trust(f.alice)
	for i := 0; i < MaxFailures; i++ {
		f.s.Authenticate("alice", "guess", fmt.Sprintf("203.0.113.%d", i))
	}
	u, err := f.s.AuthenticateDevice("alice", pw, "198.51.100.1", tok)
	if err != nil {
		t.Fatal(err)
	}
	if need, _ := f.s.SecondFactorRequired(u); !need {
		t.Fatal("a trusted browser skipped the second factor")
	}
	tk, err := f.s.BeginSecondFactorDevice(u, tok)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.CompleteSecondFactor(tk, Factor{Code: "000000"}, "198.51.100.1"); errCode(err) != "unauthorized" {
		t.Fatalf("wrong code: %v", err)
	}
	var n int
	f.s.db.QueryRow("SELECT COUNT(*) FROM auth_failures WHERE user_id = ? AND scope LIKE 'device:%'", f.alice.ID).Scan(&n)
	if n != 1 {
		t.Fatalf("browser failures %d, want 1", n)
	}
	code, _ := TOTP(secret, time.Now().Add(30*time.Second))
	if u, err := f.s.CompleteSecondFactor(tk, Factor{Code: code}, "198.51.100.1"); err != nil || u.ID != f.alice.ID {
		t.Fatalf("right code from the trusted browser: %v", err)
	}
	f.s.db.QueryRow("SELECT COUNT(*) FROM auth_failures WHERE user_id = ? AND scope LIKE 'device:%'", f.alice.ID).Scan(&n)
	if n != 0 {
		t.Fatal("a full sign-in did not reset the browser's allowance")
	}
	if _, err := f.s.Authenticate("alice", pw, "198.51.100.2"); errCode(err) != CodeTooManyAttempts {
		t.Fatalf("the strangers' lockout was lifted: %v", err)
	}
	// Wrong codes lock the browser like wrong passwords.
	for i := 0; i < MaxFailures; i++ {
		u, err := f.s.AuthenticateDevice("alice", pw, "198.51.100.1", tok)
		if err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
		tk, _ := f.s.BeginSecondFactorDevice(u, tok)
		f.s.CompleteSecondFactor(tk, Factor{Code: "000000"}, "198.51.100.1")
	}
	if _, err := f.s.AuthenticateDevice("alice", pw, "198.51.100.1", tok); errCode(err) != CodeTooManyAttempts {
		t.Fatalf("wrong codes did not lock the browser: %v", err)
	}
}

// A sign-in whose password is reset before it finishes leaves no trusted
// browser, as it gets no session.
func TestTrustDeviceAfterReset(t *testing.T) {
	f := setup(t)
	u, err := f.s.Authenticate("alice", pw, "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.ResetPassword(System, "alice", "a whole new passphrase"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.TrustDevice(u, ""); err != ErrSignInExpired {
		t.Fatalf("a reset sign-in was trusted: %v", err)
	}
	var n int
	f.s.db.QueryRow("SELECT COUNT(*) FROM trusted_devices").Scan(&n)
	if n != 0 {
		t.Fatalf("%d browsers trusted", n)
	}
}
