package store

import (
	"encoding/base32"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ryanbarlow97/willow/core"
)

// TestHOTPAndTOTPVectors checks the one-time passwords against RFC 4226
// appendix D and RFC 6238 appendix B (SHA-1).
func TestHOTPAndTOTPVectors(t *testing.T) {
	key := []byte("12345678901234567890")
	hotps := []string{"755224", "287082", "359152", "969429", "338314", "254676", "287922", "162583", "399871", "520489"}
	for i, want := range hotps {
		if got := hotp(key, uint64(i), 6); got != want {
			t.Errorf("HOTP(%d) = %s, want %s", i, got, want)
		}
	}
	totps := map[int64]string{59: "94287082", 1111111109: "07081804", 1111111111: "14050471",
		1234567890: "89005924", 2000000000: "69279037", 20000000000: "65353130"}
	for at, want := range totps {
		if got := hotp(key, totpStep(time.Unix(at, 0)), 8); got != want {
			t.Errorf("TOTP(%d) = %s, want %s", at, got, want)
		}
	}
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(key)
	if got, _ := TOTP(secret, time.Unix(59, 0)); got != "287082" {
		t.Errorf("6-digit TOTP(59) = %s", got)
	}
	uri := OTPAuthURI("Grove grove.example.org", "alice@example.org", secret)
	if !strings.HasPrefix(uri, "otpauth://totp/Grove%20grove.example.org:alice@example.org?") || !strings.Contains(uri, "secret="+secret) {
		t.Errorf("otpauth URI %s", uri)
	}
}

// enable2FA turns two-factor sign-in on for u and returns its secret and
// recovery codes.
func (f *fixture) enable2FA(u *User) (string, []string) {
	f.t.Helper()
	secret, err := f.s.BeginTwoFactor(u)
	if err != nil {
		f.t.Fatal(err)
	}
	code, _ := TOTP(secret, time.Now())
	codes, err := f.s.EnableTwoFactor(u, pw, code, "")
	if err != nil {
		f.t.Fatal(err)
	}
	return secret, codes
}

func (f *fixture) actions(target string) []string {
	evs, _ := f.s.Audit(AuditQuery{Target: target, Limit: 100})
	var out []string
	for i := len(evs) - 1; i >= 0; i-- {
		out = append(out, evs[i].Action)
	}
	return out
}

