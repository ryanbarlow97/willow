package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"github.com/ryanbarlow97/willow/core"
)

// Email changes, as on GitLab and Gitea: an email address signs in to Grove
// and must be unique, so a user's new address takes effect only once they
// open a link sent to it. Until then the address is pending: it signs nobody
// in and does not stop anyone else from using it.

// EmailChangeTTL is how long an email confirmation link works.
const EmailChangeTTL = 24 * time.Hour

// EmailChange is a user's pending new email address.
type EmailChange struct {
	Email     string `json:"email"`
	CreatedAt string `json:"created_at"`
	ExpiresAt string `json:"expires_at"`
}

// errLinkInvalid answers every confirmation link that cannot be used, so a
// link reveals nothing about why.
var errLinkInvalid = core.NotFound("this confirmation link has expired, has been used or has been replaced by a newer one")

// emailTaken reports an address another account already has, in any case
// or spelling that has the same key (see emailKey).
func emailTaken(q querier, email string, self int64) error {
	var n int
	if err := q.QueryRow("SELECT COUNT(*) FROM users WHERE email_key = ? AND email_key != '' AND id != ?", emailKey(email), self).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return core.BadRequest("%s is already used by another account", email)
	}
	return nil
}

// RequestEmailChange checks the user's password and records email as their
// pending address. It returns the confirmation token to send to that address
// (only its hash is stored). A new request replaces an earlier one.
func (s *Store) RequestEmailChange(u *User, password, email string) (string, *EmailChange, error) {
	email, err := normEmail(email)
	if err != nil {
		return "", nil, err
	}
	if emailKey(email) == emailKey(u.Email) {
		return "", nil, core.BadRequest("%s is already your email address", email)
	}
	if err := emailTaken(s.db, email, u.ID); err != nil {
		return "", nil, err
	}
	ph, err := s.confirmPassword(u, password)
	if err != nil {
		return "", nil, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, err
	}
	tok := hex.EncodeToString(raw)
	now := time.Now().UTC()
	ch := &EmailChange{Email: email, CreatedAt: core.Now(), ExpiresAt: now.Add(EmailChangeTTL).Format("2006-01-02T15:04:05.000Z")}
	err = s.tx(func(t *sql.Tx) error {
		// A reset during the check would have dropped this request.
		if err := samePassword(t, u.ID, ph); err != nil {
			return err
		}
		if err := emailTaken(t, email, u.ID); err != nil {
			return err
		}
		if _, err := t.Exec("DELETE FROM email_changes WHERE expires_at <= ?", core.Now()); err != nil {
			return err
		}
		if _, err := t.Exec(`INSERT INTO email_changes(user_id, email, token_hash, created_at, expires_at) VALUES (?,?,?,?,?)
			ON CONFLICT(user_id) DO UPDATE SET email = excluded.email, token_hash = excluded.token_hash,
			created_at = excluded.created_at, expires_at = excluded.expires_at`,
			u.ID, email, core.HashBytes([]byte(tok)), ch.CreatedAt, ch.ExpiresAt); err != nil {
			return err
		}
		return appendAudit(t, u, "user.email_request", u.Username, map[string]any{"from": u.Email, "to": email, "expires_at": ch.ExpiresAt})
	})
	if err != nil {
		return "", nil, err
	}
	return tok, ch, nil
}

