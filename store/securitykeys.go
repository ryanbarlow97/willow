package store

// Security keys and passkeys (WebAuthn, webauthn.go) as a second factor for
// Grove's sign-in, beside the authenticator app. Two-factor sign-in is on
// while a user has an authenticator app or at least one security key; the
// recovery codes belong to the account, not to either method.

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/ryanbarlow97/willow/core"
)

const (
	// MaxSecurityKeys bounds the security keys one user may register.
	MaxSecurityKeys = 20
	// webauthnTimeout is how long the browser waits for a key.
	webauthnTimeout = SecondFactorTTL
	// keyChallengeTTL is how long a settings page's challenge stays usable:
	// the page may sit open a while before the user reaches for their key.
	keyChallengeTTL  = time.Hour
	maxCredentialLen = 32 << 10
)

// SecurityKey is a registered WebAuthn credential (a security key or passkey).
type SecurityKey struct {
	ID         int64
	Title      string
	CreatedAt  string
	LastUsedAt string
}

// Factor is a second factor given to confirm a sign-in or a change: a code
// (from the authenticator app, or a recovery code) or a security key's
// signature (the JSON the browser's navigator.credentials.get gave, encoded
// by Grove's script). RP says which site the signature must be for.
type Factor struct {
	Code      string
	Assertion string
	RP        RelyingParty
}

