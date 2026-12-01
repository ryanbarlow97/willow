package store

import (
	"strings"
	"testing"
	"time"
)

var (
	aliceGoogle = ExternalIdentity{Provider: "google", Subject: "1001", Email: "alice@gmail.com"}
	aliceMS     = ExternalIdentity{Provider: "microsoft", Subject: "72f988bf-86f1-41af-91ab-2d7cd011db47:0000-a", Email: "alice@contoso.com"}
)

func TestConnectExternal(t *testing.T) {
	f := setup(t)
	if _, err := f.s.ConnectExternal(f.alice, "wrong password", aliceGoogle); code(err) != "unauthorized" {
		t.Fatalf("wrong password: %v", err)
	}
	a, err := f.s.ConnectExternal(f.alice, pw, aliceGoogle)
	if err != nil {
		t.Fatal(err)
	}
	if a.Provider != "google" || a.Subject != "1001" || a.Email != "alice@gmail.com" || a.CreatedAt == "" {
		t.Errorf("account %+v", a)
	}
	// The same account again just refreshes it.
	again := aliceGoogle
	again.Email = "alice.new@gmail.com"
	if a2, err := f.s.ConnectExternal(f.alice, pw, again); err != nil || a2.ID != a.ID || a2.Email != "alice.new@gmail.com" {
		t.Fatalf("reconnect: %+v %v", a2, err)
	}
	// Another Google account for alice: disconnect the first one first.
	if _, err := f.s.ConnectExternal(f.alice, pw, ExternalIdentity{Provider: "google", Subject: "2002"}); code(err) != "invalid_state" {
		t.Fatalf("second Google account: %v", err)
	}
	// Alice's Google account cannot be connected to bob too.
	if _, err := f.s.ConnectExternal(f.bob, pw, aliceGoogle); code(err) != "invalid_state" {
		t.Fatalf("someone else's account: %v", err)
	}
	if _, err := f.s.ConnectExternal(f.alice, pw, aliceMS); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.ConnectExternal(f.alice, pw, ExternalIdentity{Provider: "github", Subject: "x"}); code(err) != "bad_request" {
		t.Fatalf("unknown provider: %v", err)
	}
	as, _ := f.s.ExternalAccounts(f.alice)
	if len(as) != 2 || as[0].Provider != "google" || as[1].Provider != "microsoft" {
		t.Fatalf("accounts %+v", as)
	}
	// A deactivated user cannot connect anything.
	f.s.SetUserActive(f.admin, "carol", false)
	if _, err := f.s.ConnectExternal(f.carol, pw, ExternalIdentity{Provider: "google", Subject: "3003"}); err == nil {
		t.Fatal("deactivated user connected an account")
	}
	if got := f.actions("alice"); strings.Count(strings.Join(got, " "), "user.external_connect") != 2 {
		t.Fatalf("audit %v", got)
	}
}