// PendingEmailChange returns the user's pending address, or nil.
func (s *Store) PendingEmailChange(u *User) (*EmailChange, error) {
	var ch EmailChange
	err := s.db.QueryRow("SELECT email, created_at, expires_at FROM email_changes WHERE user_id = ? AND expires_at > ?", u.ID, core.Now()).
		Scan(&ch.Email, &ch.CreatedAt, &ch.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ch, nil
}

// EmailChangeForToken returns the user and pending change a confirmation
// link is for, without using it up.
func (s *Store) EmailChangeForToken(tok string) (*User, *EmailChange, error) {
	return emailChangeForToken(s.db, tok)
}

func emailChangeForToken(q querier, tok string) (*User, *EmailChange, error) {
	if tok == "" {
		return nil, nil, errLinkInvalid
	}
	var ch EmailChange
	var id int64
	err := q.QueryRow("SELECT user_id, email, created_at, expires_at FROM email_changes WHERE token_hash = ? AND expires_at > ?",
		core.HashBytes([]byte(tok)), core.Now()).Scan(&id, &ch.Email, &ch.CreatedAt, &ch.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, errLinkInvalid
	}
	if err != nil {
		return nil, nil, err
	}
	u, err := scanUser(q.QueryRow("SELECT "+userCols+" FROM users WHERE id = ?", id))
	if err != nil {
		return nil, nil, err
	}
	if !u.Active {
		return nil, nil, errLinkInvalid
	}
	return u, &ch, nil
}

// ConfirmEmailChange uses a confirmation link: the pending address becomes
// the user's email address. It returns the user as they were before, so the
// caller knows the old address.
func (s *Store) ConfirmEmailChange(tok string) (before *User, ch *EmailChange, err error) {
	err = s.tx(func(t *sql.Tx) error {
		before, ch, err = emailChangeForToken(t, tok)
		if err != nil {
			return err
		}
		if err := emailTaken(t, ch.Email, before.ID); err != nil {
			return err
		}
		if _, err := t.Exec("UPDATE users SET email = ?, email_key = ? WHERE id = ?", ch.Email, emailKey(ch.Email), before.ID); err != nil {
			return uniqueEmail(err, ch.Email)
		}
		if _, err := t.Exec("DELETE FROM email_changes WHERE user_id = ?", before.ID); err != nil {
			return err
		}
		return appendAudit(t, before, "user.email_confirm", before.Username, map[string]any{"from": before.Email, "to": ch.Email})
	})
	if err != nil {
		return nil, nil, err
	}
	return before, ch, nil
}

// CancelEmailChange drops the user's pending address, if any; with tok, only
// if it is still the change that token confirms. reason, when given, is
// recorded in the audit trail.
func (s *Store) CancelEmailChange(u *User, tok, reason string) error {
	return s.tx(func(t *sql.Tx) error {
		q, args := "SELECT email FROM email_changes WHERE user_id = ?", []any{u.ID}
		if tok != "" {
			q, args = q+" AND token_hash = ?", append(args, core.HashBytes([]byte(tok)))
		}
		var email string
		err := t.QueryRow(q, args...).Scan(&email)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return dropEmailChange(t, u, u, reason)
	})
}

// dropEmailChange deletes u's pending change, if any, and audits it as by.
func dropEmailChange(t *sql.Tx, by, u *User, reason string) error {
	var email string
	err := t.QueryRow("SELECT email FROM email_changes WHERE user_id = ?", u.ID).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := t.Exec("DELETE FROM email_changes WHERE user_id = ?", u.ID); err != nil {
		return err
	}
	d := map[string]any{"to": email}
	if reason != "" {
		d["reason"] = reason
	}
	return appendAudit(t, by, "user.email_cancel", u.Username, d)
}

// SetEmail changes a user's email address at once, without a confirmation
// link. Only an administrator may (or "system", for offline administration):
// administrators already choose the address each account is created with.
// It drops any pending change for that user.
func (s *Store) SetEmail(actor *User, username, email string) error {
	return s.setEmail(actor, username, email, "")
}

// setEmail is SetEmail; with ph, only if the user's password hash is still ph.
func (s *Store) setEmail(actor *User, username, email, ph string) error {
	if !actor.IsAdmin {
		return core.Forbidden("only an administrator can change an email address without confirming it")
	}
	email, err := normEmail(email)
	if err != nil {
		return err
	}
	return s.tx(func(t *sql.Tx) error {
		u, err := scanUser(t.QueryRow("SELECT "+userCols+" FROM users WHERE username = ?", username))
		if err != nil {
			return core.NotFound("user %q not found", username)
		}
		if ph != "" {
			if err := samePassword(t, u.ID, ph); err != nil {
				return err
			}
		}
		if _, err := t.Exec("UPDATE users SET email = ?, email_key = ? WHERE id = ?", email, emailKey(email), u.ID); err != nil {
			return uniqueEmail(err, email)
		}
		if _, err := t.Exec("DELETE FROM email_changes WHERE user_id = ?", u.ID); err != nil {
			return err
		}
		return appendAudit(t, actor, "user.email", username, map[string]any{"from": u.Email, "to": email})
	})
}

// SetOwnEmail is an administrator changing their own address at once, after
// checking their password: what Grove offers administrators when it cannot
// send email.
func (s *Store) SetOwnEmail(u *User, password, email string) error {
	if !u.IsAdmin {
		return core.Forbidden("only an administrator can change an email address without confirming it")
	}
	if _, err := normEmail(email); err != nil {
		return err
	}
	ph, err := s.confirmPassword(u, password)
	if err != nil {
		return err
	}
	return s.setEmail(u, u.Username, email, ph)
}
