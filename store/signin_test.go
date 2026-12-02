package store

import (
	"errors"
	"strings"
	"testing"
)

func (f *fixture) failures(u *User, scope string) int {
	f.t.Helper()
	n, err := f.s.count(f.s.db, accountScope{u.ID, scope})
	if err != nil {
		f.t.Fatal(err)
	}
	return n
}

// TestAuthenticateWithLeavesFailuresCounted: a right password clears nothing
// until the caller says the whole sign-in is done, so it buys no more
// guesses at the step after it; Authenticate, which has no further step,
// clears them at once.
func TestAuthenticateWithLeavesFailuresCounted(t *testing.T) {
	f := setup(t)
	for range 2 {
		f.s.Authenticate("alice", "wrong", "192.0.2.1")
	}
	u, scope, err := f.s.AuthenticateWith("alice", pw, "192.0.2.1", nil)
	if err != nil || scope != ScopeSignIn || u.Username != "alice" {
		t.Fatalf("AuthenticateWith = %v, %q, %v", u, scope, err)
	}
	if n := f.failures(f.alice, ScopeSignIn); n != 2 {
		t.Fatalf("%d failures after a right password, want the 2 before it", n)
	}
	if err := f.s.ClearFailures(u, scope); err != nil || f.failures(f.alice, ScopeSignIn) != 0 {
		t.Fatalf("ClearFailures: %v", err)
	}
	f.s.Authenticate("alice", "wrong", "192.0.2.1")
	if _, err := f.s.Authenticate("alice", pw, "192.0.2.1"); err != nil || f.failures(f.alice, ScopeSignIn) != 0 {
		t.Fatalf("Authenticate left failures counted: %v", err)
	}
}

// TestOwnAllowance: a sign-in the caller gives an allowance of its own
// counts against that, not against the account's sign-in allowance or the
// client's, so neither a locked sign-in form nor a locked-out client stops
// it; its own allowance does.
func TestOwnAllowance(t *testing.T) {
	f := setup(t)
	asked := 0
	own := func(u *User) (string, error) {
		asked++
		if u.Username != "alice" {
			return "", nil
		}
		return "device:7", nil
	}
	// Strangers lock alice's sign-in form, and this client with it.
	for range MaxFailures {
		f.s.Authenticate("alice", "wrong", "192.0.2.1")
	}
	for i := range MaxClientFailures {
		f.s.Authenticate("nobody"+strings.Repeat("x", i), "wrong", "192.0.2.1")
	}
	if _, err := f.s.Authenticate("alice", pw, "192.0.2.1"); errCode(err) != CodeRateLimited {
		t.Fatalf("a locked-out client: %v", err)
	}
	if _, err := f.s.Authenticate("alice", pw, "192.0.2.2"); errCode(err) != CodeTooManyAttempts {
		t.Fatalf("the locked sign-in form: %v", err)
	}
	u, scope, err := f.s.AuthenticateWith("alice@example.org", pw, "192.0.2.1", own)
	if err != nil || scope != "device:7" || u.Username != "alice" {
		t.Fatalf("with its own allowance: %v, %q, %v", u, scope, err)
	}
	if f.failures(f.alice, ScopeSignIn) != MaxFailures {
		t.Fatal("a sign-in with its own allowance lifted the lockout of the sign-in form")
	}
	// Wrong passwords use the allowance up, and are recorded with it.
	for i := range MaxFailures {
		if _, _, err := f.s.AuthenticateWith("alice", "wrong", "192.0.2.3", own); errCode(err) != "unauthorized" {
			t.Fatalf("wrong password %d: %v", i, err)
		}
	}
	if _, _, err := f.s.AuthenticateWith("alice", pw, "192.0.2.3", own); errCode(err) != CodeTooManyAttempts {
		t.Fatalf("its own allowance used up: %v", err)
	}
	if f.failures(f.alice, "device:7") != MaxFailures {
		t.Fatalf("%d failures against the allowance", f.failures(f.alice, "device:7"))
	}
	if f.s.clientBlocked("192.0.2.3") || f.s.clients.size() != 1 { // only the client the strangers used
		t.Fatal("failures against an allowance of the caller's own were counted against the client")
	}
	evs, _ := f.s.Audit(AuditQuery{Target: "alice", Limit: 2})
	if evs[0].Action != "auth.lockout" || string(evs[0].Detail) != `{"allowance":"device:7","minutes":15,"scope":"sign-in"}` ||
		evs[1].Action != "auth.failure" || string(evs[1].Detail) != `{"allowance":"device:7","client":"192.0.2.3"}` {
		t.Fatalf("audit: %s %s, %s %s", evs[0].Action, evs[0].Detail, evs[1].Action, evs[1].Detail)
	}

	// The caller is asked about accounts that exist only, and the answer
	// "" keeps the usual allowances.
	asked = 0
	if _, _, err := f.s.AuthenticateWith("nobody", pw, "192.0.2.4", own); err == nil || asked != 0 {
		t.Fatalf("asked %d times about an account that does not exist: %v", asked, err)
	}
	if _, scope, err := f.s.AuthenticateWith("bob", pw, "192.0.2.4", own); err != nil || scope != ScopeSignIn || asked != 1 {
		t.Fatalf("bob: %q, %v, asked %d", scope, err, asked)
	}
	// The session allowance is never a sign-in's, and an allowance that
	// cannot be told fails the sign-in.
	if _, _, err := f.s.AuthenticateWith("bob", pw, "192.0.2.4", func(*User) (string, error) { return ScopeSession, nil }); err == nil {
		t.Fatal("a sign-in counted against the session allowance")
	}
	boom := errors.New("cannot tell")
	if _, _, err := f.s.AuthenticateWith("bob", pw, "192.0.2.4", func(*User) (string, error) { return "", boom }); err != boom {
		t.Fatalf("an allowance that cannot be told: %v", err)
	}
}