func TestTwoFactorSetUp(t *testing.T) {
	f := setup(t)
	a := f.alice
	if st, _ := f.s.TwoFactorStatus(a); st.Enabled || st.Pending != "" {
		t.Fatalf("new account: %+v", st)
	}
	secret, err := f.s.BeginTwoFactor(a)
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := f.s.TwoFactorStatus(a); st.Enabled || st.Pending != secret {
		t.Fatalf("pending: %+v", st)
	}
	if on, _ := f.s.SecondFactorRequired(a); on {
		t.Fatal("an unconfirmed set-up must not be required at sign-in")
	}
	code, _ := TOTP(secret, time.Now())
	if _, err := f.s.EnableTwoFactor(a, "wrong password", code, ""); err == nil {
		t.Fatal("enabled without the password")
	}
	if _, err := f.s.EnableTwoFactor(a, pw, "000000x", ""); err == nil {
		t.Fatal("enabled with a bad code")
	}
	tok, _ := f.s.IssueToken(a, "grove-web", time.Hour)
	other, _ := f.s.IssueToken(a, "grove-web", time.Hour)
	codes, err := f.s.EnableTwoFactor(a, pw, code, tok)
	if err != nil {
		t.Fatal(err)
	}
	if len(codes) != RecoveryCodes || len(codes[0]) != 19 {
		t.Fatalf("recovery codes %v", codes)
	}
	if _, err := f.s.UserForToken(tok); err != nil {
		t.Fatal("the session that turned two-factor on was signed out")
	}
	if _, err := f.s.UserForToken(other); err == nil {
		t.Fatal("other Grove sessions survived turning two-factor on")
	}
	var stored int
	f.s.db.QueryRow("SELECT COUNT(*) FROM recovery_codes WHERE code_hash = ?", codes[0]).Scan(&stored)
	if stored != 0 {
		t.Fatal("recovery codes stored in clear")
	}
	if st, _ := f.s.TwoFactorStatus(a); !st.Enabled || st.RecoveryCodes != RecoveryCodes || st.Pending != "" {
		t.Fatalf("enabled: %+v", st)
	}
	if _, err := f.s.BeginTwoFactor(a); err == nil {
		t.Fatal("set-up restarted while on")
	}
	if got := f.actions("alice"); !contains(got, "user.2fa_enable") || !contains(got, "auth.failure") || !contains(got, "user.2fa_failure") {
		t.Fatalf("audit %v", got)
	}
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func TestTwoFactorSignIn(t *testing.T) {
	f := setup(t)
	secret, codes := f.enable2FA(f.alice)
	u, err := f.s.Authenticate("alice@example.org", pw, "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	if on, _ := f.s.SecondFactorRequired(u); !on {
		t.Fatal("second factor not required")
	}
	if on, _ := f.s.SecondFactorRequired(f.bob); on {
		t.Fatal("second factor required without two-factor on")
	}
	tk, _ := f.s.BeginSecondFactor(u)
	if pu, err := f.s.PendingSignIn(tk); err != nil || pu.ID != f.alice.ID {
		t.Fatalf("pending: %v", err)
	}
	if _, err := f.s.CompleteSecondFactor("nope", Factor{Code: "123456"}, "192.0.2.1"); err != ErrSignInExpired {
		t.Fatalf("unknown ticket: %v", err)
	}
	// The code that turned two-factor on cannot be replayed.
	var last uint64
	f.s.db.QueryRow("SELECT last_step FROM two_factor WHERE user_id = ?", f.alice.ID).Scan(&last)
	key, _ := b32.DecodeString(secret)
	used := hotp(key, last, totpDigits)
	if _, err := f.s.CompleteSecondFactor(tk, Factor{Code: used}, "192.0.2.1"); err == nil {
		t.Fatal("replayed the set-up code")
	}
	next := hotp(key, last+1, totpDigits)
	if u, err := f.s.CompleteSecondFactor(tk, Factor{Code: next}, "192.0.2.1"); err != nil || u.ID != f.alice.ID {
		t.Fatalf("next code refused: %v", err)
	}
	if _, err := f.s.CompleteSecondFactor(tk, Factor{Code: next}, "192.0.2.1"); err != ErrSignInExpired {
		t.Fatal("ticket reusable after sign-in")
	}
	// A recovery code works once, typed loosely.
	tk, _ = f.s.BeginSecondFactor(u)
	loose := " " + strings.ToUpper(strings.ReplaceAll(codes[3], "-", " ")) + " "
	if _, err := f.s.CompleteSecondFactor(tk, Factor{Code: loose}, "192.0.2.1"); err != nil {
		t.Fatalf("recovery code refused: %v", err)
	}
	tk, _ = f.s.BeginSecondFactor(u)
	if _, err := f.s.CompleteSecondFactor(tk, Factor{Code: codes[3]}, "192.0.2.1"); err == nil {
		t.Fatal("recovery code reused")
	}
	if st, _ := f.s.TwoFactorStatus(f.alice); st.RecoveryCodes != RecoveryCodes-1 {
		t.Fatalf("codes left %d", st.RecoveryCodes)
	}
	if got := f.actions("alice"); !contains(got, "auth.2fa") || !contains(got, "auth.2fa_failure") {
		t.Fatalf("audit %v", got)
	}
}

// TestTwoFactorThrottle: wrong codes use the same allowance as wrong
// passwords, and re-entering the right password does not reset it.
func TestTwoFactorThrottle(t *testing.T) {
	f := setup(t)
	_, codes := f.enable2FA(f.alice)
	for i := 0; i < MaxFailures; i++ {
		u, err := f.s.Authenticate("alice", pw, "192.0.2.1")
		if err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
		tk, _ := f.s.BeginSecondFactor(u)
		_, err = f.s.CompleteSecondFactor(tk, Factor{Code: "000000"}, "192.0.2.1")
		if err == nil {
			t.Fatal("wrong code accepted")
		}
		if i == MaxFailures-1 {
			// The code that locks the account ends the sign-in at once.
			if err.(*core.Error).Code != CodeTooManyAttempts {
				t.Fatalf("locking code: %v", err)
			}
			if _, err := f.s.PendingSignIn(tk); err == nil {
				t.Fatal("sign-in kept after lockout")
			}
		}
	}
	if _, err := f.s.Authenticate("alice", pw, "192.0.2.1"); err == nil {
		t.Fatal("password accepted while locked out")
	}
	got := f.actions("alice")
	if !contains(got, "auth.lockout") {
		t.Fatalf("audit %v", got)
	}
	// Locked out: even a right recovery code is refused, and not used up.
	tk, _ := f.s.BeginSecondFactor(f.alice)
	if _, err := f.s.CompleteSecondFactor(tk, Factor{Code: codes[0]}, "192.0.2.1"); err == nil {
		t.Fatal("signed in while locked out")
	}
	if st, _ := f.s.TwoFactorStatus(f.alice); st.RecoveryCodes != RecoveryCodes {
		t.Fatal("a recovery code was spent while locked out")
	}
}

func TestTwoFactorDisableRegenerateAndReset(t *testing.T) {
	f := setup(t)
	_, codes := f.enable2FA(f.alice)
	if err := f.s.DisableTwoFactor(f.alice, pw, Factor{Code: "000000"}); err == nil {
		t.Fatal("disabled with a wrong code")
	}
	if _, err := f.s.RegenerateRecoveryCodes(f.alice, "wrong", Factor{Code: codes[0]}); err == nil {
		t.Fatal("regenerated without the password")
	}
	fresh, err := f.s.RegenerateRecoveryCodes(f.alice, pw, Factor{Code: codes[0]})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.DisableTwoFactor(f.alice, pw, Factor{Code: codes[1]}); err == nil {
		t.Fatal("an old recovery code survived regeneration")
	}
	if err := f.s.DisableTwoFactor(f.alice, pw, Factor{Code: fresh[0]}); err != nil {
		t.Fatal(err)
	}
	if on, _ := f.s.SecondFactorRequired(f.alice); on {
		t.Fatal("still on after disabling")
	}
	if err := f.s.DisableTwoFactor(f.alice, pw, Factor{Code: fresh[1]}); err == nil {
		t.Fatal("disabled twice")
	}

	f.enable2FA(f.bob)
	if err := f.s.ResetTwoFactor(f.alice, "bob"); err == nil {
		t.Fatal("a programmer reset two-factor")
	}
	if err := f.s.ResetTwoFactor(f.admin, "bob"); err != nil {
		t.Fatal(err)
	}
	if on, _ := f.s.SecondFactorRequired(f.bob); on {
		t.Fatal("still on after an administrator reset it")
	}
	if err := f.s.ResetTwoFactor(System, "bob"); err == nil {
		t.Fatal("reset when already off")
	}
	if got := f.actions("bob"); !contains(got, "user.2fa_reset") {
		t.Fatalf("audit %v", got)
	}
	if got := f.actions("alice"); !contains(got, "user.2fa_disable") || !contains(got, "user.2fa_recovery_codes") {
		t.Fatalf("audit %v", got)
	}
	if rep, err := f.s.Verify(nil); err != nil || len(rep.Problems) > 0 {
		t.Fatalf("verify: %v %v", err, rep.Problems)
	}
}

// TestUpgradeAddsTwoFactorTables opens a repository from before two-factor
// sign-in.
func TestUpgradeAddsTwoFactorTables(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.CreateUser(nil, "pat", "Pat One", "pat@example.org", pw, RoleProgrammer)
	for _, tbl := range []string{"two_factor", "recovery_codes"} {
		if _, err := s.db.Exec("DROP TABLE " + tbl); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	// Once a repository has had the tables, a restore without them is refused.
	if _, err := OpenExisting(dir); err == nil || !strings.Contains(err.Error(), "two_factor") {
		t.Fatalf("restore missing two-factor tables accepted: %v", err)
	}
	s, _ = Open(dir)
	s.db.Exec("DROP TABLE two_factor")
	s.db.Exec("DELETE FROM meta WHERE key = 'two_factor'")
	s.Close()
	if _, err := OpenExisting(dir); err == nil {
		t.Fatal("restore with recovery_codes but not two_factor accepted")
	}
	s, _ = Open(dir)
	s.db.Exec("DROP TABLE two_factor")
	s.db.Exec("DROP TABLE recovery_codes")
	s.db.Exec("DELETE FROM meta WHERE key = 'two_factor'")
	s.Close()
	if s, err = OpenExisting(dir); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	defer s.Close()
	u, err := s.Authenticate("pat", pw, "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginTwoFactor(u); err != nil {
		t.Fatalf("two-factor after upgrade: %v", err)
	}
}

// TestRecoveryCodeOfDigits: a recovery code that happens to be all digits is
// still a recovery code, not an app code.
func TestRecoveryCodeOfDigits(t *testing.T) {
	f := setup(t)
	f.enable2FA(f.alice)
	f.s.db.Exec("INSERT INTO recovery_codes(user_id, code_hash) VALUES (?,?)", f.alice.ID, recoveryHash(f.alice, "1234567890123456"))
	tk, _ := f.s.BeginSecondFactor(f.alice)
	if _, err := f.s.CompleteSecondFactor(tk, Factor{Code: "1234-5678-9012-3456"}, "192.0.2.1"); err != nil {
		t.Fatalf("digits-only recovery code refused: %v", err)
	}
}

// TestPendingSignInEndsWithPassword: a reset password ends sign-ins that are
// waiting for their code with the old one.
func TestPendingSignInEndsWithPassword(t *testing.T) {
	f := setup(t)
	_, codes := f.enable2FA(f.alice)
	tk, _ := f.s.BeginSecondFactor(f.alice)
	if err := f.s.ResetPassword(f.admin, "alice", "a brand new passphrase"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.CompleteSecondFactor(tk, Factor{Code: codes[0]}, "192.0.2.1"); err != ErrSignInExpired {
		t.Fatalf("old password's sign-in completed: %v", err)
	}
}

// TestConcurrentCodeGuesses: guesses sent at once cannot all get past the
// failed-attempt allowance before any is counted.
func TestConcurrentCodeGuesses(t *testing.T) {
	f := setup(t)
	f.enable2FA(f.alice)
	var tks []string
	for range 4 {
		tk, _ := f.s.BeginSecondFactor(f.alice)
		tks = append(tks, tk)
	}
	var mu sync.Mutex
	checked := 0
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.s.CompleteSecondFactor(tks[i%len(tks)], Factor{Code: "000000"}, "192.0.2.1")
			if err != nil && strings.Contains(err.Error(), "incorrect") {
				mu.Lock()
				checked++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if checked > MaxFailures {
		t.Fatalf("%d codes checked, allowance is %d", checked, MaxFailures)
	}
}

// TestSecondStepUsesClientAllowance: wrong codes count against the client's
// sign-in allowance, and a client that has used it up cannot finish.
func TestSecondStepUsesClientAllowance(t *testing.T) {
	f := setup(t)
	_, codes := f.enable2FA(f.alice)
	const client = "198.51.100.7"
	tk, _ := f.s.BeginSecondFactor(f.alice)
	f.s.CompleteSecondFactor(tk, Factor{Code: "000000"}, client)
	if n := len(f.s.clients.keys[client].times); n != 1 {
		t.Fatalf("client failures %d, want 1", n)
	}
	for range MaxClientFailures - 1 {
		a, _ := f.s.clients.attempt(client)
		a.fail()
	}
	if _, err := f.s.CompleteSecondFactor(tk, Factor{Code: codes[0]}, client); err == nil || err.(*core.Error).Code != CodeRateLimited {
		t.Fatalf("rate-limited client finished: %v", err)
	}
	if _, err := f.s.CompleteSecondFactor(tk, Factor{Code: codes[0]}, "192.0.2.1"); err != nil {
		t.Fatalf("another client: %v", err)
	}
}
