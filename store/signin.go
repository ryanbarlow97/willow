package store

// What a server with a sign-in of its own needs of Willow's: the counted
// checks of throttle.go, and users bound to the password that was checked.
// Grove's sign-in asks for a code or a security key after the password and
// remembers the browsers a user has signed in from; all of that is Grove's.
// The limits on guessing, and the audit trail of every wrong guess, stay
// here, so they hold whatever is being guessed at.

import (
	"fmt"

	"github.com/ryanbarlow97/willow/core"
)

// An Admission is a place reserved in a client's allowance of failed
// sign-ins, and in its network's (throttle.go).
type Admission struct{ a *attempt }

// Admit reserves a failed sign-in from client, refusing a client or network
// that is locked out, before the caller looks at what the client sent. The
// caller defers Done, and gives the admission to Attempt so that a wrong
// answer is counted against the client too.
func (s *Store) Admit(client string) (*Admission, error) {
	a, err := s.clientAttempt(client)
	if err != nil {
		return nil, err
	}
	return &Admission{a}, nil
}

// Done gives the place back unless the attempt failed.
func (a *Admission) Done() {
	if a != nil {
		a.a.done()
	}
}

// An Attempt says what Attempt is counting, and how a failure is recorded.
type Attempt struct {
	// Scope is the allowance of the user's that is used: ScopeSignIn,
	// ScopeSession, or one of the caller's own (AuthenticateWith).
	Scope string
	// Actor and Action are who and what the audit trail records for a
	// wrong answer; Reason is recorded with it and is what the user is told.
	Actor  *User
	Action string
	Reason string
	// Client, when not "", is recorded too.
	Client string
	// Admission, when not nil, is the client's place, which a wrong answer
	// uses up.
	Admission *Admission
}

// Attempt runs check, which tests something that could be guessed (a code,
// a key's signature), with a place reserved in u's allowance of failures, so
// that concurrent guesses cannot overrun it. A wrong answer is counted and
// audited in one transaction; the one that uses the allowance up answers as
// the lockout does. check reports whether the answer was right; an error
// from it is returned and counts as neither.
func (s *Store) Attempt(u *User, a Attempt, check func() (bool, error)) error {
	if a.Scope == "" || a.Actor == nil || a.Action == "" {
		return fmt.Errorf("store: an attempt needs a scope, an actor and an action")
	}
	release, locked, err := s.accountAttempt(u.ID, a.Scope)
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
	detail := map[string]any{"reason": a.Reason}
	if a.Client != "" {
		detail["client"] = a.Client
	}
	if a.Scope != ScopeSignIn && a.Scope != ScopeSession {
		detail["allowance"] = a.Scope
	}
	var ca *attempt
	if a.Admission != nil {
		ca = a.Admission.a
	}
	if err := s.accountFailure(u.ID, u.Username, a.Scope, a.Actor, a.Action, detail, ca.fail()); err != nil {
		return err
	}
	n, err := s.count(s.db, accountScope{u.ID, a.Scope})
	if err != nil {
		return err
	}
	if n >= MaxFailures {
		return tooManyAttempts()
	}
	return core.Unauthorized("%s", a.Reason)
}

// ClearFailures forgets the failures counted against u in scope, once what
// was being attempted has succeeded in full.
func (s *Store) ClearFailures(u *User, scope string) error {
	return s.clearAccountFailures(u.ID, scope)
}

// CheckPassword checks the signed-in user's password before a change that
// then checks something more (Attempt), counting a wrong one against their
// session allowance. It leaves earlier failures on the count: re-entering a
// known password must not buy more guesses at what follows. The caller
// clears them (ClearFailures, ScopeSession) when everything was right.
//
// The user it returns is u bound to the password that was checked. The
// change is made on that user: Tx.StillSignedIn, in the change's own
// transaction, refuses it if the password was changed or reset meanwhile.
func (s *Store) CheckPassword(u *User, password string) (*User, error) {
	ph, err := s.passwordOf(u, password)
	if err != nil {
		return nil, err
	}
	return bound(u, ph), nil
}

// ConfirmPassword is CheckPassword for a change that checks nothing more: a
// right password clears the failures counted before it.
func (s *Store) ConfirmPassword(u *User, password string) (*User, error) {
	ph, err := s.confirmPassword(u, password)
	if err != nil {
		return nil, err
	}
	return bound(u, ph), nil
}

func bound(u *User, ph string) *User {
	c := *u
	c.signedInWith = ph
	return &c
}

// BindPassword returns u bound to the password the account has now, without
// checking one, for a sign-in that proved something else: a password changed
// or reset from here on ends it (Tx.StillSignedIn, IssueToken). A user who
// is bound already is returned as they are.
func (s *Store) BindPassword(u *User) (*User, error) {
	if u.signedInWith != "" {
		return u, nil
	}
	var ph string
	if err := s.db.QueryRow("SELECT password_hash FROM users WHERE id = ?", u.ID).Scan(&ph); err != nil {
		return nil, err
	}
	return bound(u, ph), nil
}

// Current returns the account of u as it is now, bound as u is, or fails
// with ErrSignInExpired if u is bound to a password that is no longer the
// account's. It is Tx.StillSignedIn for a caller that is only reading.
func (s *Store) Current(u *User) (*User, error) {
	var ph string
	row := s.db.QueryRow("SELECT "+userCols+", password_hash FROM users WHERE id = ?", u.ID)
	var c User
	if err := row.Scan(&c.ID, &c.Username, &c.FullName, &c.Email, &c.Role, &c.Active, &ph); err != nil {
		return nil, err
	}
	c.IsAdmin = c.Role == RoleAdmin
	if u.signedInWith != "" && ph != u.signedInWith {
		return nil, ErrSignInExpired
	}
	c.signedInWith = u.signedInWith
	return &c, nil
}

// CheckNewEmail tidies an email address that u asks to change to, and
// refuses one that is not an address, is u's already, or is another
// account's. It is asked before the password is: a request that can be
// refused without a password check must not cost an attempt.
func (s *Store) CheckNewEmail(u *User, email string) (string, error) {
	email, err := normEmail(email)
	if err != nil {
		return "", err
	}
	if emailKey(email) == emailKey(u.Email) {
		return "", core.BadRequest("%s is already your email address", email)
	}
	return email, emailTaken(s.db, email, u.ID)
}