// factorsOn reports whether user id has an authenticator app or a security key.
func factorsOn(q querier, id int64) (bool, error) {
	var on bool
	err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM two_factor WHERE user_id = ? AND enabled_at != '')
		OR EXISTS(SELECT 1 FROM security_keys WHERE user_id = ?)`, id, id).Scan(&on)
	return on, err
}

// SecurityKeys lists u's security keys, oldest first.
func (s *Store) SecurityKeys(u *User) ([]SecurityKey, error) {
	rows, err := s.db.Query("SELECT id, title, created_at, last_used_at FROM security_keys WHERE user_id = ? ORDER BY id", u.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SecurityKey
	for rows.Next() {
		var k SecurityKey
		if err := rows.Scan(&k.ID, &k.Title, &k.CreatedAt, &k.LastUsedAt); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (s *Store) credentialIDs(id int64) ([]string, error) {
	rows, err := s.db.Query("SELECT credential_id FROM security_keys WHERE user_id = ? ORDER BY id", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------- challenges

type webauthnChallenge struct {
	value   []byte
	expires time.Time
}

type challengeKey struct {
	user     int64
	register bool
}

func newChallenge() ([]byte, error) {
	c := make([]byte, 32)
	_, err := rand.Read(c)
	return c, err
}

// setKeyChallenge returns u's outstanding in-session challenge of one kind
// (registering a key, or signing with one to confirm a change), making one
// if there is none. One of each is kept per user and shared by every page
// that shows it, so opening a page never breaks another; once one is
// answered the next page gets a new one.
func (s *Store) setKeyChallenge(id int64, register bool) ([]byte, error) {
	s.chMu.Lock()
	defer s.chMu.Unlock()
	now := time.Now()
	for k, v := range s.waChallenges {
		if now.After(v.expires) {
			delete(s.waChallenges, k)
		}
	}
	k := challengeKey{id, register}
	if c := s.waChallenges[k]; c != nil {
		return c.value, nil
	}
	c, err := newChallenge()
	if err != nil {
		return nil, err
	}
	s.waChallenges[k] = &webauthnChallenge{value: c, expires: now.Add(keyChallengeTTL)}
	return c, nil
}

// takeKeyChallenge uses up u's outstanding challenge of one kind: each is
// answered once, rightly or wrongly.
func (s *Store) takeKeyChallenge(id int64, register bool) []byte {
	s.chMu.Lock()
	defer s.chMu.Unlock()
	k := challengeKey{id, register}
	c := s.waChallenges[k]
	delete(s.waChallenges, k)
	if c == nil || time.Now().After(c.expires) {
		return nil
	}
	return c.value
}

// errStaleKeyRequest refuses a key signature for a challenge that is not
// the live one: from a page that has expired, or that a newer page has
// replaced. It is not a wrong second factor (a signature for another
// challenge can never be right) and leaves the live challenge alone.
var errStaleKeyRequest = core.StateError("the request to your security key expired; reload the page and try again")

// answers reports whether an assertion's client data names challenge. A
// malformed or oversized assertion answers it, so that it is checked, and
// counted, in full.
func answers(assertion string, challenge []byte) bool {
	if len(assertion) > maxCredentialLen {
		return true
	}
	a, _, err := parseAssertion(assertion)
	if err != nil {
		return true
	}
	cdj, err := unb64u(a.ClientDataJSON)
	var cd struct {
		Challenge string `json:"challenge"`
	}
	if err != nil || json.Unmarshal(cdj, &cd) != nil {
		return true
	}
	got, err := unb64u(cd.Challenge)
	return err != nil || subtle.ConstantTimeCompare(got, challenge) == 1
}

// takeAssertChallenge uses up u's in-session challenge for a key signature,
// if assertion answers it.
func (s *Store) takeAssertChallenge(id int64, assertion string) ([]byte, error) {
	s.chMu.Lock()
	defer s.chMu.Unlock()
	k := challengeKey{id, false}
	c := s.waChallenges[k]
	if c == nil || time.Now().After(c.expires) || !answers(assertion, c.value) {
		return nil, errStaleKeyRequest
	}
	delete(s.waChallenges, k)
	return c.value, nil
}

// userHandle is the WebAuthn user ID: opaque, so it does not reveal the
// account's row number.
func userHandle(id int64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(id))
	h := sha256.Sum256(append([]byte("willow-webauthn-user:"), b[:]...))
	return h[:16]
}

type credDescriptor struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

func descriptors(ids []string) []credDescriptor {
	out := []credDescriptor{}
	for _, id := range ids {
		out = append(out, credDescriptor{"public-key", id})
	}
	return out
}

// KeyRegistrationOptions starts registering a security key for u: it returns
// the options for navigator.credentials.create, as JSON with binary values in
// base64url, and remembers their challenge.
func (s *Store) KeyRegistrationOptions(u *User, rp RelyingParty) (string, error) {
	ids, err := s.credentialIDs(u.ID)
	if err != nil {
		return "", err
	}
	c, err := s.setKeyChallenge(u.ID, true)
	if err != nil {
		return "", err
	}
	type param struct {
		Type string `json:"type"`
		Alg  int    `json:"alg"`
	}
	opts := map[string]any{
		"challenge": b64u.EncodeToString(c),
		"rp":        map[string]string{"id": rp.ID, "name": "Grove"},
		"user": map[string]string{"id": b64u.EncodeToString(userHandle(u.ID)), "name": u.Username,
			"displayName": u.FullName},
		"pubKeyCredParams":       []param{{"public-key", coseES256}, {"public-key", coseEdDSA}, {"public-key", coseRS256}},
		"timeout":                webauthnTimeout.Milliseconds(),
		"attestation":            "none",
		"authenticatorSelection": map[string]string{"residentKey": "discouraged", "userVerification": "discouraged"},
		"excludeCredentials":     descriptors(ids),
	}
	b, err := json.Marshal(opts)
	return string(b), err
}

func assertionOptions(c []byte, rp RelyingParty, ids []string) (string, error) {
	b, err := json.Marshal(map[string]any{
		"challenge":        b64u.EncodeToString(c),
		"rpId":             rp.ID,
		"allowCredentials": descriptors(ids),
		"userVerification": "discouraged",
		"timeout":          webauthnTimeout.Milliseconds(),
	})
	return string(b), err
}

// KeyAssertionOptions returns the options for navigator.credentials.get that
// confirm a change to u's two-factor sign-in with one of their security
// keys, or "" if they have none.
func (s *Store) KeyAssertionOptions(u *User, rp RelyingParty) (string, error) {
	ids, err := s.credentialIDs(u.ID)
	if err != nil || len(ids) == 0 {
		return "", err
	}
	c, err := s.setKeyChallenge(u.ID, false)
	if err != nil {
		return "", err
	}
	return assertionOptions(c, rp, ids)
}

// SignInKeyOptions returns the options for navigator.credentials.get for a
// half-finished sign-in, or "" if its user has no security keys. The
// sign-in keeps one challenge until it is answered.
func (s *Store) SignInKeyOptions(ticket string, rp RelyingParty) (string, error) {
	u, err := s.PendingSignIn(ticket)
	if err != nil {
		return "", err
	}
	ids, err := s.credentialIDs(u.ID)
	if err != nil || len(ids) == 0 {
		return "", err
	}
	c, err := newChallenge()
	if err != nil {
		return "", err
	}
	s.chMu.Lock()
	p, ok := s.pending[ticket]
	if ok && p.challenge != nil {
		c = p.challenge
	} else if ok {
		p.challenge = c
	}
	s.chMu.Unlock()
	if !ok {
		return "", ErrSignInExpired
	}
	return assertionOptions(c, rp, ids)
}

// takeSignInChallenge uses up a half-finished sign-in's challenge, if
// assertion answers it.
func (s *Store) takeSignInChallenge(ticket, assertion string) ([]byte, error) {
	s.chMu.Lock()
	defer s.chMu.Unlock()
	p, ok := s.pending[ticket]
	if !ok || p.challenge == nil || !answers(assertion, p.challenge) {
		return nil, errStaleKeyRequest
	}
	c := p.challenge
	p.challenge = nil
	return c, nil
}

// ---------------------------------------------------------------- managing keys

func keyTitle(title string) (string, error) {
	title = strings.Join(strings.Fields(title), " ")
	if title == "" {
		title = "Security key"
	}
	if len([]rune(title)) > 100 {
		return "", core.BadRequest("a security key's name can be at most 100 characters")
	}
	return title, nil
}

// AddSecurityKey registers the security key the browser created (the JSON
// Grove's script sends after navigator.credentials.create) after checking
// the user's password. If it is the user's first second factor, two-factor
// sign-in turns on: their other Grove sessions are signed out (keep is the
// session making the change) and their new recovery codes are returned, to
// be shown once.
func (s *Store) AddSecurityKey(u *User, password, title, credential string, rp RelyingParty, keep string) ([]string, error) {
	title, err := keyTitle(title)
	if err != nil {
		return nil, err
	}
	challenge := s.takeKeyChallenge(u.ID, true)
	if credential == "" || len(credential) > maxCredentialLen {
		return nil, core.BadRequest("the browser sent no security key; try again")
	}
	if err := s.checkPassword(u, password); err != nil {
		return nil, err
	}
	if challenge == nil {
		return nil, core.StateError("the request to your security key expired; try again")
	}
	cred, err := verifyRegistration(credential, challenge, rp)
	if err != nil {
		return nil, core.BadRequest("the security key could not be registered: %s", err)
	}
	var codes []string
	err = s.tx(func(t *sql.Tx) error {
		var n int
		if err := t.QueryRow("SELECT COUNT(*) FROM security_keys WHERE user_id = ?", u.ID).Scan(&n); err != nil {
			return err
		}
		if n >= MaxSecurityKeys {
			return core.BadRequest("an account can have at most %d security keys; remove one you no longer use", MaxSecurityKeys)
		}
		wasOn, err := factorsOn(t, u.ID)
		if err != nil {
			return err
		}
		id := b64u.EncodeToString(cred.id)
		var taken int
		if err := t.QueryRow("SELECT COUNT(*) FROM security_keys WHERE credential_id = ?", id).Scan(&taken); err != nil {
			return err
		}
		if taken > 0 {
			return core.BadRequest("this security key is already registered")
		}
		if _, err := t.Exec(`INSERT INTO security_keys(user_id, title, credential_id, public_key, sign_count, created_at)
			VALUES (?,?,?,?,?,?)`, u.ID, title, id, cred.publicKey, int64(cred.signCount), core.Now()); err != nil {
			return err
		}
		if !wasOn {
			if codes, err = newRecoveryCodes(t, u); err != nil {
				return err
			}
			if _, err := t.Exec("DELETE FROM tokens WHERE user_id = ? AND key_id = 0 AND token_hash != ?",
				u.ID, core.HashBytes([]byte(keep))); err != nil {
				return err
			}
			if err := appendAudit(t, u, "user.2fa_enable", u.Username, map[string]any{"method": "security key", "recovery_codes": RecoveryCodes}); err != nil {
				return err
			}
		}
		return appendAudit(t, u, "user.2fa_key_add", u.Username, map[string]any{"title": title})
	})
	if err == nil {
		err = s.clearAccountFailures(u.ID, scopeSession)
	}
	return codes, err
}

// RenameSecurityKey changes the name of one of u's security keys.
func (s *Store) RenameSecurityKey(u *User, id int64, title string) error {
	title, err := keyTitle(title)
	if err != nil {
		return err
	}
	return s.tx(func(t *sql.Tx) error {
		var old string
		err := t.QueryRow("SELECT title FROM security_keys WHERE id = ? AND user_id = ?", id, u.ID).Scan(&old)
		if errors.Is(err, sql.ErrNoRows) {
			return core.NotFound("no such security key")
		}
		if err != nil || old == title {
			return err
		}
		if _, err := t.Exec("UPDATE security_keys SET title = ? WHERE id = ?", title, id); err != nil {
			return err
		}
		return appendAudit(t, u, "user.2fa_key_rename", u.Username, map[string]any{"from": old, "to": title})
	})
}

// RemoveSecurityKey removes one of u's security keys after checking their
// password and a second factor. It reports whether that turned two-factor
// sign-in off (it was the last one, and there is no authenticator app).
func (s *Store) RemoveSecurityKey(u *User, id int64, password string, f Factor) (bool, error) {
	if err := s.confirmSecondFactor(u, password, f); err != nil {
		return false, err
	}
	off := false
	err := s.tx(func(t *sql.Tx) error {
		var title string
		err := t.QueryRow("SELECT title FROM security_keys WHERE id = ? AND user_id = ?", id, u.ID).Scan(&title)
		if errors.Is(err, sql.ErrNoRows) {
			return core.NotFound("no such security key")
		}
		if err != nil {
			return err
		}
		if _, err := t.Exec("DELETE FROM security_keys WHERE id = ?", id); err != nil {
			return err
		}
		if err := appendAudit(t, u, "user.2fa_key_remove", u.Username, map[string]any{"title": title}); err != nil {
			return err
		}
		off, err = turnOffIfNone(t, u)
		return err
	})
	return off, err
}

// RemoveAuthenticatorApp stops u's authenticator app working, after checking
// their password and a second factor, and reports whether that turned
// two-factor sign-in off (they have no security keys).
func (s *Store) RemoveAuthenticatorApp(u *User, password string, f Factor) (bool, error) {
	if err := s.confirmSecondFactor(u, password, f); err != nil {
		return false, err
	}
	off := false
	err := s.tx(func(t *sql.Tx) error {
		res, err := t.Exec("DELETE FROM two_factor WHERE user_id = ? AND enabled_at != ''", u.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return core.StateError("there is no authenticator app to remove")
		}
		if err := appendAudit(t, u, "user.2fa_app_remove", u.Username, map[string]any{}); err != nil {
			return err
		}
		off, err = turnOffIfNone(t, u)
		return err
	})
	return off, err
}

// turnOffIfNone finishes removing a second factor: with none left, the
// recovery codes go too and two-factor sign-in is off.
func turnOffIfNone(t *sql.Tx, u *User) (bool, error) {
	on, err := factorsOn(t, u.ID)
	if err != nil || on {
		return false, err
	}
	if err := clearTwoFactor(t, u.ID); err != nil {
		return false, err
	}
	return true, appendAudit(t, u, "user.2fa_disable", u.Username, map[string]any{})
}

// useKey checks a security key's signature for u against challenge and
// records the key's use. It reports whether the signature is right.
func useKey(t *sql.Tx, u *User, in string, challenge []byte, rp RelyingParty) (bool, error) {
	if len(in) > maxCredentialLen {
		return false, nil
	}
	a, rawID, err := parseAssertion(in)
	if err != nil {
		return false, nil
	}
	var id int64
	var pub []byte
	var count int64
	err = t.QueryRow("SELECT id, public_key, sign_count FROM security_keys WHERE user_id = ? AND credential_id = ?",
		u.ID, b64u.EncodeToString(rawID)).Scan(&id, &pub, &count)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	n, err := a.verify(pub, challenge, rp)
	if err != nil {
		return false, nil
	}
	// A counter that does not go up may mean the key was cloned; keys that
	// keep no counter always send 0.
	if (n != 0 || count != 0) && int64(n) <= count {
		return false, nil
	}
	_, err = t.Exec("UPDATE security_keys SET sign_count = ?, last_used_at = ? WHERE id = ?", int64(n), core.Now(), id)
	return err == nil, err
}
