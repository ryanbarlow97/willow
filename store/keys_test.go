package store

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/ryanbarlow97/willow/sshauth"
)

func newSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func pubLine(s ssh.Signer) string { return sshauth.MarshalPublicKey(s.PublicKey()) + " me@laptop" }

// login runs the wlw side of an SSH sign-in against the store.
func (f *fixture) sshLogin(s ssh.Signer, signedHost, arrivedHost string) (*User, *SSHKey, error) {
	f.t.Helper()
	c, err := f.s.NewChallenge("192.0.2.1")
	if err != nil {
		f.t.Fatal(err)
	}
	sig, err := sshauth.Sign(rand.Reader, s, signedHost, c)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.s.AuthenticateSSH("192.0.2.1", arrivedHost, c, pubLine(s), sshauth.EncodeSignature(sig))
}

func TestSSHKeySignIn(t *testing.T) {
	f := setup(t)
	key := newSigner(t)
	k, err := f.s.AddSSHKey(f.alice, f.alice, "", pubLine(key))
	if err != nil || k.Title != "me@laptop" {
		t.Fatalf("add: %v %+v", err, k)
	}
	u, got, err := f.sshLogin(key, "grove.example:8080", "GROVE.example:8080")
	if err != nil || u.Username != "alice" || got.ID != k.ID {
		t.Fatalf("sign-in: %v", err)
	}
	tok, _, err := f.s.IssueKeyToken(u, got, "test")
	if err != nil {
		t.Fatal(err)
	}
	if u, err := f.s.UserForToken(tok); err != nil || u.Username != "alice" {
		t.Fatalf("token: %v", err)
	}

	// A signature made for another server is refused (no relaying).
	if _, _, err := f.sshLogin(key, "evil.example", "grove.example:8080"); err == nil {
		t.Fatal("signature for another host accepted")
	}
	// An unregistered key is refused with its fingerprint.
	stranger := newSigner(t)
	if _, _, err := f.sshLogin(stranger, "h", "h"); err == nil || !strings.Contains(err.Error(), ssh.FingerprintSHA256(stranger.PublicKey())) {
		t.Fatalf("unknown key: %v", err)
	}
	// Someone else's signature over alice's public key is refused.
	c, _ := f.s.NewChallenge("192.0.2.1")
	sig, _ := sshauth.Sign(rand.Reader, stranger, "h", c)
	if _, _, err := f.s.AuthenticateSSH("192.0.2.1", "h", c, pubLine(key), sshauth.EncodeSignature(sig)); err == nil {
		t.Fatal("forged signature accepted")
	}
	// A challenge works once.
	sig, _ = sshauth.Sign(rand.Reader, key, "h", c)
	if _, _, err := f.s.AuthenticateSSH("192.0.2.1", "h", c, pubLine(key), sshauth.EncodeSignature(sig)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.AuthenticateSSH("192.0.2.1", "h", c, pubLine(key), sshauth.EncodeSignature(sig)); err == nil {
		t.Fatal("challenge replayed")
	}

	// Keys belong to one account; others cannot add or delete them.
	if _, err := f.s.AddSSHKey(f.bob, f.bob, "", pubLine(key)); err == nil {
		t.Fatal("same key registered twice")
	}
	if _, err := f.s.AddSSHKey(f.bob, f.alice, "", pubLine(newSigner(t))); err == nil {
		t.Fatal("bob added a key to alice")
	}
	if err := f.s.DeleteSSHKey(f.bob, k.ID); err == nil {
		t.Fatal("bob deleted alice's key")
	}
	// Deleting the key revokes its tokens; deactivation refuses the key.
	if err := f.s.DeleteSSHKey(f.alice, k.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.UserForToken(tok); err == nil {
		t.Fatal("token survived its key")
	}
	if _, err := f.s.AddSSHKey(f.admin, f.alice, "by admin", pubLine(key)); err != nil {
		t.Fatal(err)
	}
	f.s.SetUserActive(f.admin, "alice", false)
	if _, _, err := f.sshLogin(key, "h", "h"); err == nil {
		t.Fatal("deactivated user signed in")
	}
}

func TestKeyTypes(t *testing.T) {
	f := setup(t)
	small, _ := rsa.GenerateKey(rand.Reader, 1024)
	ss, _ := ssh.NewSignerFromKey(small)
	if _, err := f.s.AddSSHKey(f.alice, f.alice, "", pubLine(ss)); err == nil || !strings.Contains(err.Error(), "2048") {
		t.Fatalf("1024-bit RSA: %v", err)
	}
	big, _ := rsa.GenerateKey(rand.Reader, 2048)
	bs, _ := ssh.NewSignerFromKey(big)
	if _, err := f.s.AddSSHKey(f.alice, f.alice, "", pubLine(bs)); err != nil {
		t.Fatal(err)
	}
	// RSA keys sign with SHA-512, which verifies.
	if _, _, err := f.sshLogin(bs, "h", "h"); err != nil {
		t.Fatalf("RSA sign-in: %v", err)
	}
	for _, bad := range []string{"", "ssh-ed25519", "not a key", `command="x" ` + pubLine(newSigner(t))} {
		if _, err := f.s.AddSSHKey(f.alice, f.alice, "", bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	// A generated key's private half signs in, with or without a passphrase.
	for _, pp := range []string{"", "secret phrase"} {
		k, pem, err := f.s.GenerateSSHKey(f.bob, "", pp)
		if err != nil {
			t.Fatal(err)
		}
		var s ssh.Signer
		if pp == "" {
			s, err = ssh.ParsePrivateKey(pem)
		} else {
			s, err = ssh.ParsePrivateKeyWithPassphrase(pem, []byte(pp))
		}
		if err != nil || ssh.FingerprintSHA256(s.PublicKey()) != k.Fingerprint {
			t.Fatalf("generated key: %v", err)
		}
		if u, _, err := f.sshLogin(s, "h", "h"); err != nil || u.Username != "bob" {
			t.Fatalf("generated key sign-in: %v", err)
		}
	}
}

func TestEmailSignInAndAccountChanges(t *testing.T) {
	f := setup(t)
	if u, err := f.s.Authenticate("ALICE@example.org", pw, "192.0.2.1"); err != nil || u.Username != "alice" {
		t.Fatalf("email sign-in: %v", err)
	}
	if _, err := f.s.CreateUser(nil, "alice2", "A Two", "alice@EXAMPLE.org", pw, RoleProgrammer); err == nil {
		t.Fatal("duplicate email accepted")
	}
	for _, bad := range []string{"", "no-at", "a@", "@b", "a@b@c", "a b@c"} {
		if _, err := f.s.CreateUser(nil, "x"+strings.ReplaceAll(bad, "@", ""), "X", bad, pw, RoleProgrammer); err == nil {
			t.Errorf("email %q accepted", bad)
		}
	}
	// Failures by email and by user name share one allowance.
	for i := 0; i < MaxFailures; i++ {
		who := "alice"
		if i%2 == 0 {
			who = "alice@example.org"
		}
		f.s.Authenticate(who, "wrong", "192.0.2.1")
	}
	if _, err := f.s.Authenticate("alice", pw, "192.0.2.1"); err == nil {
		t.Fatal("lockout bypassed by switching between email and user name")
	}
	if err := f.s.Unlock(System, "alice"); err != nil {
		t.Fatal(err)
	}

	if _, _, err := f.s.RequestEmailChange(f.bob, pw, "alice@example.org"); err == nil {
		t.Fatal("took another user's email")
	}
	if _, _, err := f.s.RequestEmailChange(f.bob, "wrong", "robert@example.org"); err == nil {
		t.Fatal("email change requested without the password")
	}
	tok, _, err := f.s.RequestEmailChange(f.bob, pw, "robert@example.org")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.ConfirmEmailChange(tok); err != nil {
		t.Fatal(err)
	}
	keep, _ := f.s.IssueToken(f.bob, "here", TokenTTLWeb)
	gone, _ := f.s.IssueToken(f.bob, "elsewhere", TokenTTLWeb)
	if err := f.s.SetPassword(f.bob, pw, "short", keep); err == nil {
		t.Fatal("short password accepted")
	}
	if err := f.s.SetPassword(f.bob, pw, "another password", keep); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.UserForToken(keep); err != nil {
		t.Fatal("the changing session was revoked")
	}
	if _, err := f.s.UserForToken(gone); err == nil {
		t.Fatal("other session survived a password change")
	}
	if _, err := f.s.Authenticate("robert@example.org", "another password", "192.0.2.1"); err != nil {
		t.Fatal(err)
	}
}

func TestChallengeLimitsAndDeletedKey(t *testing.T) {
	f := setup(t)
	key := newSigner(t)
	k, _ := f.s.AddSSHKey(f.alice, f.alice, "", pubLine(key))
	// Offering many unregistered keys does not use the challenge up.
	c, _ := f.s.NewChallenge("192.0.2.1")
	for i := 0; i < 2*maxChallengeTries; i++ {
		other := newSigner(t)
		sig, _ := sshauth.Sign(rand.Reader, other, "h", c)
		if _, _, err := f.s.AuthenticateSSH("192.0.2.1", "h", c, pubLine(other), sshauth.EncodeSignature(sig)); err == nil || !strings.Contains(err.Error(), "not registered") || !strings.Contains(err.Error(), "'willow user add-key'") {
			t.Fatalf("unknown key %d: %v", i, err)
		}
	}
	sig, _ := sshauth.Sign(rand.Reader, key, "h", c)
	u, got, err := f.s.AuthenticateSSH("192.0.2.1", "h", c, pubLine(key), sshauth.EncodeSignature(sig))
	if err != nil {
		t.Fatalf("registered key after unknown ones: %v", err)
	}
	// A key deleted after it signed in gets no token.
	if err := f.s.DeleteSSHKey(f.alice, k.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.IssueKeyToken(u, got, "late"); err == nil {
		t.Fatal("token issued for a deleted key")
	}
	// Administrators manage their own keys only.
	k2, _ := f.s.AddSSHKey(f.alice, f.alice, "", pubLine(newSigner(t)))
	if err := f.s.DeleteSSHKey(f.admin, k2.ID); err == nil {
		t.Fatal("admin deleted alice's key through self-service")
	}
}

// TestUpgradeWithSharedEmails opens a repository from before email addresses
// were unique, in which two accounts share one.
func TestUpgradeWithSharedEmails(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.CreateUser(nil, "pat", "Pat One", "pat@example.org", pw, RoleProgrammer)
	s.CreateUser(nil, "pat2", "Pat Two", "other@example.org", pw, RoleProgrammer)
	if _, err := s.db.Exec("DROP INDEX users_email_key"); err != nil {
		t.Fatal(err)
	}
	s.db.Exec("UPDATE users SET email = 'Pat@Example.org' WHERE username = 'pat2'")
	s.Close()
	if s, err = OpenExisting(dir); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	defer s.Close()
	if u, err := s.Authenticate("pat@example.org", pw, "192.0.2.1"); err != nil || u.Username != "pat" {
		t.Fatalf("oldest account keeps the address: %v", err)
	}
	if u, _ := s.UserByName("pat2"); u.Email != "" {
		t.Fatalf("duplicate kept: %q", u.Email)
	}
	if _, err := s.Authenticate("pat2", pw, "192.0.2.1"); err != nil {
		t.Fatal("user name sign-in lost")
	}
	if rep, err := s.Verify(nil); err != nil || len(rep.Problems) > 0 {
		t.Fatalf("verify after upgrade: %v %v", err, rep.Problems)
	}
}

func TestResetPassword(t *testing.T) {
	f := setup(t)
	web, err1 := f.s.IssueToken(f.bob, "web", TokenTTLWeb)
	api, err2 := f.s.IssueToken(f.bob, "api", TokenTTLWeb)
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	for i := 0; i < MaxFailures; i++ {
		f.s.Authenticate("bob", "wrong", "192.0.2.1")
	}
	if err := f.s.ResetPassword(f.alice, "bob", "a new password"); code(err) != "forbidden" {
		t.Fatalf("programmer reset a password: %v", err)
	}
	if err := f.s.ResetPassword(f.admin, "bob", "short"); err == nil {
		t.Fatal("short password accepted")
	}
	if err := f.s.ResetPassword(f.admin, "nobody", "a new password"); code(err) != "not_found" {
		t.Fatalf("unknown user: %v", err)
	}
	if err := f.s.ResetPassword(f.admin, "bob", "a new password"); err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{web, api} {
		if _, err := f.s.UserForToken(tok); err == nil {
			t.Fatal("a token survived a password reset")
		}
	}
	// The lockout is cleared and only the new password works, for signing too.
	if _, err := f.s.Authenticate("bob", pw, "192.0.2.1"); err == nil {
		t.Fatal("old password still works")
	}
	if _, err := f.s.Authenticate("bob@example.org", "a new password", "192.0.2.1"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.reauthenticate(f.bob, "bob", "a new password"); err != nil {
		t.Fatal(err)
	}
	// Offline administration is recorded as the system.
	if err := f.s.ResetPassword(System, "bob", "a third password"); err != nil {
		t.Fatal(err)
	}
	evs, err := f.s.Audit(AuditQuery{Target: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	var who []string
	for _, e := range evs {
		if e.Action == "user.password_reset" {
			who = append(who, e.Username)
		}
	}
	if strings.Join(who, ",") != "system,admin" && strings.Join(who, ",") != "admin,system" {
		t.Fatalf("password reset audit events by %v", who)
	}
}

// TestEmailChangeNeedsConfirmation: a new address is pending until its link
// is used. A pending address signs nobody in and blocks nobody; links are
// single use, expire, and are replaced by a newer request or a cancel.
func TestEmailChangeNeedsConfirmation(t *testing.T) {
	f := setup(t)
	tok, ch, err := f.s.RequestEmailChange(f.alice, pw, "Dana@Example.org")
	if err != nil || ch.Email != "Dana@Example.org" {
		t.Fatalf("request: %v %+v", err, ch)
	}
	if _, _, err := f.s.RequestEmailChange(f.alice, pw, "ALICE@example.org"); err == nil {
		t.Fatal("request for the current address accepted")
	}
	// Still the old address: the pending one does not sign in, and the old
	// one still does.
	if u, _ := f.s.UserByName("alice"); u.Email != "alice@example.org" {
		t.Fatalf("changed before confirmation: %q", u.Email)
	}
	if _, err := f.s.Authenticate("dana@example.org", pw, "192.0.2.1"); err == nil {
		t.Fatal("pending address signs in")
	}
	if _, err := f.s.Authenticate("alice@example.org", pw, "192.0.2.1"); err != nil {
		t.Fatal(err)
	}
	if p, _ := f.s.PendingEmailChange(f.alice); p == nil || p.Email != "Dana@Example.org" {
		t.Fatalf("pending: %+v", p)
	}
	// The pending address is not taken: someone else may still have it.
	dana, err := f.s.CreateUser(nil, "dana", "Dana Example", "dana@example.org", pw, RoleProgrammer)
	if err != nil {
		t.Fatalf("pending address blocked a new account: %v", err)
	}
	// ...and then the link no longer works.
	if _, _, err := f.s.ConfirmEmailChange(tok); err == nil {
		t.Fatal("confirmed an address another account now has")
	}
	if _, _, err := f.s.RequestEmailChange(f.alice, pw, "dana@example.org"); err == nil {
		t.Fatal("requested an address another account has")
	}

	// A newer request replaces the older link.
	old, _, err := f.s.RequestEmailChange(f.alice, pw, "ali@example.org")
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err = f.s.RequestEmailChange(f.alice, pw, "ali@example.org")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.EmailChangeForToken(old); err == nil {
		t.Fatal("replaced link still works")
	}
	if u, c, err := f.s.EmailChangeForToken(tok); err != nil || u.Username != "alice" || c.Email != "ali@example.org" {
		t.Fatalf("link lookup: %v", err)
	}
	before, c, err := f.s.ConfirmEmailChange(tok)
	if err != nil || before.Email != "alice@example.org" || c.Email != "ali@example.org" {
		t.Fatalf("confirm: %v", err)
	}
	if _, _, err := f.s.ConfirmEmailChange(tok); err == nil {
		t.Fatal("link used twice")
	}
	if _, err := f.s.Authenticate("ali@example.org", pw, "192.0.2.1"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Authenticate("alice@example.org", pw, "192.0.2.1"); err == nil {
		t.Fatal("old address still signs in")
	}
	if p, _ := f.s.PendingEmailChange(f.alice); p != nil {
		t.Fatal("pending change left after confirmation")
	}

	// Cancelled and expired links do not work.
	tok, _, _ = f.s.RequestEmailChange(f.bob, pw, "rob@example.org")
	if err := f.s.CancelEmailChange(f.bob, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.ConfirmEmailChange(tok); err == nil {
		t.Fatal("cancelled link works")
	}
	tok, _, _ = f.s.RequestEmailChange(f.bob, pw, "rob@example.org")
	f.s.db.Exec("UPDATE email_changes SET expires_at = '2000-01-01T00:00:00.000Z'")
	if _, _, err := f.s.ConfirmEmailChange(tok); err == nil {
		t.Fatal("expired link works")
	}
	// A deactivated user's link does not work.
	tok, _, _ = f.s.RequestEmailChange(f.carol, pw, "caz@example.org")
	f.s.SetUserActive(f.admin, "carol", false)
	if _, _, err := f.s.ConfirmEmailChange(tok); err == nil {
		t.Fatal("deactivated user's link works")
	}

	// Changing the password drops a pending change; so does a failed send,
	// but only of the request whose link failed.
	tok, _, _ = f.s.RequestEmailChange(f.bob, pw, "rob@example.org")
	newer, _, _ := f.s.RequestEmailChange(f.bob, pw, "robert@example.org")
	if err := f.s.CancelEmailChange(f.bob, tok, "the confirmation email could not be sent"); err != nil {
		t.Fatal(err)
	}
	if p, _ := f.s.PendingEmailChange(f.bob); p == nil || p.Email != "robert@example.org" {
		t.Fatal("a failed older send cancelled the newer request")
	}
	if err := f.s.SetPassword(f.bob, pw, "another password", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.ConfirmEmailChange(newer); err == nil {
		t.Fatal("pending change survived a password change")
	}
	tok, _, _ = f.s.RequestEmailChange(f.bob, "another password", "rob@example.org")
	if err := f.s.ResetPassword(f.admin, "bob", "a reset password"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.ConfirmEmailChange(tok); err == nil {
		t.Fatal("pending change survived a password reset")
	}

	// Only administrators change an address without a link, and doing so
	// drops a pending change.
	if err := f.s.SetOwnEmail(dana, pw, "d@example.org"); err == nil {
		t.Fatal("non-administrator changed their address without confirming it")
	}
	tok, _, _ = f.s.RequestEmailChange(f.vic, pw, "victor@example.org")
	if err := f.s.SetEmail(f.admin, "vic", "v@example.org"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.ConfirmEmailChange(tok); err == nil {
		t.Fatal("pending change survived an administrator's change")
	}
	if err := f.s.SetOwnEmail(f.admin, "wrong", "root@example.org"); err == nil {
		t.Fatal("administrator changed their address without the password")
	}
	if err := f.s.SetOwnEmail(f.admin, pw, "root@example.org"); err != nil {
		t.Fatal(err)
	}

	// Each step is audited.
	evs, _ := f.s.Audit(AuditQuery{Limit: 1000})
	n := map[string]int{}
	for _, e := range evs {
		n[e.Action]++
	}
	if n["user.email_request"] != 10 || n["user.email_confirm"] != 1 || n["user.email_cancel"] != 3 || n["user.email"] != 2 {
		t.Fatalf("audit: %v", n)
	}
	if rep, _ := f.s.Verify(nil); len(rep.Problems) > 0 {
		t.Fatal(rep.Problems)
	}
}
