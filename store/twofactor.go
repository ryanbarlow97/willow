package store

// Two-factor sign-in to Grove, as on GitLab and Gitea: after the password, a
// time-based one-time password (TOTP, RFC 6238) from an authenticator app, a
// security key or passkey (securitykeys.go), or one of ten single-use
// recovery codes. wlw signs in with an SSH key and
// electronic signatures re-enter the user name and password, so neither asks
// for a code.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"database/sql"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/ryanbarlow97/willow/core"
)

const (
	totpDigits = 6
	totpPeriod = 30 // seconds per time step
	totpSkew   = 1  // steps either side of now accepted, for clock drift

	// RecoveryCodes is how many recovery codes a user gets at a time.
	RecoveryCodes = 10
	// SecondFactorTTL is how long the second step of a sign-in may take.
	SecondFactorTTL = 5 * time.Minute

	maxPendingSignIns = 10000
	maxCodeLen        = 64
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// hotp is RFC 4226's HMAC-based one-time password: HMAC-SHA1 of the counter,
// dynamically truncated to digits decimal digits.
func hotp(key []byte, counter uint64, digits int) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	mod := uint32(1)
	for range digits {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", digits, v%mod)
}

// totpStep is the RFC 6238 time step containing t.
func totpStep(t time.Time) uint64 { return uint64(t.Unix()) / totpPeriod }

// TOTP is the current code for a base32 secret (for tests and set-up checks).
func TOTP(secret string, t time.Time) (string, error) {
	key, err := b32.DecodeString(secret)
	if err != nil {
		return "", err
	}
	return hotp(key, totpStep(t), totpDigits), nil
}

// OTPAuthURI is the key URI authenticator apps read from the set-up QR code
// (Google Authenticator's otpauth:// format, understood by every common app).
func OTPAuthURI(issuer, account, secret string) string {
	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	q := url.Values{"secret": {secret}, "issuer": {issuer}, "algorithm": {"SHA1"},
		"digits": {fmt.Sprint(totpDigits)}, "period": {fmt.Sprint(totpPeriod)}}
	return "otpauth://totp/" + label + "?" + q.Encode()
}

// normCode reduces what a user typed to a TOTP code (digits) or a recovery
// code (lower-case hex), ignoring spaces and dashes.
func normCode(code string) string {
	if len(code) > maxCodeLen {
		return ""
	}
	return strings.ToLower(strings.NewReplacer(" ", "", "-", "", "\t", "").Replace(code))
}

func isDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return s != ""
}

func recoveryHash(u *User, code string) string {
	return core.HashBytes([]byte(fmt.Sprintf("willow-recovery:%d:%s", u.ID, code)))
}

// newRecoveryCodes replaces u's recovery codes with a new set and returns
// them, formatted for display. Only their hashes are kept.
func newRecoveryCodes(t *sql.Tx, u *User) ([]string, error) {
	if _, err := t.Exec("DELETE FROM recovery_codes WHERE user_id = ?", u.ID); err != nil {
		return nil, err
	}
	codes := make([]string, RecoveryCodes)
	for i := range codes {
		raw := make([]byte, 8)
		if _, err := rand.Read(raw); err != nil {
			return nil, err
		}
		h := hex.EncodeToString(raw)
		codes[i] = h[0:4] + "-" + h[4:8] + "-" + h[8:12] + "-" + h[12:16]
		if _, err := t.Exec("INSERT INTO recovery_codes(user_id, code_hash) VALUES (?,?)", u.ID, recoveryHash(u, normCode(codes[i]))); err != nil {
			return nil, err
		}
	}
	return codes, nil
}

// TwoFactor is a user's two-factor sign-in status.
type TwoFactor struct {
	Enabled       bool   // an authenticator app or a security key is set up
	App           bool   // the authenticator app is set up
	AppEnabledAt  string // when it was
	Keys          []SecurityKey
	RecoveryCodes int    // unused recovery codes left
	Pending       string // base32 secret of an app set-up not yet confirmed with a code
}

