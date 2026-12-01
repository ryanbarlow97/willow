package store

import (
	"database/sql"
	"errors"
	"strings"

	"github.com/ryanbarlow97/willow/core"
)

// External accounts: a Google or Microsoft account connected to a Grove
// account, which can then sign in to Grove with it, as on Gitea and GitLab.
// An account is connected only by its own user, from settings, after
// signing in to the provider and confirming with the Grove password; Grove
// never connects one by matching email addresses (Microsoft does not verify
// them) and never creates accounts. A user has at most one account of each
// provider, and an external account belongs to at most one user.
//
// A sign-in with an external account is a first factor like the password:
// two-factor sign-in still applies, and electronic signatures still need the
// Grove password. The sessions it starts record the link, and disconnecting
// the account ends them, as deleting an SSH key does.

// ExternalProviders are the providers Grove knows.
var ExternalProviders = []string{"google", "microsoft"}

// ExternalIdentity is an account at a provider, as the provider vouched for it.
type ExternalIdentity struct {
	Provider string
	Subject  string // the provider's stable identifier, never the email address
	Email    string // shown only
}

// ExternalAccount is an external account connected to a Grove user.
type ExternalAccount struct {
	ID         int64  `json:"id"`
	Provider   string `json:"provider"`
	Subject    string `json:"subject"`
	Email      string `json:"email"`
	CreatedAt  string `json:"created_at"`
	LastUsedAt string `json:"last_used_at"`
}

// CodeNotLinked is the error code of a sign-in with an external account no
// Grove account is connected to.
const CodeNotLinked = "not_linked"

const externalCols = "id, provider, subject, email, created_at, last_used_at"

func scanExternal(row interface{ Scan(...any) error }) (*ExternalAccount, error) {
	var a ExternalAccount
	if err := row.Scan(&a.ID, &a.Provider, &a.Subject, &a.Email, &a.CreatedAt, &a.LastUsedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, core.NotFound("that connected account is not connected any more")
		}
		return nil, err
	}
	return &a, nil
}

func knownProvider(p string) bool {
	for _, x := range ExternalProviders {
		if p == x {
			return true
		}
	}
	return false
}

