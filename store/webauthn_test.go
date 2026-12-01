package store

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ryanbarlow97/willow/core"
	"github.com/ryanbarlow97/willow/store/webauthntest"
)

var testRP = RelyingParty{ID: "grove.example.org", Origin: "https://grove.example.org"}

// TestCBORDecode checks the decoder against RFC 8949 appendix A examples of
// the types WebAuthn uses, and that it refuses what it does not support.
func TestCBORDecode(t *testing.T) {
	ok := map[string]any{
		"00": int64(0), "17": int64(23), "1818": int64(24), "1903e8": int64(1000),
		"1b000000e8d4a51000": int64(1000000000000), "20": int64(-1), "3863": int64(-100),
		"40": []byte{}, "4401020304": []byte{1, 2, 3, 4}, "6449455446": "IETF", "f4": false, "f5": true, "f6": nil,
	}
	for in, want := range ok {
		b, _ := hex.DecodeString(in)
		got, rest, err := cborDecode(b)
		if err != nil || len(rest) != 0 {
			t.Errorf("%s: %v", in, err)
			continue
		}
		if wb, isB := want.([]byte); isB {
			if !bytes.Equal(got.([]byte), wb) {
				t.Errorf("%s = %v", in, got)
			}
		} else if got != want {
			t.Errorf("%s = %#v, want %#v", in, got, want)
		}
	}
	b, _ := hex.DecodeString("a26161016162820203") // {"a": 1, "b": [2, 3]}
	v, _, err := cborDecode(b)
	m, _ := v.(map[any]any)
	if err != nil || m["a"] != int64(1) || len(m["b"].([]any)) != 2 {
		t.Errorf("map: %#v %v", v, err)
	}
	deep := bytes.Repeat([]byte{0x81}, 40)
	for _, bad := range []string{
		"", "18", "1b", "5f42010243030405ff", "9f0102ff", "bf61610161629f0203ffff", // truncated, indefinite lengths
		"a201020103",                    // duplicate key
		"a1f401",                        // a key that is neither integer nor text
		"fb3ff199999999999a",            // a float
		"1bffffffffffffffff",            // beyond int64
		"5a00010000",                    // a byte string longer than the input
		"9a00010000",                    // an array longer than the input
		hex.EncodeToString(deep) + "00", // nested too deep
	} {
		b, _ := hex.DecodeString(bad)
		if _, _, err := cborDecode(b); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

// addKey registers k for u, through the options a settings page would show.
func (f *fixture) addKey(u *User, k *webauthntest.Key) []string {
	f.t.Helper()
	opts, err := f.s.KeyRegistrationOptions(u, testRP)
	if err != nil {
		f.t.Fatal(err)
	}
	codes, err := f.s.AddSecurityKey(u, pw, "", k.Create(opts, testRP.Origin), testRP, "")
	if err != nil {
		f.t.Fatal(err)
	}
	return codes
}

// signIn runs a sign-in's second step with k.
func (f *fixture) keySignIn(u *User, k *webauthntest.Key) (*User, error) {
	tk, err := f.s.BeginSecondFactor(u)
	if err != nil {
		f.t.Fatal(err)
	}
	opts, err := f.s.SignInKeyOptions(tk, testRP)
	if err != nil || opts == "" {
		f.t.Fatalf("sign-in options: %q %v", opts, err)
	}
	return f.s.CompleteSecondFactor(tk, Factor{Assertion: k.Get(opts, testRP.Origin), RP: testRP}, "192.0.2.1")
}

func TestSecurityKeySignIn(t *testing.T) {
	for _, alg := range []int{-7, -8, -257} {
		f := setup(t)
		a := f.alice
		k := webauthntest.New(alg)
		keep, _ := f.s.IssueToken(a, "this browser", TokenTTLWeb)
		other, _ := f.s.IssueToken(a, "another browser", TokenTTLWeb)
		opts, _ := f.s.KeyRegistrationOptions(a, testRP)
		if !strings.Contains(opts, `"attestation":"none"`) || !strings.Contains(opts, `"id":"grove.example.org"`) {
			t.Fatalf("registration options %s", opts)
		}
		if _, err := f.s.AddSecurityKey(a, "wrong", "", k.Create(opts, testRP.Origin), testRP, keep); err == nil {
			t.Fatal("key added with a wrong password")
		}
		opts, _ = f.s.KeyRegistrationOptions(a, testRP)
		codes, err := f.s.AddSecurityKey(a, pw, "  Blue   YubiKey ", k.Create(opts, testRP.Origin), testRP, keep)
		if err != nil || len(codes) != RecoveryCodes {
			t.Fatalf("alg %d: add: %v, %d codes", alg, err, len(codes))
		}
		if u, _ := f.s.UserForToken(other); u != nil {
			t.Fatal("another session survived turning two-factor on")
		}
		if u, _ := f.s.UserForToken(keep); u == nil {
			t.Fatal("the session that added the key was signed out")
		}
		st, _ := f.s.TwoFactorStatus(a)
		if !st.Enabled || st.App || len(st.Keys) != 1 || st.Keys[0].Title != "Blue YubiKey" || st.RecoveryCodes != RecoveryCodes {
			t.Fatalf("status %+v", st)
		}
		if on, _ := f.s.SecondFactorRequired(a); !on {
			t.Fatal("a security key did not turn two-factor on")
		}
		if u, err := f.keySignIn(a, k); err != nil || u.ID != a.ID {
			t.Fatalf("alg %d: sign in: %v", alg, err)
		}
		if st, _ := f.s.TwoFactorStatus(a); st.Keys[0].LastUsedAt == "" {
			t.Fatal("last use not recorded")
		}
		// A second key adds no recovery codes.
		if codes := f.addKey(a, webauthntest.New(-7)); codes != nil {
			t.Fatal("new recovery codes for a second key")
		}
		got := f.actions("alice")
		for _, want := range []string{"user.2fa_enable", "user.2fa_key_add", "auth.2fa"} {
			if !contains(got, want) {
				t.Errorf("audit %v lacks %s", got, want)
			}
		}
	}
}

func TestSecurityKeyRefusals(t *testing.T) {
	f := setup(t)
	a := f.alice
	k := webauthntest.New(-7)
	f.addKey(a, k)
	try := func(name string, mk func(o webauthntest.Options) string) {
		t.Helper()
		tk, _ := f.s.BeginSecondFactor(a)
		opts, _ := f.s.SignInKeyOptions(tk, testRP)
		_, err := f.s.CompleteSecondFactor(tk, Factor{Assertion: mk(webauthntest.ParseOptions(opts)), RP: testRP}, "192.0.2.1")
		if err == nil {
			t.Errorf("%s accepted", name)
		}
		f.s.clearAccountFailures(a.ID, scopeSignIn)
	}
	try("another origin", func(o webauthntest.Options) string {
		return k.GetWith(o.RPID, webauthntest.ClientData("webauthn.get", o.Challenge, "https://evil.example"))
	})
	try("another RP ID", func(o webauthntest.Options) string {
		return k.GetWith("evil.example", webauthntest.ClientData("webauthn.get", o.Challenge, testRP.Origin))
	})
	try("another challenge", func(o webauthntest.Options) string {
		return k.GetWith(o.RPID, webauthntest.ClientData("webauthn.get", "AAAA", testRP.Origin))
	})
	try("a registration's client data", func(o webauthntest.Options) string {
		return k.GetWith(o.RPID, webauthntest.ClientData("webauthn.create", o.Challenge, testRP.Origin))
	})
	try("a key not registered", func(o webauthntest.Options) string {
		return webauthntest.New(-7).GetWith(o.RPID, webauthntest.ClientData("webauthn.get", o.Challenge, testRP.Origin))
	})
	b := webauthntest.New(-7)
	f.addKey(f.bob, b)
	try("bob's key", func(o webauthntest.Options) string {
		return b.GetWith(o.RPID, webauthntest.ClientData("webauthn.get", o.Challenge, testRP.Origin))
	})
	try("no user presence", func(o webauthntest.Options) string {
		k.Flags = 0x04
		defer func() { k.Flags = 0 }()
		return k.GetWith(o.RPID, webauthntest.ClientData("webauthn.get", o.Challenge, testRP.Origin))
	})
	try("a counter that went back", func(o webauthntest.Options) string {
		k.SignCount = 0
		return k.GetWith(o.RPID, webauthntest.ClientData("webauthn.get", o.Challenge, testRP.Origin))
	})
	k.SignCount = 100
	try("garbage", func(webauthntest.Options) string { return `{"id":"AAAA","signature":"!!"}` })

	// A signature answers its challenge once.
	tk, _ := f.s.BeginSecondFactor(a)
	opts, _ := f.s.SignInKeyOptions(tk, testRP)
	sig := k.Get(opts, testRP.Origin)
	f.s.CompleteSecondFactor(tk, Factor{Code: "000000"}, "192.0.2.1")
	if _, err := f.s.CompleteSecondFactor(tk, Factor{Assertion: sig, RP: testRP}, "192.0.2.1"); err != nil {
		t.Fatalf("a wrong code used up the key's challenge: %v", err)
	}
	f.s.clearAccountFailures(a.ID, scopeSignIn)
	tk, _ = f.s.BeginSecondFactor(a)
	if _, err := f.s.CompleteSecondFactor(tk, Factor{Assertion: sig, RP: testRP}, "192.0.2.1"); err == nil {
		t.Fatal("a signature was replayed")
	}
	// Keys without a counter (always 0) keep working.
	n := webauthntest.New(-8)
	n.NoCounter = true
	f.addKey(f.carol, n)
	for range 2 {
		if _, err := f.keySignIn(f.carol, n); err != nil {
			t.Fatalf("counterless key: %v", err)
		}
	}
	// Registration is refused for another site, for a stale challenge, and
	// for a key already registered.
	opts, _ = f.s.KeyRegistrationOptions(f.vic, testRP)
	o := webauthntest.ParseOptions(opts)
	v := webauthntest.New(-7)
	if _, err := f.s.AddSecurityKey(f.vic, pw, "", v.CreateWith(o.RP.ID, webauthntest.ClientData("webauthn.create", o.Challenge, "https://evil.example")), testRP, ""); err == nil {
		t.Fatal("registered from another origin")
	}
	if _, err := f.s.AddSecurityKey(f.vic, pw, "", v.Create(opts, testRP.Origin), testRP, ""); err == nil {
		t.Fatal("registered with a used challenge")
	}
	opts, _ = f.s.KeyRegistrationOptions(f.vic, testRP)
	if _, err := f.s.AddSecurityKey(f.vic, pw, "", k.Create(opts, testRP.Origin), testRP, ""); err == nil {
		t.Fatal("alice's key registered to vic")
	}
	if on, _ := f.s.SecondFactorRequired(f.vic); on {
		t.Fatal("a refused registration turned two-factor on")
	}
}

// TestSecurityKeyThrottle: wrong signatures count against the account's
// sign-in allowance, like wrong codes.
func TestSecurityKeyThrottle(t *testing.T) {
	f := setup(t)
	k := webauthntest.New(-7)
	f.addKey(f.alice, k)
	// A forgery: the right credential ID and request, signed by another key.
	forged := webauthntest.New(-7)
	forged.ID, forged.SignCount = k.ID, 100
	tk, _ := f.s.BeginSecondFactor(f.alice)
	var err error
	for range MaxFailures {
		opts, _ := f.s.SignInKeyOptions(tk, testRP)
		_, err = f.s.CompleteSecondFactor(tk, Factor{Assertion: forged.Get(opts, testRP.Origin), RP: testRP}, "192.0.2.1")
	}
	if e, ok := err.(*core.Error); !ok || e.Code != CodeTooManyAttempts {
		t.Fatalf("not locked: %v", err)
	}
	if _, err := f.s.SignInKeyOptions(tk, testRP); err != ErrSignInExpired {
		t.Fatalf("sign-in survived the lockout: %v", err)
	}
	if got := f.actions("alice"); !contains(got, "auth.2fa_failure") || !contains(got, "auth.lockout") {
		t.Fatalf("audit %v", got)
	}
}

func TestSecurityKeyManagement(t *testing.T) {
	f := setup(t)
	a := f.alice
	k1, k2 := webauthntest.New(-7), webauthntest.New(-8)
	codes := f.addKey(a, k1)
	f.addKey(a, k2)
	st, _ := f.s.TwoFactorStatus(a)
	id1, id2 := st.Keys[0].ID, st.Keys[1].ID
	if err := f.s.RenameSecurityKey(a, id1, "Desk key"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RenameSecurityKey(f.bob, id1, "Mine now"); err == nil {
		t.Fatal("bob renamed alice's key")
	}
	if err := f.s.RenameSecurityKey(a, id1, strings.Repeat("x", 101)); err == nil {
		t.Fatal("long name accepted")
	}
	// Removing a key needs the password and a second factor: a code or a
	// key's signature answering the in-session challenge.
	if _, err := f.s.RemoveSecurityKey(a, id1, pw, Factor{}); err == nil {
		t.Fatal("removed without a second factor")
	}
	if _, err := f.s.RemoveSecurityKey(a, id1, "wrong", Factor{Code: codes[0]}); err == nil {
		t.Fatal("removed with a wrong password")
	}
	opts, _ := f.s.KeyAssertionOptions(a, testRP)
	if _, err := f.s.RemoveSecurityKey(a, id1, pw, Factor{Assertion: k2.Get(opts, testRP.Origin), RP: testRP}); err != nil {
		t.Fatalf("remove with a key: %v", err)
	}
	if st, _ := f.s.TwoFactorStatus(a); len(st.Keys) != 1 || !st.Enabled {
		t.Fatalf("after removing one: %+v", st)
	}
	// Adding an app beside a key keeps the recovery codes and the sessions.
	other, _ := f.s.IssueToken(a, "another browser", TokenTTLWeb)
	secret, _ := f.s.BeginTwoFactor(a)
	code, _ := TOTP(secret, time.Now())
	if fresh, err := f.s.EnableTwoFactor(a, pw, code, ""); err != nil || fresh != nil {
		t.Fatalf("app beside a key: %v, %d codes", err, len(fresh))
	}
	if u, _ := f.s.UserForToken(other); u == nil {
		t.Fatal("adding the app beside a key signed other sessions out")
	}
	// The last key goes, but the app keeps two-factor on.
	if off, err := f.s.RemoveSecurityKey(a, id2, pw, Factor{Code: codes[1]}); err != nil || off {
		t.Fatalf("remove last key with the app on: %v %v", off, err)
	}
	if st, _ := f.s.TwoFactorStatus(a); !st.Enabled || !st.App || st.RecoveryCodes != RecoveryCodes-1 {
		t.Fatalf("app only: %+v", st)
	}
	// Removing the app, the last factor, turns two-factor off.
	if off, err := f.s.RemoveAuthenticatorApp(a, pw, Factor{Code: codes[2]}); err != nil || !off {
		t.Fatalf("remove app: %v %v", off, err)
	}
	if st, _ := f.s.TwoFactorStatus(a); st.Enabled || st.RecoveryCodes != 0 {
		t.Fatalf("after the last factor: %+v", st)
	}
	var left int
	f.s.db.QueryRow("SELECT COUNT(*) FROM recovery_codes WHERE user_id = ?", a.ID).Scan(&left)
	if left != 0 {
		t.Fatalf("%d recovery codes left with two-factor off", left)
	}
	got := f.actions("alice")
	for _, want := range []string{"user.2fa_key_rename", "user.2fa_key_remove", "user.2fa_app_remove", "user.2fa_disable"} {
		if !contains(got, want) {
			t.Errorf("audit %v lacks %s", got, want)
		}
	}

	// Turning two-factor off, and an administrator's reset, remove keys too.
	f.addKey(f.bob, webauthntest.New(-7))
	opts, _ = f.s.KeyAssertionOptions(f.bob, testRP)
	if opts == "" {
		t.Fatal("no assertion options for a user with a key")
	}
	codes = f.addKey(f.carol, webauthntest.New(-7))
	if err := f.s.DisableTwoFactor(f.carol, pw, Factor{Code: codes[0]}); err != nil {
		t.Fatal(err)
	}
	if on, _ := f.s.SecondFactorRequired(f.carol); on {
		t.Fatal("still on after turning off")
	}
	if err := f.s.ResetTwoFactor(f.alice, "bob"); err == nil {
		t.Fatal("a programmer reset two-factor")
	}
	if err := f.s.ResetTwoFactor(f.admin, "bob"); err != nil {
		t.Fatal(err)
	}
	if st, _ := f.s.TwoFactorStatus(f.bob); st.Enabled || len(st.Keys) != 0 {
		t.Fatalf("after reset: %+v", st)
	}
	if err := f.s.ResetTwoFactor(f.admin, "bob"); err == nil {
		t.Fatal("reset of a user without two-factor")
	}
}

// TestUpgradeAddsSecurityKeys opens a repository from before security keys,
// and refuses a restore that lost them.
func TestUpgradeAddsSecurityKeys(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.CreateUser(nil, "pat", "Pat One", "pat@example.org", pw, RoleProgrammer)
	s.db.Exec("DROP TABLE security_keys")
	s.Close()
	if _, err := OpenExisting(dir); err == nil || !strings.Contains(err.Error(), "security_keys") {
		t.Fatalf("restore missing security keys accepted: %v", err)
	}
	s, _ = Open(dir)
	s.db.Exec("DROP TABLE security_keys")
	s.db.Exec("DELETE FROM meta WHERE key = 'security_keys'")
	s.Close()
	if s, err = OpenExisting(dir); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	defer s.Close()
	f := &fixture{t: t, s: s}
	pat, _ := s.UserByName("pat")
	f.addKey(pat, webauthntest.New(-7))
	if on, _ := s.SecondFactorRequired(pat); !on {
		t.Fatal("security key after upgrade")
	}
}

// TestResetDuringKeySignIn: a reset landing while a key signature is being
// checked ends the sign-in without recording the key's use.
func TestResetDuringKeySignIn(t *testing.T) {
	f := setup(t)
	k := webauthntest.New(-7)
	f.addKey(f.alice, k)
	u, err := f.s.Authenticate("alice", pw, "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	tk, _ := f.s.BeginSecondFactor(u)
	opts, _ := f.s.SignInKeyOptions(tk, testRP)
	f.resetAliceAfterCheck()
	if _, err := f.s.CompleteSecondFactor(tk, Factor{Assertion: k.Get(opts, testRP.Origin), RP: testRP}, "192.0.2.1"); err != ErrSignInExpired {
		t.Fatalf("old password's sign-in completed: %v", err)
	}
	if st, _ := f.s.TwoFactorStatus(f.alice); st.Keys[0].LastUsedAt != "" {
		t.Fatal("the key's use was recorded for a refused sign-in")
	}
}

// TestStaleSettingsChallenge: a settings page left open past its challenge,
// or replaced by a newer page, is refused without counting as a wrong
// second factor, and leaves the newer page's challenge working.
func TestStaleSettingsChallenge(t *testing.T) {
	f := setup(t)
	k := webauthntest.New(-7)
	f.addKey(f.alice, k)
	st, _ := f.s.TwoFactorStatus(f.alice)
	codes, _ := f.s.RegenerateRecoveryCodes(f.alice, pw, Factor{Code: "x"}) // a wrong code: counted
	if codes != nil {
		t.Fatal("codes for a wrong code")
	}
	stale := func(what string, err error) {
		t.Helper()
		if e, ok := err.(*core.Error); !ok || e.Code != "invalid_state" {
			t.Fatalf("%s: %v", what, err)
		}
	}
	opts, _ := f.s.KeyAssertionOptions(f.alice, testRP)
	for _, c := range f.s.waChallenges {
		c.expires = time.Now().Add(-time.Second)
	}
	_, err := f.s.RemoveSecurityKey(f.alice, st.Keys[0].ID, pw, Factor{Assertion: k.Get(opts, testRP.Origin), RP: testRP})
	stale("expired page", err)
	// Two pages share the live challenge; once one answers it, the other is
	// out of date, and a page opened after that gets a new one.
	first, _ := f.s.KeyAssertionOptions(f.alice, testRP)
	second, _ := f.s.KeyAssertionOptions(f.alice, testRP)
	if first != second {
		t.Fatal("opening a page replaced another page's challenge")
	}
	var n int
	f.s.db.QueryRow("SELECT COUNT(*) FROM auth_failures WHERE user_id = ? AND scope = ?", f.alice.ID, scopeSession).Scan(&n)
	if n != 1 {
		t.Fatalf("%d failures counted, want only the wrong code's", n)
	}
	if _, err := f.s.RegenerateRecoveryCodes(f.alice, pw, Factor{Assertion: k.Get(first, testRP.Origin), RP: testRP}); err != nil {
		t.Fatalf("first page: %v", err)
	}
	_, err = f.s.RegenerateRecoveryCodes(f.alice, pw, Factor{Assertion: k.Get(second, testRP.Origin), RP: testRP})
	stale("answered challenge", err)
	f.s.db.QueryRow("SELECT COUNT(*) FROM auth_failures WHERE user_id = ? AND scope = ?", f.alice.ID, scopeSession).Scan(&n)
	if n != 0 {
		t.Fatalf("%d failures counted after a success", n)
	}
	third, _ := f.s.KeyAssertionOptions(f.alice, testRP)
	if third == first {
		t.Fatal("an answered challenge was offered again")
	}
}

// TestResetAllKeepsSecurityKeys: resetting everyone's two-factor after the
// secret key is lost removes the authenticator apps it encrypted, but not
// security keys, which need no secret key, or their users' recovery codes.
func TestResetAllKeepsSecurityKeys(t *testing.T) {
	f := setup(t)
	f.enable2FA(f.alice) // app only: off
	f.enable2FA(f.carol) // app and key: keeps the key
	f.addKey(f.carol, webauthntest.New(-7))
	f.addKey(f.vic, webauthntest.New(-8)) // key only: untouched
	dir := f.s.dir
	f.s.Close()
	os.Remove(filepath.Join(dir, SecretKeyName))
	s, err := OpenExisting(dir, WithoutSecretKey())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	off, kept, err := s.ResetAllTwoFactor(System)
	if err != nil || strings.Join(off, ",") != "alice" || strings.Join(kept, ",") != "carol" {
		t.Fatalf("reset all: off %v, kept %v, %v", off, kept, err)
	}
	for name, want := range map[string]bool{"alice": false, "carol": true, "vic": true} {
		u, _ := s.UserByName(name)
		st, _ := s.TwoFactorStatus(u)
		if st.Enabled != want || st.App || (want && (len(st.Keys) != 1 || st.RecoveryCodes != RecoveryCodes)) {
			t.Errorf("%s after reset: %+v", name, st)
		}
	}
}