// TwoFactorStatus reports u's two-factor sign-in.
func (s *Store) TwoFactorStatus(u *User) (*TwoFactor, error) {
	var tf TwoFactor
	var secret string
	err := s.db.QueryRow("SELECT secret, enabled_at FROM two_factor WHERE user_id = ?", u.ID).Scan(&secret, &tf.AppEnabledAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	tf.App = tf.AppEnabledAt != ""
	if err == nil && !tf.App {
		if tf.Pending, err = s.openSecret(u.ID, secret); err != nil {
			return nil, err
		}
	}
	if tf.Keys, err = s.SecurityKeys(u); err != nil {
		return nil, err
	}
	tf.Enabled = tf.App || len(tf.Keys) > 0
	if tf.Enabled {
		err = s.db.QueryRow("SELECT COUNT(*) FROM recovery_codes WHERE user_id = ?", u.ID).Scan(&tf.RecoveryCodes)
	}
	return &tf, err
}

// twoFactorOn reports whether u must give a second factor. A database error
// counts as on: sign-in fails closed.
func (s *Store) twoFactorOn(u *User) (bool, error) {
	on, err := factorsOn(s.db, u.ID)
	return err != nil || on, err
}

// BeginTwoFactor starts setting up two-factor sign-in: it makes a new secret
// for u's authenticator app, kept unconfirmed until EnableTwoFactor.
func (s *Store) BeginTwoFactor(u *User) (string, error) {
	raw := make([]byte, 20) // 160 bits, as RFC 4226 recommends for SHA-1
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	secret := b32.EncodeToString(raw)
	sealed, err := s.sealSecret(u.ID, secret)
	if err != nil {
		return "", err
	}
	err = s.tx(func(t *sql.Tx) error {
		if err := bindSecretKey(t, s.key); err != nil {
			return err
		}
		res, err := t.Exec(`INSERT INTO two_factor(user_id, secret, created_at) VALUES (?,?,?)
			ON CONFLICT(user_id) DO UPDATE SET secret = excluded.secret, created_at = excluded.created_at WHERE enabled_at = ''`,
			u.ID, sealed, core.Now())
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return core.StateError("two-factor authentication is already on")
		}
		return nil
	})
	return secret, err
}

// EnableTwoFactor confirms an app set-up with the user's password and a code
// from their app. If the app is their first second factor, two-factor
// sign-in turns on: it signs out their other Grove sessions (keep is the
// session making the change) and returns the recovery codes, which are shown
// once. With a security key already set up, the app is added beside it and
// the recovery codes stay as they are.
func (s *Store) EnableTwoFactor(u *User, password, code, keep string) ([]string, error) {
	if err := s.checkPassword(u, password); err != nil {
		return nil, err
	}
	var sealed string
	err := s.db.QueryRow("SELECT secret FROM two_factor WHERE user_id = ? AND enabled_at = ''", u.ID).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.StateError("there is no two-factor set-up to confirm; start again")
	}
	if err != nil {
		return nil, err
	}
	secret, err := s.openSecret(u.ID, sealed)
	if err != nil {
		return nil, err
	}
	key, err := b32.DecodeString(secret)
	if err != nil {
		return nil, err
	}
	var step uint64
	if err := s.tryCode(u, u, scopeSession, "user.2fa_failure", "the code is incorrect; check the time on your device and use the newest code", "", nil, func() (bool, error) {
		var ok bool
		step, ok = matchTOTP(key, normCode(code), 0)
		return ok, nil
	}); err != nil {
		return nil, err
	}
	var codes []string
	err = s.tx(func(t *sql.Tx) error {
		res, err := t.Exec("UPDATE two_factor SET enabled_at = ?, last_step = ? WHERE user_id = ? AND enabled_at = '' AND secret = ?",
			core.Now(), step, u.ID, sealed)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return core.StateError("the two-factor set-up changed; start again")
		}
		var keys int
		if err := t.QueryRow("SELECT COUNT(*) FROM security_keys WHERE user_id = ?", u.ID).Scan(&keys); err != nil {
			return err
		}
		if keys > 0 {
			return appendAudit(t, u, "user.2fa_enable", u.Username, map[string]any{"method": "totp", "added": true})
		}
		if codes, err = newRecoveryCodes(t, u); err != nil {
			return err
		}
		if _, err := t.Exec("DELETE FROM tokens WHERE user_id = ? AND key_id = 0 AND token_hash != ?",
			u.ID, core.HashBytes([]byte(keep))); err != nil {
			return err
		}
		return appendAudit(t, u, "user.2fa_enable", u.Username, map[string]any{"method": "totp", "recovery_codes": RecoveryCodes})
	})
	if err == nil {
		err = s.clearAccountFailures(u.ID, scopeSession)
	}
	return codes, err
}

