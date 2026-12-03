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
	if _, err := f.s.AddSSHKey(f.alice, f.alice, "", pubLine(ss)); err == nil || !strings.Contains(err.Error(), "3072") {
		t.Fatalf("1024-bit RSA: %v", err)
	}
	// A 2048-bit key is no longer registered, but one registered while
	// that was the minimum still signs in.
	old, _ := rsa.GenerateKey(rand.Reader, 2048)
	olds, _ := ssh.NewSignerFromKey(old)
	if _, err := f.s.AddSSHKey(f.alice, f.alice, "", pubLine(olds)); err == nil || !strings.Contains(err.Error(), "3072") {
		t.Fatalf("2048-bit RSA: %v", err)
	}
	if _, err := f.s.addKey(f.alice, f.alice, "old", olds.PublicKey(), "sshkey.add"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.sshLogin(olds, "h", "h"); err != nil {
		t.Fatalf("sign-in with a 2048-bit RSA key registered earlier: %v", err)
	}
	big, _ := rsa.GenerateKey(rand.Reader, 3072)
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

	if _, err := f.s.CheckNewEmail(f.bob, "alice@example.org"); err == nil {
		t.Fatal("took another user's email")
	}
	if _, err := f.s.CheckNewEmail(f.bob, "BOB@example.org"); err == nil {
		t.Fatal("a change to the address the user has accepted")
	}
	if got, err := f.s.CheckNewEmail(f.bob, "  robert@example.org "); err != nil || got != "robert@example.org" {
		t.Fatalf("CheckNewEmail = %q, %v", got, err)
	}
	if err := f.s.SetEmail(f.bob, "bob", "robert@example.org"); code(err) != "forbidden" {
		t.Fatalf("a programmer set an address without confirming it: %v", err)
	}
	if err := f.s.SetEmail(f.admin, "bob", "alice@EXAMPLE.org"); err == nil {
		t.Fatal("an administrator gave a user another user's address")
	}
	if err := f.s.SetEmail(f.admin, "bob", "robert@example.org"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetOwnEmail(f.bob, pw, "rob@example.org"); err == nil {
		t.Fatal("non-administrator changed their address without confirming it")
	}
	if err := f.s.SetOwnEmail(f.admin, "wrong", "root@example.org"); err == nil {
		t.Fatal("administrator changed their address without the password")
	}
	if err := f.s.SetOwnEmail(f.admin, pw, "root@example.org"); err != nil {
		t.Fatal(err)
	}
	keep, _ := f.s.IssueToken(f.bob, "here", webTTL)
	gone, _ := f.s.IssueToken(f.bob, "elsewhere", webTTL)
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
	web, err1 := f.s.IssueToken(f.bob, "web", webTTL)
	api, err2 := f.s.IssueToken(f.bob, "api", webTTL)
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
