package store

import (
	"testing"

	"github.com/ryanbarlow97/willow/core"
)

// The tests here replace a password while another request is between
// checking the old one and acting on it: the passwordChecked hook runs at
// that moment, as an administrator's reset or a second change could.

const resetTo = "an administrator's new passphrase"

// onceAfterCheck runs fn the next time a password check succeeds.
func (f *fixture) onceAfterCheck(fn func()) {
	f.s.passwordChecked = func() {
		f.s.passwordChecked = nil
		fn()
	}
}

func (f *fixture) resetAliceAfterCheck() {
	f.onceAfterCheck(func() {
		if err := f.s.ResetPassword(f.admin, "alice", resetTo); err != nil {
			f.t.Fatal(err)
		}
	})
}

// TestResetDuringSignIn: a sign-in whose password was checked against the
// hash an administrator then replaced gets no session.
func TestResetDuringSignIn(t *testing.T) {
	f := setup(t)
	f.resetAliceAfterCheck()
	u, err := f.s.Authenticate("alice", pw, "192.0.2.1")
	if err == ErrSignInExpired {
		return // refused outright: also fine
	}
	if err != nil {
		t.Fatal(err)
	}
	tok, err := f.s.IssueToken(u, "grove-web", webTTL)
	if err != ErrSignInExpired {
		t.Fatalf("session issued for the old password: %v", err)
	}
	if _, err := f.s.UserForToken(tok); err == nil {
		t.Fatal("old password's session works")
	}
	// The new password still signs in.
	u, err = f.s.Authenticate("alice", resetTo, "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.IssueToken(u, "grove-web", webTTL); err != nil {
		t.Fatal(err)
	}
}

// TestResetDuringPasswordChange: a user's change checked against the old
// password does not overwrite an administrator's reset.
func TestResetDuringPasswordChange(t *testing.T) {
	f := setup(t)
	f.resetAliceAfterCheck()
	err := f.s.SetPassword(f.alice, pw, "alice's own new passphrase", "")
	if err == nil || err.(*core.Error).Code != "invalid_state" {
		t.Fatalf("change over a reset: %v", err)
	}
	if _, err := f.s.Authenticate("alice", "alice's own new passphrase", "192.0.2.1"); err == nil {
		t.Fatal("the change overwrote the reset")
	}
	if _, err := f.s.Authenticate("alice", resetTo, "192.0.2.1"); err != nil {
		t.Fatalf("reset password lost: %v", err)
	}
	if got := f.actions("alice"); contains(got, "user.password") {
		t.Fatalf("audit records a change that did not happen: %v", got)
	}
}

// TestConcurrentPasswordChanges: of two changes made with the same current
// password, only the first to commit succeeds.
func TestConcurrentPasswordChanges(t *testing.T) {
	f := setup(t)
	const first, second = "the first new passphrase", "the second new passphrase"
	f.onceAfterCheck(func() {
		if err := f.s.SetPassword(f.alice, pw, first, ""); err != nil {
			f.t.Fatal(err)
		}
	})
	if err := f.s.SetPassword(f.alice, pw, second, ""); err == nil || err.(*core.Error).Code != "invalid_state" {
		t.Fatalf("both changes succeeded: %v", err)
	}
	if _, err := f.s.Authenticate("alice", second, "192.0.2.1"); err == nil {
		t.Fatal("the later change overwrote the first")
	}
	if _, err := f.s.Authenticate("alice", first, "192.0.2.1"); err != nil {
		t.Fatalf("first change lost: %v", err)
	}
}

// TestResetDuringConfirmedChange: a change that a server built on Willow
// makes on the strength of a password check is refused in its own
// transaction when a reset landed during the check.
func TestResetDuringConfirmedChange(t *testing.T) {
	f := setup(t)
	f.resetAliceAfterCheck()
	u, err := f.s.ConfirmPassword(f.alice, pw)
	if err != nil {
		t.Fatal(err)
	}
	err = f.s.Update(func(t *Tx) error {
		if err := t.StillSignedIn(u); err != nil {
			return err
		}
		return t.Audit(u, "test.change", u.Username, map[string]any{})
	})
	if err != ErrSignInExpired {
		t.Fatalf("a change confirmed with the replaced password: %v", err)
	}
	if got := f.actions("alice"); contains(got, "test.change") {
		t.Fatalf("audit records a change that did not happen: %v", got)
	}
	if _, err := f.s.Current(u); err != ErrSignInExpired {
		t.Fatalf("Current of a user bound to the replaced password: %v", err)
	}
}

// TestResetDuringOwnEmailChange: an administrator's own address is not
// changed with a password that another administrator has just reset.
func TestResetDuringOwnEmailChange(t *testing.T) {
	f := setup(t)
	other, err := f.s.CreateUser(f.admin, "root", "Root Example", "root@example.org", pw, RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	f.onceAfterCheck(func() {
		if err := f.s.ResetPassword(other, "admin", resetTo); err != nil {
			f.t.Fatal(err)
		}
	})
	if err := f.s.SetOwnEmail(f.admin, pw, "mallory@example.org"); err != ErrSignInExpired {
		t.Fatalf("own email changed with the replaced password: %v", err)
	}
	if u, _ := f.s.UserByName("admin"); u.Email != "admin@example.org" {
		t.Fatalf("email %s", u.Email)
	}
}
