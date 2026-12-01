package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/ryanbarlow97/willow/core"
)

// Trusted browsers ("device cookies", OWASP): a browser in which a user has
// signed in fully (password, and code when two-factor sign-in is on) gets a
// random cookie, stored here as a hash, which names that browser and that
// account. When the browser signs in to that account again, its failures
// count against its own allowance of MaxFailures (scope "device:<id>")
// instead of the account's sign-in allowance and its client's. So strangers,
// from however many addresses, who lock the account's sign-in form do not
// lock out the user's own browsers.
//
// This gives an attacker nothing: a cookie is accepted only for the account
// it was issued to, after that account's password (and second factor) was
// given, and it changes only which allowance counts failures, never what a
// sign-in must prove. A stolen cookie gives its holder MaxFailures guesses
// per window, as one more client would; changing or resetting the password,
// or deactivating the account, forgets every browser the account trusted.
// Each account keeps its maxDevices most recently used browsers, for
// DeviceTTL after their last sign-in.

// DeviceTTL is how long a browser stays trusted after its last full sign-in.
const DeviceTTL = 90 * 24 * time.Hour

const maxDevices = 10

func scopeDevice(id int64) string { return "device:" + strconv.FormatInt(id, 10) }

func (s *Store) deviceCut() int64 { return s.now().Add(-DeviceTTL).UnixNano() }

// trustedDevice returns the trusted browser whose cookie is tok, if it was
// issued to the account login names (matched as Authenticate matches it), or 0.
func (s *Store) trustedDevice(login, tok string) (int64, error) {
	if tok == "" {
		return 0, nil
	}
	q := "SELECT d.id FROM trusted_devices d JOIN users u ON u.id = d.user_id WHERE d.token_hash = ? AND d.used_at > ? AND u.username = ?"
	key := login
	if strings.Contains(login, "@") {
		q, key = "SELECT d.id FROM trusted_devices d JOIN users u ON u.id = d.user_id WHERE d.token_hash = ? AND d.used_at > ? AND u.email_key = ? AND u.email_key != ''", emailKey(login)
	}
	var id int64
	err := s.db.QueryRow(q, core.HashBytes([]byte(tok)), s.deviceCut(), key).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// deviceOf returns u's trusted browser whose cookie is tok, or 0.
func (s *Store) deviceOf(u *User, tok string) (int64, error) {
	if tok == "" {
		return 0, nil
	}
	var id int64
	err := s.db.QueryRow("SELECT id FROM trusted_devices WHERE token_hash = ? AND user_id = ? AND used_at > ?",
		core.HashBytes([]byte(tok)), u.ID, s.deviceCut()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// deviceLive reports whether the trusted browser id still belongs to u.
func (s *Store) deviceLive(u *User, id int64) (bool, error) {
	var n int
	err := s.db.QueryRow("SELECT COUNT(*) FROM trusted_devices WHERE id = ? AND user_id = ? AND used_at > ?", id, u.ID, s.deviceCut()).Scan(&n)
	return n > 0, err
}

// TrustDevice records that u has just signed in fully in the browser that
// sent the device cookie tok (which may be empty, stale or another
// account's) and returns the cookie to keep there: tok itself when it is
// u's, else a new one. Like IssueToken, it refuses a sign-in whose password
// has been changed or reset since it was checked.
func (s *Store) TrustDevice(u *User, tok string) (string, error) {
	if u.signedInVia != 0 {
		// The browser proved no Grove password, so it earns no allowance
		// of password attempts of its own.
		return "", core.Forbidden("a sign-in with an external account does not make a browser trusted")
	}
	now := s.now().UnixNano()
	signedIn := func(t *sql.Tx) error {
		if u.signedInWith == "" {
			return nil
		}
		return samePassword(t, u.ID, u.signedInWith)
	}
	if tok != "" {
		var n int64
		err := s.tx(func(t *sql.Tx) error {
			if err := signedIn(t); err != nil {
				return err
			}
			res, err := t.Exec("UPDATE trusted_devices SET used_at = ? WHERE token_hash = ? AND user_id = ? AND used_at > ?",
				now, core.HashBytes([]byte(tok)), u.ID, s.deviceCut())
			if err == nil {
				n, err = res.RowsAffected()
			}
			return err
		})
		if err != nil || n == 1 {
			return tok, err
		}
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	tok = "wld_" + hex.EncodeToString(raw)
	err := s.tx(func(t *sql.Tx) error {
		if err := signedIn(t); err != nil {
			return err
		}
		if _, err := t.Exec("DELETE FROM trusted_devices WHERE used_at <= ?", s.deviceCut()); err != nil {
			return err
		}
		// Keep the account's most recently used browsers, this one among them.
		if _, err := t.Exec(`DELETE FROM trusted_devices WHERE user_id = ? AND id NOT IN
			(SELECT id FROM trusted_devices WHERE user_id = ? ORDER BY used_at DESC, id DESC LIMIT ?)`, u.ID, u.ID, maxDevices-1); err != nil {
			return err
		}
		_, err := t.Exec("INSERT INTO trusted_devices (user_id, token_hash, created_at, used_at) VALUES (?, ?, ?, ?)",
			u.ID, core.HashBytes([]byte(tok)), core.Now(), now)
		return err
	})
	return tok, err
}

// forgetDevices drops every browser user id trusted, within t.
func forgetDevices(t *sql.Tx, id int64) error {
	_, err := t.Exec("DELETE FROM trusted_devices WHERE user_id = ?", id)
	return err
}