func checkIdentity(id ExternalIdentity) error {
	if !knownProvider(id.Provider) || id.Subject == "" || len(id.Subject) > 255 {
		return core.BadRequest("not a valid external account")
	}
	return nil
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// ExternalAccounts lists the external accounts connected to u.
func (s *Store) ExternalAccounts(u *User) ([]ExternalAccount, error) {
	rows, err := s.db.Query("SELECT "+externalCols+" FROM external_accounts WHERE user_id = ? ORDER BY provider", u.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExternalAccount
	for rows.Next() {
		a, err := scanExternal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// ConnectExternal connects the external account id to u, the signed-in user,
// who confirms it with their Grove password (counted towards the
// failed-attempt lockout like other password checks in a session).
func (s *Store) ConnectExternal(u *User, password string, id ExternalIdentity) (*ExternalAccount, error) {
	if err := checkIdentity(id); err != nil {
		return nil, err
	}
	ph, err := s.confirmPassword(u, password)
	if err != nil {
		return nil, err
	}
	var linkID int64
	err = s.tx(func(t *sql.Tx) error {
		if err := samePassword(t, u.ID, ph); err != nil {
			return err
		}
		cur, err := currentUser(t, u)
		if err != nil {
			return err
		}
		if !cur.Active {
			return core.Forbidden("this account is deactivated")
		}
		email := clip(strings.TrimSpace(id.Email), maxLoginLen)
		var owner int64
		err = t.QueryRow("SELECT id, user_id FROM external_accounts WHERE provider = ? AND subject = ?", id.Provider, id.Subject).Scan(&linkID, &owner)
		switch {
		case err == nil && owner != u.ID:
			return core.StateError("that account is already connected to another Grove account")
		case err == nil:
			if email != "" {
				_, err = t.Exec("UPDATE external_accounts SET email = ? WHERE id = ?", email, linkID)
			}
			return err
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		var n int
		if err := t.QueryRow("SELECT COUNT(*) FROM external_accounts WHERE user_id = ? AND provider = ?", u.ID, id.Provider).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return core.StateError("another account of that kind is already connected; disconnect it first")
		}
		res, err := t.Exec("INSERT INTO external_accounts(user_id, provider, subject, email, created_at) VALUES (?,?,?,?,?)",
			u.ID, id.Provider, id.Subject, email, core.Now())
		if err != nil {
			return err
		}
		linkID, _ = res.LastInsertId()
		return appendAudit(t, u, "user.external_connect", u.Username, map[string]any{"provider": id.Provider, "subject": id.Subject, "email": email})
	})
	if err != nil {
		return nil, err
	}
	return scanExternal(s.db.QueryRow("SELECT "+externalCols+" FROM external_accounts WHERE id = ?", linkID))
}

// disconnect removes the link a and ends the sessions it started; t holds
// the transaction and actor is who did it.
func disconnect(t *sql.Tx, actor *User, username string, a *ExternalAccount) error {
	res, err := t.Exec("DELETE FROM tokens WHERE external_id = ?", a.ID)
	if err != nil {
		return err
	}
	ended, _ := res.RowsAffected()
	if _, err := t.Exec("DELETE FROM external_accounts WHERE id = ?", a.ID); err != nil {
		return err
	}
	return appendAudit(t, actor, "user.external_disconnect", username, map[string]any{"provider": a.Provider, "subject": a.Subject,
		"email": a.Email, "sessions_ended": ended})
}

// DisconnectExternal disconnects one of u's external accounts and signs out
// the sessions it started.
func (s *Store) DisconnectExternal(u *User, id int64) (*ExternalAccount, error) {
	var a *ExternalAccount
	err := s.tx(func(t *sql.Tx) error {
		var err error
		a, err = scanExternal(t.QueryRow("SELECT "+externalCols+" FROM external_accounts WHERE id = ? AND user_id = ?", id, u.ID))
		if err != nil {
			return err
		}
		return disconnect(t, u, u.Username, a)
	})
	return a, err
}

// DisconnectAllExternal is an administrator disconnecting a user's external
// accounts of provider, or all of them when provider is "".
func (s *Store) DisconnectAllExternal(actor *User, username, provider string) ([]ExternalAccount, error) {
	if !actor.IsAdmin {
		return nil, core.Forbidden("only administrators can disconnect other users' accounts")
	}
	if provider != "" && !knownProvider(provider) {
		return nil, core.BadRequest("provider must be %s", strings.Join(ExternalProviders, " or "))
	}
	var gone []ExternalAccount
	err := s.tx(func(t *sql.Tx) error {
		u, err := scanUser(t.QueryRow("SELECT "+userCols+" FROM users WHERE username = ?", username))
		if err != nil {
			return core.NotFound("user %q not found", username)
		}
		rows, err := t.Query("SELECT "+externalCols+" FROM external_accounts WHERE user_id = ? AND (? = '' OR provider = ?) ORDER BY provider",
			u.ID, provider, provider)
		if err != nil {
			return err
		}
		for rows.Next() {
			a, err := scanExternal(rows)
			if err != nil {
				rows.Close()
				return err
			}
			gone = append(gone, *a)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for i := range gone {
			if err := disconnect(t, actor, username, &gone[i]); err != nil {
				return err
			}
		}
		return nil
	})
	return gone, err
}

// ExternalSignIn finds the Grove user the external account id is connected
// to. The user it returns carries the link: two-factor sign-in still applies
// (SecondFactorRequired, BeginSecondFactor), and IssueToken records the
// sign-in and refuses it if the account was disconnected meanwhile. An
// account no user is connected to fails with CodeNotLinked.
func (s *Store) ExternalSignIn(id ExternalIdentity) (*User, error) {
	if err := checkIdentity(id); err != nil {
		return nil, err
	}
	var linkID, userID int64
	err := s.db.QueryRow("SELECT id, user_id FROM external_accounts WHERE provider = ? AND subject = ?", id.Provider, id.Subject).Scan(&linkID, &userID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &core.Error{Code: CodeNotLinked, Message: "that account is not connected to a Grove account", Status: 401}
	}
	if err != nil {
		return nil, err
	}
	u, err := s.UserByID(userID)
	if err != nil {
		return nil, err
	}
	if !u.Active {
		return nil, core.Unauthorized("this account is deactivated")
	}
	u.signedInVia, u.signedInEmail = linkID, clip(strings.TrimSpace(id.Email), maxLoginLen)
	return u, nil
}

// SignedInExternally reports whether u is signing in with an external
// account (from ExternalSignIn, or its second step), not the password.
func (u *User) SignedInExternally() bool { return u.signedInVia != 0 }

// stillSignedIn checks, within t, that the sign-in u came from still holds:
// the password checked has not changed, and the external account it used is
// still connected.
func stillSignedIn(t querier, u *User) error {
	if u.signedInWith != "" {
		if err := samePassword(t, u.ID, u.signedInWith); err != nil {
			return err
		}
	}
	if u.signedInVia != 0 {
		var n int
		if err := t.QueryRow("SELECT COUNT(*) FROM external_accounts WHERE id = ? AND user_id = ?", u.signedInVia, u.ID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return ErrSignInExpired
		}
	}
	return nil
}

// externalSession checks and records, within t, an external sign-in that is
// getting a session: the user is still active, two-factor sign-in was
// passed if it is on now, and the account is still connected.
func externalSession(t querier, u *User) error {
	var active bool
	if err := t.QueryRow("SELECT active FROM users WHERE id = ?", u.ID).Scan(&active); err != nil {
		return err
	}
	if !active {
		return ErrSignInExpired
	}
	if !u.passedSecondFactor {
		// Two-factor sign-in turned on since it was checked.
		on, err := factorsOn(t, u.ID)
		if err != nil || on {
			return ErrSignInExpired
		}
	}
	a, err := scanExternal(t.QueryRow("SELECT "+externalCols+" FROM external_accounts WHERE id = ? AND user_id = ?", u.signedInVia, u.ID))
	if err != nil {
		return ErrSignInExpired
	}
	if u.signedInEmail != "" { // shown only: kept up to date when the provider's changes
		a.Email = u.signedInEmail
	}
	if _, err := t.Exec("UPDATE external_accounts SET last_used_at = ?, email = ? WHERE id = ?", core.Now(), a.Email, a.ID); err != nil {
		return err
	}
	return appendAudit(t, u, "auth.external", u.Username, map[string]any{"account": a.ID, "provider": a.Provider, "subject": a.Subject, "email": a.Email})
}