// DisableTwoFactor turns two-factor sign-in off, removing the authenticator
// app, every security key and the recovery codes, after checking the user's
// password and a second factor.
func (s *Store) DisableTwoFactor(u *User, password string, f Factor) error {
	if err := s.confirmSecondFactor(u, password, f); err != nil {
		return err
	}
	return s.tx(func(t *sql.Tx) error {
		if err := clearTwoFactor(t, u.ID); err != nil {
			return err
		}
		return appendAudit(t, u, "user.2fa_disable", u.Username, map[string]any{})
	})
}

// RegenerateRecoveryCodes replaces the user's recovery codes after checking
// their password and a second factor, and returns the new ones.
func (s *Store) RegenerateRecoveryCodes(u *User, password string, f Factor) ([]string, error) {
	if err := s.confirmSecondFactor(u, password, f); err != nil {
		return nil, err
	}
	var codes []string
	err := s.tx(func(t *sql.Tx) error {
		var err error
		if codes, err = newRecoveryCodes(t, u); err != nil {
			return err
		}
		return appendAudit(t, u, "user.2fa_recovery_codes", u.Username, map[string]any{"recovery_codes": RecoveryCodes})
	})
	return codes, err
}

// ResetTwoFactor is an administrator turning off a user's two-factor sign-in,
// for a user who has lost their devices and their recovery codes. It removes
// their authenticator app, security keys and recovery codes.
func (s *Store) ResetTwoFactor(actor *User, username string) error {
	if !actor.IsAdmin {
		return core.Forbidden("only administrators can reset two-factor authentication")
	}
	u, err := s.UserByName(username)
	if err != nil {
		return core.NotFound("user %q not found", username)
	}
	return s.tx(func(t *sql.Tx) error {
		on, err := factorsOn(t, u.ID)
		if err != nil {
			return err
		}
		if !on {
			return core.BadRequest("%s does not have two-factor authentication on", username)
		}
		var keys int
		if err := t.QueryRow("SELECT COUNT(*) FROM security_keys WHERE user_id = ?", u.ID).Scan(&keys); err != nil {
			return err
		}
		if err := clearTwoFactor(t, u.ID); err != nil {
			return err
		}
		return appendAudit(t, actor, "user.2fa_reset", username, map[string]any{"security_keys": keys})
	})
}

func clearTwoFactor(t *sql.Tx, id int64) error {
	if _, err := t.Exec("DELETE FROM recovery_codes WHERE user_id = ?", id); err != nil {
		return err
	}
	if _, err := t.Exec("DELETE FROM security_keys WHERE user_id = ?", id); err != nil {
		return err
	}
	_, err := t.Exec("DELETE FROM two_factor WHERE user_id = ?", id)
	return err
}

// checkPassword checks the signed-in user's password before a two-factor
// change. Unlike confirmPassword it leaves earlier failures on the count, so
// the code that follows cannot be guessed without limit by re-entering a
// known password.
func (s *Store) checkPassword(u *User, password string) error {
	release, err := s.sessionAttempt(u)
	if err != nil {
		return err
	}
	defer release()
	var ph string
	if err := s.db.QueryRow("SELECT password_hash FROM users WHERE id = ?", u.ID).Scan(&ph); err != nil {
		return err
	}
	if !checkPassword(ph, password) {
		reason := "your current password is incorrect"
		if err := s.passwordFailure(u, "auth.failure", reason); err != nil {
			return err
		}
		return core.Unauthorized("%s", reason)
	}
	return nil
}

