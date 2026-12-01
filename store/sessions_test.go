package store

import (
	"strings"
	"testing"
)

func TestPasswordPolicy(t *testing.T) {
	f := setup(t)
	for _, bad := range []string{"password", "PassWord1", "qwertyuiop", "iloveyou12", "12345678"} {
		if _, err := f.s.CreateUser(nil, "dana", "Dana Example", "dana@example.org", bad, RoleProgrammer); err == nil || !strings.Contains(err.Error(), "most commonly used") {
			t.Errorf("common password %q: %v", bad, err)
		}
	}
	for _, own := range []string{"dana.long", "DANA.LONG@example.org", "dana.long@EXAMPLE.ORG", "Dana Longname", "danalongname"} {
		if _, err := f.s.CreateUser(nil, "dana.long", "Dana Longname", "dana.long@example.org", own, RoleProgrammer); err == nil || !strings.Contains(err.Error(), "user name, name or email") {
			t.Errorf("own name %q: %v", own, err)
		}
	}
	if _, err := f.s.CreateUser(nil, "dana", "Dana Example", "dana@example.org", "dana-river-stones", RoleProgrammer); err != nil {
		t.Fatalf("a good password was refused: %v", err)
	}
	keep, _ := f.s.IssueToken(f.bob, "here", TokenTTLWeb)
	for _, bad := range []string{"bob@example.org", "Bob Example", "Password123", "BobExample"} {
		if err := f.s.SetPassword(f.bob, pw, bad, keep); err == nil {
			t.Errorf("SetPassword accepted %q", bad)
		}
	}
	if err := f.s.SetPassword(f.bob, pw, "bob-at-the-river", keep); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"bob@example.org", "letmein123"} {
		if err := f.s.ResetPassword(f.admin, "bob", bad); err == nil {
			t.Errorf("ResetPassword accepted %q", bad)
		}
	}
	if len(commonPasswords()) != 10000 {
		t.Fatalf("the common password list has %d entries", len(commonPasswords()))
	}
}

func TestSessions(t *testing.T) {
	f := setup(t)
	here, _ := f.s.IssueToken(f.alice, "grove-web", TokenTTLWeb)
	other, _ := f.s.IssueToken(f.alice, "grove-web", TokenTTLWeb)
	key := newSigner(t)
	k, _ := f.s.AddSSHKey(f.alice, f.alice, "Laptop", pubLine(key))
	u, kk, err := f.sshLogin(key, "h", "h")
	if err != nil {
		t.Fatal(err)
	}
	wlw, _, _ := f.s.IssueKeyToken(u, kk, "wlw@laptop")
	bobs, _ := f.s.IssueToken(f.bob, "grove-web", TokenTTLWeb)

	xs, err := f.s.Sessions(f.alice, here)
	if err != nil || len(xs) != 3 {
		t.Fatalf("sessions: %v %+v", err, xs)
	}
	ids := map[string]Session{}
	current := 0
	for _, x := range xs {
		ids[x.ID] = x
		if x.Current {
			current++
		}
		if len(x.ID) != 20 || strings.Contains(here+other+wlw, x.ID) {
			t.Fatalf("bad session id %q", x.ID)
		}
	}
	if current != 1 || len(ids) != 3 || xs[0].Label != "wlw@laptop" || xs[0].KeyID != k.ID || xs[0].KeyTitle != "Laptop" || xs[0].KeyFingerprint != k.Fingerprint {
		t.Fatalf("sessions: %+v", xs)
	}

	// Another user's session cannot be revoked by its id.
	bx, _ := f.s.Sessions(f.bob, bobs)
	if _, err := f.s.RevokeSession(f.alice, bx[0].ID); err == nil {
		t.Fatal("revoked another user's session")
	}
	if _, err := f.s.UserForToken(bobs); err != nil {
		t.Fatal(err)
	}

	// Revoke the wlw token by id.
	gone, err := f.s.RevokeSession(f.alice, xs[0].ID)
	if err != nil || gone.Label != "wlw@laptop" {
		t.Fatalf("revoke: %v %+v", err, gone)
	}
	if _, err := f.s.UserForToken(wlw); err == nil {
		t.Fatal("revoked token still works")
	}
	if _, err := f.s.RevokeSession(f.alice, xs[0].ID); err == nil {
		t.Fatal("revoked twice")
	}

	// Sign out everywhere else keeps only this session.
	f.s.IssueKeyToken(u, kk, "wlw@laptop")
	if n, err := f.s.RevokeOtherSessions(f.alice, here); err != nil || n != 2 {
		t.Fatalf("revoke others: %d %v", n, err)
	}
	if _, err := f.s.UserForToken(here); err != nil {
		t.Fatal("this session was signed out")
	}
	if _, err := f.s.UserForToken(other); err == nil {
		t.Fatal("other session survived")
	}
	if _, err := f.s.UserForToken(bobs); err != nil {
		t.Fatal("another user's session was signed out")
	}
	if n, _ := f.s.RevokeOtherSessions(f.alice, here); n != 0 {
		t.Fatalf("second revoke-others ended %d", n)
	}

	evs, _ := f.s.Audit(AuditQuery{User: "alice", Limit: 100})
	var actions []string
	for _, e := range evs {
		if strings.HasPrefix(e.Action, "token.revoke") {
			actions = append(actions, e.Action+" "+string(e.Detail))
		}
	}
	if len(actions) != 2 || !strings.Contains(actions[0], "token.revoke_others") || !strings.Contains(actions[1], `"label":"wlw@laptop"`) ||
		!strings.Contains(actions[1], k.Fingerprint) {
		t.Fatalf("audit: %q", actions)
	}
}