// TestAttempt: a guess at something is counted and audited when wrong, with
// the client's admission, and the allowance holds under concurrent guesses.
func TestAttempt(t *testing.T) {
	f := setup(t)
	wrong := func() (bool, error) { return false, nil }
	a := Attempt{Scope: ScopeSignIn, Actor: System, Action: "auth.2fa_failure", Reason: "the code is incorrect", Client: "192.0.2.1"}

	// A right answer and an error count as nothing.
	if err := f.s.Attempt(f.alice, a, func() (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("could not check")
	if err := f.s.Attempt(f.alice, a, func() (bool, error) { return false, boom }); err != boom {
		t.Fatal(err)
	}
	if f.failures(f.alice, ScopeSignIn) != 0 {
		t.Fatal("a right answer or an error was counted")
	}

	// A wrong one is counted, against the client admitted too.
	ad, err := f.s.Admit("192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	a.Admission = ad
	err = f.s.Attempt(f.alice, a, wrong)
	ad.Done()
	if errCode(err) != "unauthorized" || err.Error() != "the code is incorrect" {
		t.Fatalf("a wrong answer: %v", err)
	}
	evs, _ := f.s.Audit(AuditQuery{Target: "alice", Limit: 1})
	if evs[0].Action != "auth.2fa_failure" || evs[0].Username != "system" || string(evs[0].Detail) != `{"client":"192.0.2.1","reason":"the code is incorrect"}` {
		t.Fatalf("audit: %s by %s %s", evs[0].Action, evs[0].Username, evs[0].Detail)
	}
	if f.failures(f.alice, ScopeSignIn) != 1 || f.s.clients.size() != 1 {
		t.Fatalf("%d failures, %d clients counted", f.failures(f.alice, ScopeSignIn), f.s.clients.size())
	}
	// An admission given back unused costs the client nothing.
	for range 3 * MaxClientFailures {
		ad, err := f.s.Admit("192.0.2.9")
		if err != nil {
			t.Fatal(err)
		}
		ad.Done()
	}

	// Concurrent guesses cannot overrun what is left of the allowance: while
	// as many are being checked as it has left, the others are turned away
	// unchecked. The guesses are held at their check until the others have
	// been answered, so the test does not depend on which is quicker. The
	// one that uses the allowance up answers as the lockout does.
	a.Admission = nil
	const guesses, left = 4 * MaxFailures, MaxFailures - 1
	hold := make(chan struct{})
	answers := make(chan string, guesses)
	for range guesses {
		go func() {
			answers <- errCode(f.s.Attempt(f.alice, a, func() (bool, error) { <-hold; return false, nil }))
		}()
	}
	for range guesses - left {
		if c := <-answers; c != "busy" {
			t.Fatalf("a guess beyond the allowance was answered %q", c)
		}
	}
	if n := f.failures(f.alice, ScopeSignIn); n != 1 {
		t.Fatalf("%d failures counted while the guesses are being checked", n)
	}
	close(hold)
	codes := map[string]int{}
	for range left {
		codes[<-answers]++
	}
	if n := f.failures(f.alice, ScopeSignIn); n != MaxFailures {
		t.Fatalf("%d failures counted, want %d", n, MaxFailures)
	}
	// Each answers by what was counted when it looked: the last as the
	// lockout does, and one before it too if the last was counted first.
	if codes["unauthorized"]+codes[CodeTooManyAttempts] != left || codes[CodeTooManyAttempts] == 0 {
		t.Fatalf("answers: %v", codes)
	}
	if err := f.s.Attempt(f.alice, a, func() (bool, error) { t.Error("checked while locked out"); return true, nil }); errCode(err) != CodeTooManyAttempts {
		t.Fatalf("locked out: %v", err)
	}
	if got := f.countAudit("auth.lockout"); got != 1 {
		t.Fatalf("%d lockout events", got)
	}

	// A locked-out client is not admitted.
	for i := range MaxClientFailures {
		f.s.Authenticate("nobody"+strings.Repeat("x", i), "wrong", "192.0.2.5")
	}
	if _, err := f.s.Admit("192.0.2.5"); errCode(err) != CodeRateLimited {
		t.Fatalf("a locked-out client was admitted: %v", err)
	}
	// An attempt says what it counts.
	if err := f.s.Attempt(f.bob, Attempt{Scope: ScopeSession}, wrong); err == nil || f.failures(f.bob, ScopeSession) != 0 {
		t.Fatalf("an attempt with no action: %v", err)
	}
}

// TestCheckPassword: CheckPassword leaves earlier failures counted, for the
// check that follows it; ConfirmPassword clears them. Both bind the user to
// the password checked, as BindPassword does to the one they have.
func TestCheckPassword(t *testing.T) {
	f := setup(t)
	if _, err := f.s.CheckPassword(f.alice, "wrong"); errCode(err) != "unauthorized" {
		t.Fatal(err)
	}
	u, err := f.s.CheckPassword(f.alice, pw)
	if err != nil || u.Username != "alice" || f.failures(f.alice, ScopeSession) != 1 {
		t.Fatalf("CheckPassword: %v, %d failures", err, f.failures(f.alice, ScopeSession))
	}
	if f.alice.signedInWith != "" || u.signedInWith == "" {
		t.Fatal("CheckPassword binds the user it returns, not the one it was given")
	}
	c, err := f.s.ConfirmPassword(f.alice, pw)
	if err != nil || f.failures(f.alice, ScopeSession) != 0 || c.signedInWith != u.signedInWith {
		t.Fatalf("ConfirmPassword: %v, %d failures", err, f.failures(f.alice, ScopeSession))
	}
	for range MaxFailures {
		f.s.ConfirmPassword(f.alice, "wrong")
	}
	if _, err := f.s.ConfirmPassword(f.alice, pw); err == nil {
		t.Fatal("the session allowance does not hold")
	}
	if _, err := f.s.Authenticate("alice", pw, "192.0.2.1"); err != nil {
		t.Fatalf("failed checks in a session locked the sign-in form: %v", err)
	}

	b, err := f.s.BindPassword(f.bob)
	if err != nil || b.signedInWith == "" || f.bob.signedInWith != "" {
		t.Fatalf("BindPassword: %v", err)
	}
	if again, _ := f.s.BindPassword(b); again != b {
		t.Fatal("BindPassword bound a bound user again")
	}
	if cur, err := f.s.Current(b); err != nil || cur.signedInWith != b.signedInWith || cur.Email != "bob@example.org" {
		t.Fatalf("Current: %+v, %v", cur, err)
	}
	if err := f.s.SetEmail(f.admin, "bob", "robert@example.org"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetUserRole(f.admin, "bob", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if cur, err := f.s.Current(b); err != nil || cur.Email != "robert@example.org" || !cur.IsAdmin {
		t.Fatalf("Current after changes: %+v, %v", cur, err)
	}
	if err := f.s.SetPassword(f.bob, pw, "bob's new passphrase", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Current(b); err != ErrSignInExpired {
		t.Fatalf("Current after the password changed: %v", err)
	}
	if _, err := f.s.IssueToken(b, "web", webTTL); err != ErrSignInExpired {
		t.Fatalf("a token for the replaced password: %v", err)
	}
	if cur, err := f.s.Current(f.bob); err != nil || cur.signedInWith != "" {
		t.Fatalf("Current of a user bound to no password: %v", err)
	}
}