// confirmSecondFactor checks the password and then a second factor for a
// change to two-factor sign-in that is already on. A security key's
// signature must answer the challenge from KeyAssertionOptions.
func (s *Store) confirmSecondFactor(u *User, password string, f Factor) error {
	if f.Code == "" && f.Assertion == "" {
		return core.BadRequest("enter a code or use your security key")
	}
	if on, err := s.twoFactorOn(u); err != nil {
		return err
	} else if !on {
		return core.StateError("two-factor authentication is not on")
	}
	if err := s.checkPassword(u, password); err != nil {
		return err
	}
	var challenge []byte
	if f.Assertion != "" {
		var err error
		if challenge, err = s.takeAssertChallenge(u.ID, f.Assertion); err != nil {
			return err
		}
	}
	if err := s.tryCode(u, u, scopeSession, "user.2fa_failure", f.reason(), "", nil, func() (bool, error) {
		method, err := s.useFactor(u, f, challenge)
		return method != "", err
	}); err != nil {
		return err
	}
	return s.clearAccountFailures(u.ID, scopeSession)
}

// tryCode runs check, which verifies a code, with a place reserved in u's
// failed-attempt allowance for scope (throttle.go), so concurrent guesses
// cannot overrun it, and counts and audits a wrong code as action, against
// the client's allowance too when ca is set (it may be nil). The wrong code that locks the
// account answers as the lockout does.
func (s *Store) tryCode(u, actor *User, scope, action, reason, client string, ca *attempt, check func() (bool, error)) error {
	release, locked, err := s.accountAttempt(u.ID, scope)
	if err != nil {
		return err
	}
	if locked {
		return tooManyAttempts()
	}
	defer release()
	ok, err := check()
	if err != nil || ok {
		return err
	}
	detail := map[string]any{"reason": reason}
	if client != "" {
		detail["client"] = client
	}
	if scope != scopeSignIn && scope != scopeSession {
		detail["trusted_browser"] = true
	}
	if err := s.accountFailure(u.ID, u.Username, scope, actor, action, detail, ca.fail()); err != nil {
		return err
	}
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM auth_failures WHERE user_id = ? AND scope = ? AND at > ?",
		u.ID, scope, s.now().Add(-FailureWindow).UnixNano()).Scan(&n); err != nil {
		return err
	}
	if n >= MaxFailures {
		return tooManyAttempts()
	}
	return core.Unauthorized("%s", reason)
}

// matchTOTP finds the time step within the skew whose code is c and which is
// later than after (each step's code is accepted once).
func matchTOTP(key []byte, c string, after uint64) (uint64, bool) {
	if len(c) != totpDigits || !isDigits(c) {
		return 0, false
	}
	now := totpStep(time.Now())
	for d := -totpSkew; d <= totpSkew; d++ {
		step := uint64(int64(now) + int64(d))
		if step > after && hmac.Equal([]byte(hotp(key, step, totpDigits)), []byte(c)) {
			return step, true
		}
	}
	return 0, false
}

func (f Factor) reason() string {
	if f.Assertion != "" {
		return "the security key could not be verified"
	}
	return "the authentication code is incorrect"
}

// useFactor checks a second factor for u and uses it up: a TOTP code cannot
// be replayed, a recovery code is deleted, and a security key's signature
// must answer challenge, which is used once. It returns "totp", "recovery
// code", "security key", or "" when the factor is wrong.
func (s *Store) useFactor(u *User, f Factor, challenge []byte) (string, error) {
	if f.Assertion != "" {
		method := ""
		err := s.tx(func(t *sql.Tx) error {
			// A sign-in: no key signature is used for a password reset, or
			// a disconnected account, meanwhile.
			if err := stillSignedIn(t, u); err != nil {
				return err
			}
			ok, err := useKey(t, u, f.Assertion, challenge, f.RP)
			if ok {
				method = "security key"
			}
			return err
		})
		return method, err
	}
	c := normCode(f.Code)
	method := ""
	err := s.tx(func(t *sql.Tx) error {
		// A sign-in: no code is used up for a password reset, or a
		// disconnected account, meanwhile.
		if err := stillSignedIn(t, u); err != nil {
			return err
		}
		if len(c) == totpDigits && isDigits(c) {
			var sealed string
			var last uint64
			err := t.QueryRow("SELECT secret, last_step FROM two_factor WHERE user_id = ? AND enabled_at != ''", u.ID).Scan(&sealed, &last)
			if errors.Is(err, sql.ErrNoRows) { // no app: only security keys
				return nil
			}
			if err != nil {
				return err
			}
			secret, err := s.openSecret(u.ID, sealed)
			if err != nil {
				return err
			}
			key, err := b32.DecodeString(secret)
			if err != nil {
				return err
			}
			if step, ok := matchTOTP(key, c, last); ok {
				method = "totp"
				_, err := t.Exec("UPDATE two_factor SET last_step = ? WHERE user_id = ?", step, u.ID)
				return err
			}
			return nil
		}
		if len(c) != 16 {
			return nil
		}
		res, err := t.Exec("DELETE FROM recovery_codes WHERE user_id = ? AND code_hash = ?", u.ID, recoveryHash(u, c))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			method = "recovery code"
		}
		return nil
	})
	return method, err
}