func TestExternalSignIn(t *testing.T) {
	f := setup(t)
	if _, err := f.s.ExternalSignIn(aliceGoogle); code(err) != CodeNotLinked {
		t.Fatalf("not connected: %v", err)
	}
	a, _ := f.s.ConnectExternal(f.alice, pw, aliceGoogle)
	u, err := f.s.ExternalSignIn(aliceGoogle)
	if err != nil || u.ID != f.alice.ID {
		t.Fatalf("sign in: %v", err)
	}
	tok, err := f.s.IssueToken(u, "grove-web", TokenTTLWeb)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := f.s.UserForToken(tok); err != nil || got.ID != f.alice.ID {
		t.Fatal("session does not work")
	}
	as, _ := f.s.ExternalAccounts(f.alice)
	if as[0].LastUsedAt == "" {
		t.Error("last used not recorded")
	}
	if got := f.actions("alice"); !contains(got, "auth.external") || !contains(got, "token.issue") {
		t.Fatalf("audit %v", got)
	}
	// External sign-ins never make a browser trusted.
	if _, err := f.s.TrustDevice(u, ""); err == nil {
		t.Error("external sign-in trusted a browser")
	}
	// The same identity under another provider is another account.
	if _, err := f.s.ExternalSignIn(ExternalIdentity{Provider: "microsoft", Subject: aliceGoogle.Subject}); code(err) != CodeNotLinked {
		t.Fatalf("provider ignored: %v", err)
	}

	// Disconnecting ends the sessions it started, and only those.
	pwSession, _ := f.s.IssueToken(f.alice, "grove-web", TokenTTLWeb)
	u2, _ := f.s.ExternalSignIn(aliceGoogle)
	if _, err := f.s.DisconnectExternal(f.bob, a.ID); err == nil {
		t.Fatal("bob disconnected alice's account")
	}
	if _, err := f.s.DisconnectExternal(f.alice, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.UserForToken(tok); err == nil {
		t.Error("session started with the account survived disconnecting it")
	}
	if _, err := f.s.UserForToken(pwSession); err != nil {
		t.Error("password session ended")
	}
	// A sign-in in progress with it is refused.
	if _, err := f.s.IssueToken(u2, "grove-web", TokenTTLWeb); err != ErrSignInExpired {
		t.Fatalf("sign-in after disconnect: %v", err)
	}
	if _, err := f.s.ExternalSignIn(aliceGoogle); code(err) != CodeNotLinked {
		t.Fatalf("disconnected account signs in: %v", err)
	}
	if got := f.actions("alice"); !contains(got, "user.external_disconnect") {
		t.Fatalf("audit %v", got)
	}

	// A deactivated user cannot sign in, even mid-way.
	f.s.ConnectExternal(f.bob, pw, ExternalIdentity{Provider: "google", Subject: "bob"})
	ub, _ := f.s.ExternalSignIn(ExternalIdentity{Provider: "google", Subject: "bob"})
	f.s.SetUserActive(f.admin, "bob", false)
	if _, err := f.s.IssueToken(ub, "grove-web", TokenTTLWeb); err == nil {
		t.Fatal("deactivated user got a session")
	}
	if _, err := f.s.ExternalSignIn(ExternalIdentity{Provider: "google", Subject: "bob"}); err == nil {
		t.Fatal("deactivated user signed in")
	}
}

func TestExternalSignInTwoFactor(t *testing.T) {
	f := setup(t)
	f.s.ConnectExternal(f.alice, pw, aliceGoogle)
	secret, codes := f.enable2FA(f.alice)
	u, _ := f.s.ExternalSignIn(aliceGoogle)
	if on, _ := f.s.SecondFactorRequired(u); !on {
		t.Fatal("two-factor not required after an external sign-in")
	}
	// Skipping the second step is refused.
	if _, err := f.s.IssueToken(u, "grove-web", TokenTTLWeb); err != ErrSignInExpired {
		t.Fatalf("session without the second step: %v", err)
	}
	tk, err := f.s.BeginSecondFactor(u)
	if err != nil {
		t.Fatal(err)
	}
	// Some failed passwords at the sign-in form...
	for i := 0; i < 2; i++ {
		f.s.Authenticate("alice", "wrong", "192.0.2.9")
	}
	done, err := f.s.CompleteSecondFactor(tk, Factor{Code: codes[0]}, "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := f.s.IssueToken(done, "grove-web", TokenTTLWeb)
	if err != nil {
		t.Fatalf("session after the second step: %v", err)
	}
	// ...are not forgiven by an external sign-in, which proved no password.
	if n := f.failures(f.alice); n != 2 {
		t.Errorf("password failures after external sign-in: %d, want 2", n)
	}
	// The session records the account: disconnecting it ends the session.
	as, _ := f.s.ExternalAccounts(f.alice)
	f.s.DisconnectExternal(f.alice, as[0].ID)
	if _, err := f.s.UserForToken(tok); err == nil {
		t.Error("session survived disconnect")
	}

	// Disconnecting during the second step ends that sign-in.
	f.s.ConnectExternal(f.alice, pw, aliceGoogle)
	u, _ = f.s.ExternalSignIn(aliceGoogle)
	tk, _ = f.s.BeginSecondFactor(u)
	as, _ = f.s.ExternalAccounts(f.alice)
	f.s.DisconnectExternal(f.alice, as[0].ID)
	c, _ := TOTP(secret, time.Now().Add(30*time.Second))
	if _, err := f.s.CompleteSecondFactor(tk, Factor{Code: c}, "192.0.2.1"); err != ErrSignInExpired {
		t.Fatalf("second step after disconnect: %v", err)
	}

	// Two-factor turned on after the first step was checked: no session.
	f.s.ConnectExternal(f.bob, pw, ExternalIdentity{Provider: "google", Subject: "bob"})
	ub, _ := f.s.ExternalSignIn(ExternalIdentity{Provider: "google", Subject: "bob"})
	if on, _ := f.s.SecondFactorRequired(ub); on {
		t.Fatal("bob has no two-factor")
	}
	f.enable2FA(f.bob)
	if _, err := f.s.IssueToken(ub, "grove-web", TokenTTLWeb); err != ErrSignInExpired {
		t.Fatalf("session after two-factor turned on: %v", err)
	}
}

func TestDisconnectAllExternal(t *testing.T) {
	f := setup(t)
	f.s.ConnectExternal(f.alice, pw, aliceGoogle)
	f.s.ConnectExternal(f.alice, pw, aliceMS)
	if _, err := f.s.DisconnectAllExternal(f.bob, "alice", ""); err == nil {
		t.Fatal("non-administrator disconnected accounts")
	}
	if _, err := f.s.DisconnectAllExternal(f.admin, "alice", "github"); code(err) != "bad_request" {
		t.Fatalf("unknown provider: %v", err)
	}
	if _, err := f.s.DisconnectAllExternal(f.admin, "nobody", ""); code(err) != "not_found" {
		t.Fatalf("unknown user: %v", err)
	}
	gone, err := f.s.DisconnectAllExternal(System, "alice", "microsoft")
	if err != nil || len(gone) != 1 || gone[0].Provider != "microsoft" {
		t.Fatalf("disconnect microsoft: %+v %v", gone, err)
	}
	gone, err = f.s.DisconnectAllExternal(f.admin, "alice", "")
	if err != nil || len(gone) != 1 || gone[0].Provider != "google" {
		t.Fatalf("disconnect all: %+v %v", gone, err)
	}
	before := len(f.actions("alice"))
	if gone, err := f.s.DisconnectAllExternal(f.admin, "alice", ""); err != nil || len(gone) != 0 {
		t.Fatalf("nothing left: %+v %v", gone, err)
	}
	if got := f.actions("alice"); len(got) != before {
		t.Errorf("audited a disconnect of nothing: %v", got[before:])
	}
	if got := f.actions("alice"); strings.Count(strings.Join(got, " "), "user.external_disconnect") != 2 {
		t.Errorf("audit %v", got)
	}
}

func TestExternalAccountsTableIsRequiredOnceCreated(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.db.Exec("DROP TABLE external_accounts")
	s.Close()
	if _, err := OpenExisting(dir); err == nil || !strings.Contains(err.Error(), "external_accounts") {
		t.Fatalf("restore missing external_accounts accepted: %v", err)
	}
	// A repository from before external accounts upgrades.
	s, _ = Open(dir)
	s.db.Exec("DROP TABLE external_accounts")
	s.db.Exec("DELETE FROM meta WHERE key = 'external_accounts'")
	s.Close()
	s, err = OpenExisting(dir)
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	defer s.Close()
	u, _ := s.CreateUser(nil, "pat", "Pat One", "pat@example.org", pw, RoleProgrammer)
	if _, err := s.ConnectExternal(u, pw, aliceGoogle); err != nil {
		t.Fatalf("connect after upgrade: %v", err)
	}
}

// failures counts u's failed sign-ins at the sign-in form.
func (f *fixture) failures(u *User) int {
	var n int
	f.s.db.QueryRow("SELECT COUNT(*) FROM auth_failures WHERE user_id = ? AND scope = ?", u.ID, scopeSignIn).Scan(&n)
	return n
}

// TestExternalEmailKeptAtSession: the provider's address is stored only once
// the sign-in gets its session, through the second step too.
func TestExternalEmailKeptAtSession(t *testing.T) {
	f := setup(t)
	f.s.ConnectExternal(f.alice, pw, aliceGoogle)
	_, codes := f.enable2FA(f.alice)
	moved := aliceGoogle
	moved.Email = "alice.moved@gmail.com"
	u, _ := f.s.ExternalSignIn(moved)
	if as, _ := f.s.ExternalAccounts(f.alice); as[0].Email != aliceGoogle.Email {
		t.Fatalf("email changed before the second step: %s", as[0].Email)
	}
	tk, _ := f.s.BeginSecondFactor(u)
	done, err := f.s.CompleteSecondFactor(tk, Factor{Code: codes[0]}, "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.IssueToken(done, "grove-web", TokenTTLWeb); err != nil {
		t.Fatal(err)
	}
	if as, _ := f.s.ExternalAccounts(f.alice); as[0].Email != moved.Email {
		t.Fatalf("email after the session: %s", as[0].Email)
	}
	// Reconnecting without an address keeps the one there is.
	if a, _ := f.s.ConnectExternal(f.alice, pw, ExternalIdentity{Provider: "google", Subject: aliceGoogle.Subject}); a.Email != moved.Email {
		t.Fatalf("reconnect cleared the email: %q", a.Email)
	}
}
