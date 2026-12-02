package store

import (
	"database/sql"

	"github.com/ryanbarlow97/willow/core"
)

// An email address signs users in and must be unique. An administrator sets
// one at once (SetEmail, SetOwnEmail); a server built on Willow that can
// confirm that a user holds a new address sets it for them (Tx.SetEmail).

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

// SetEmail changes a user's email address at once, without a confirmation
// link. Only an administrator may (or "system", for offline administration):
// administrators already choose the address each account is created with.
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
		// The extension is told of the user as they now are.
		from := u.Email
		u.Email = email
		if err := s.accountChanged(t, actor, u, EmailSet); err != nil {
			return err
		}
		return appendAudit(t, actor, "user.email", username, map[string]any{"from": from, "to": email})
	})
}

// SetOwnEmail is an administrator changing their own address at once, after
// checking their password.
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