// ---------------------------------------------------------------- second step of sign-in

type pendingSignIn struct {
	userID    int64
	password  string // the password hash that was checked
	device    int64  // the trusted browser signing in (devices.go), or 0
	via       int64  // the external account signing in (external.go), or 0 for the password
	email     string // the address the provider gave for it
	expires   time.Time
	challenge []byte // for a security key (SignInKeyOptions)
}

// SecondFactorRequired reports whether u must give a second factor before a
// Grove session is issued. Callers of Authenticate that issue sessions must
// ask, and then use BeginSecondFactor and CompleteSecondFactor.
func (s *Store) SecondFactorRequired(u *User) (bool, error) { return s.twoFactorOn(u) }

// BeginSecondFactor records that u has given the right password and must
// now give a code. The ticket it returns identifies the half-finished
// sign-in for SecondFactorTTL; it is held in memory only, so a restart just
// asks for the password again.
func (s *Store) BeginSecondFactor(u *User) (string, error) {
	return s.BeginSecondFactorDevice(u, "")
}

// BeginSecondFactorDevice is BeginSecondFactor in a browser that sent the
// device cookie device, as given to AuthenticateDevice: when it is one of u's
// trusted browsers, wrong codes count against that browser's allowance.
func (s *Store) BeginSecondFactorDevice(u *User, device string) (string, error) {
	dev, err := s.deviceOf(u, device)
	if err != nil {
		return "", err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	tk := hex.EncodeToString(raw)
	// The ticket is for the password that was checked: one changed or reset
	// since, even before now, ends it.
	ph := u.signedInWith
	if ph == "" {
		if err := s.db.QueryRow("SELECT password_hash FROM users WHERE id = ?", u.ID).Scan(&ph); err != nil {
			return "", err
		}
	}
	s.chMu.Lock()
	defer s.chMu.Unlock()
	now := time.Now()
	if len(s.pending) >= maxPendingSignIns {
		for k, v := range s.pending {
			if now.After(v.expires) {
				delete(s.pending, k)
			}
		}
		if len(s.pending) >= maxPendingSignIns {
			return "", &core.Error{Code: "busy", Message: "too many sign-ins in progress; try again in a minute", Status: 503}
		}
	}
	s.pending[tk] = &pendingSignIn{userID: u.ID, password: ph, device: dev, via: u.signedInVia, email: u.signedInEmail, expires: now.Add(SecondFactorTTL)}
	return tk, nil
}

// PendingSignIn returns the user a second-step ticket belongs to, without
// using it. A ticket ends when its password is changed or reset.
func (s *Store) PendingSignIn(ticket string) (*User, error) {
	s.chMu.Lock()
	p, ok := s.pending[ticket]
	if ok && time.Now().After(p.expires) {
		delete(s.pending, ticket)
		ok = false
	}
	s.chMu.Unlock()
	if !ok {
		return nil, ErrSignInExpired
	}
	var ph string
	if err := s.db.QueryRow("SELECT password_hash FROM users WHERE id = ?", p.userID).Scan(&ph); err != nil {
		return nil, err
	}
	if ph != p.password {
		s.dropPending(ticket)
		return nil, ErrSignInExpired
	}
	u, err := s.UserByID(p.userID)
	if err != nil {
		return nil, err
	}
	u.signedInWith, u.signedInVia, u.signedInEmail = p.password, p.via, p.email
	if err := stillSignedIn(s.db, u); err != nil { // the external account was disconnected
		s.dropPending(ticket)
		return nil, err
	}
	return u, nil
}

// ErrSignInExpired means the second step of a sign-in came too late, after
// too many attempts, or after a restart: sign in again from the start.
var ErrSignInExpired = core.Unauthorized("your sign-in has expired; enter your password again")

func (s *Store) dropPending(ticket string) {
	s.chMu.Lock()
	delete(s.pending, ticket)
	s.chMu.Unlock()
}

// CompleteSecondFactor checks the second factor (a code, or a security key's
// signature answering SignInKeyOptions) for a half-finished sign-in from
// client and, if it is right, returns the user to issue a session to. Wrong
// codes and signatures count against the account's and the client's sign-in
// allowances, like wrong passwords, or against the trusted browser's own
// allowance when the sign-in began in one, and are audited; once the
// allowance is used up the sign-in is abandoned.
func (s *Store) CompleteSecondFactor(ticket string, f Factor, client string) (*User, error) {
	s.chMu.Lock()
	var dev int64
	if p := s.pending[ticket]; p != nil {
		dev = p.device
	}
	s.chMu.Unlock()
	scope := scopeSignIn
	var ca *attempt
	if dev != 0 {
		scope = scopeDevice(dev)
	} else {
		var err error
		if ca, err = s.clientAttempt(client); err != nil {
			return nil, err
		}
		defer ca.done()
	}
	if f.Code == "" && f.Assertion == "" {
		return nil, core.BadRequest("enter a code or use your security key")
	}
	s.codeMu.Lock() // one at a time, so a ticket is used up once
	defer s.codeMu.Unlock()
	u, err := s.PendingSignIn(ticket)
	if err != nil {
		return nil, err
	}
	if s.passwordChecked != nil {
		s.passwordChecked()
	}
	if dev != 0 {
		// Forgotten since (a newer browser took its place): start again.
		if live, err := s.deviceLive(u, dev); err != nil {
			return nil, err
		} else if !live {
			s.dropPending(ticket)
			return nil, ErrSignInExpired
		}
	}
	if !u.Active {
		s.dropPending(ticket)
		return nil, ErrSignInExpired
	}
	// An administrator may have turned two-factor off meanwhile.
	if on, err := s.twoFactorOn(u); err != nil {
		return nil, err
	} else if !on {
		s.dropPending(ticket)
		return nil, ErrSignInExpired
	}
	var challenge []byte
	if f.Assertion != "" {
		if challenge, err = s.takeSignInChallenge(ticket, f.Assertion); err != nil {
			return nil, err
		}
	}
	method := ""
	err = s.tryCode(u, System, scope, "auth.2fa_failure", f.reason(), client, ca, func() (bool, error) {
		var err error
		method, err = s.useFactor(u, f, challenge)
		return method != "", err
	})
	if err != nil {
		var we *core.Error
		if err == ErrSignInExpired || errors.As(err, &we) && we.Code == CodeTooManyAttempts {
			s.dropPending(ticket)
		}
		return nil, err
	}
	s.dropPending(ticket)
	// An external sign-in proved no Grove password, so it leaves the
	// password's failed attempts as they are.
	if u.signedInVia == 0 {
		if err := s.clearAccountFailures(u.ID, scope); err != nil {
			return nil, err
		}
	}
	u.passedSecondFactor = true
	detail := map[string]any{"method": method}
	if method == "recovery code" {
		var left int
		s.db.QueryRow("SELECT COUNT(*) FROM recovery_codes WHERE user_id = ?", u.ID).Scan(&left)
		detail["recovery_codes_left"] = left
	}
	if err := s.tx(func(t *sql.Tx) error { return appendAudit(t, u, "auth.2fa", u.Username, detail) }); err != nil {
		return nil, err
	}
	return u, nil
}
