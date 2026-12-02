package store

import (
	"database/sql"
	"errors"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/ryanbarlow97/willow/core"
)

// Failed password checks are limited four ways (Part 11 §11.300(d)):
//
//   - Accounts: MaxFailures failures for one account within FailureWindow
//     lock it for the rest of the window, and the lockout is audited. The
//     count lives in the auth_failures table, so a restart does not lift a
//     lockout, and an administrator can lift one with Unlock (willow user
//     unlock) while the server runs. Sign-in and in-session checks (signing,
//     confirming a settings change) are counted separately: strangers at the
//     sign-in form cannot stop a signed-in user from signing.
//   - A server's own allowances (AuthenticateWith): a server built on Willow
//     may count a sign-in against an allowance of its own for that account,
//     with its own MaxFailures, instead of the account's sign-in allowance
//     and the client's. Grove gives one to each browser a user has signed in
//     from, so strangers who lock the account's sign-in form, from any
//     number of addresses, do not lock the user's own browsers.
//   - Clients: MaxClientFailures failures from one client address within
//     FailureWindow refuse that client's sign-ins for the rest of the window,
//     before any account is looked up. Its failures stop counting against
//     accounts and stop writing audit events; one auth.client_lockout event
//     records the lockout instead. This bounds both the accounts one client can
//     lock and the audit events it can write. An IPv6 client (a /64) also
//     counts against its /48 network, which has MaxNetworkFailures: one site
//     holds 65,536 /64s, and without this would have as many allowances.
//   - Unknown names: a name that matches no account is limited like an account
//     (so a lockout does not reveal which names exist). The counts are held in
//     memory and written through to the name_failures table, from which Open
//     reloads them, so a restart lifts these lockouts no more than an
//     account's. The table holds the names held in memory: at most maxTracked.
//
// Each check reserves its place in every allowance before the password is
// checked and gives it back unless it fails, so concurrent requests cannot
// overrun an allowance.
//
// Client, network and unknown-name counts are held in memory, at most
// maxTracked keys each. A full table makes room by forgetting an expired key,
// else the least used of evictSample keys picked at random: one with no
// lockout before one with, fewer failures before more, then the one whose
// oldest failure expires first. So an attacker who fills it with new keys
// pushes out their own and other barely used keys first, and to reset any
// lockout early must first lock nearly all maxTracked keys themselves.
// Refusing new keys
// instead would let anyone with enough addresses stop everyone signing in.
const (
	MaxClientFailures  = 20
	MaxNetworkFailures = 5 * MaxClientFailures // per IPv6 /48

	ScopeSignIn  = "sign-in" // the allowance of the sign-in form
	ScopeSession = "session" // the allowance of checks by a signed-in user

	maxTracked          = 10000 // client addresses, networks or unknown names held
	evictSample         = 256   // keys compared to choose one to forget
	maxClientChallenges = 20    // outstanding SSH sign-in challenges per client
)

// CodeTooManyAttempts marks a refusal by an account lockout; CodeRateLimited
// a refusal by a client lockout.
const (
	CodeTooManyAttempts = "too_many_attempts"
	CodeRateLimited     = "rate_limited"
)

func tooManyAttempts() error {
	return &core.Error{Code: CodeTooManyAttempts, Status: 401, Message: "too many failed attempts; try again in " +
		strconv.Itoa(int(FailureWindow.Minutes())) + " minutes or ask an administrator"}
}

func rateLimited() error {
	return &core.Error{Code: CodeRateLimited, Status: 429, Message: "too many failed sign-ins from your network; try again in " +
		strconv.Itoa(int(FailureWindow.Minutes())) + " minutes"}
}

// window counts recent failures per key in memory, holding at most maxTracked
// keys and at most max failures and checks in progress per key.
type window struct {
	mu      sync.Mutex
	max     int
	keys    map[string]*tally
	swept   time.Time
	now     func() time.Time
	persist bool     // collect evicted keys, whose stored failures must go
	evicted []string // keys forgotten to make room, when persist
}

type tally struct {
	times    []time.Time // failures within the window, oldest first
	pending  int         // checks in progress
	reported time.Time   // when the key last used up its allowance
}

func newWindow(max int) *window {
	return &window{max: max, keys: map[string]*tally{}, now: time.Now}
}

// prune drops failures older than FailureWindow.
func (t *tally) prune(now time.Time) {
	cut := now.Add(-FailureWindow)
	i := 0
	for i < len(t.times) && !t.times[i].After(cut) {
		i++
	}
	t.times = t.times[i:]
}

// live prunes key's tally and returns it, or nil when nothing is left.
func (w *window) live(key string, now time.Time) *tally {
	t := w.keys[key]
	if t == nil {
		return nil
	}
	t.prune(now)
	if len(t.times) == 0 && t.pending == 0 {
		delete(w.keys, key) // reported is older than every failure
		return nil
	}
	return t
}

// blocked reports whether key's failures have used up its allowance.
func (w *window) blocked(key string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	t := w.live(key, w.now())
	return t != nil && len(t.times) >= w.max
}

var (
	errBlocked = errors.New("allowance used up")
	errBusy    = &core.Error{Code: "busy", Status: 503, Message: "too many sign-ins in progress; try again in a moment"}
)

// take reserves a check for key: errBlocked when its failures have used up
// its allowance, errBusy when checks in progress fill the rest. settle must
// be called with the outcome. Expired keys are swept at most once a minute.
// A new key in a full map takes the place of the key evict chooses.
func (w *window) take(key string) (*tally, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	if now.Sub(w.swept) > time.Minute {
		for k := range w.keys {
			w.live(k, now)
		}
		w.swept = now
	}
	t := w.live(key, now)
	if t == nil {
		if len(w.keys) >= maxTracked {
			w.evict(now)
		}
		t = &tally{}
		w.keys[key] = t
	}
	if len(t.times) >= w.max {
		return nil, errBlocked
	}
	if len(t.times)+t.pending >= w.max {
		return nil, errBusy
	}
	t.pending++
	return t, nil
}

// evict makes room in a full map: it drops an expired key, or else the least
// used of evictSample keys (see the top of this file). Map iteration starts
// at a random place, so the sample is random.
func (w *window) evict(now time.Time) {
	var victim string
	var vt *tally
	n := 0
	for k := range w.keys {
		t := w.live(k, now)
		if t == nil {
			return
		}
		if vt == nil || w.lessUsed(t, vt) {
			victim, vt = k, t
		}
		if n++; n == evictSample {
			break
		}
	}
	if vt != nil {
		delete(w.keys, victim)
		if w.persist {
			w.evicted = append(w.evicted, victim)
		}
	}
}

// load counts a failure at "at" for key, as read back from storage.
func (w *window) load(key string, at time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	if !at.After(now.Add(-FailureWindow)) {
		return
	}
	t := w.live(key, now)
	if t == nil {
		if len(w.keys) >= maxTracked {
			w.evict(now)
		}
		t = &tally{}
		w.keys[key] = t
	}
	if len(t.times) < w.max {
		t.times = append(t.times, at)
	}
}

// drain returns and clears the keys evicted since it was last called, and
// reports whether t is still key's tally: a failure counted in a forgotten
// tally must not be stored. Call it under the write lock, so that a later
// eviction of key is drained after this failure is stored.
func (w *window) drain(key string, t *tally) (evicted []string, held bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	evicted, w.evicted = w.evicted, nil
	return evicted, w.keys[key] == t
}

// requeue puts back evicted keys whose stored failures were not deleted.
func (w *window) requeue(keys []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.evicted = append(w.evicted, keys...)
}

// lessUsed orders keys for eviction: not blocked before blocked, no checks in
// progress before some, fewer failures before more, then the older oldest
// failure (the sooner to expire) first.
func (w *window) lessUsed(a, b *tally) bool {
	ab, bb := len(a.times) >= w.max, len(b.times) >= w.max
	if ab != bb {
		return bb
	}
	if (a.pending > 0) != (b.pending > 0) {
		return b.pending > 0
	}
	if len(a.times) != len(b.times) {
		return len(a.times) < len(b.times)
	}
	return len(a.times) > 0 && a.times[0].Before(b.times[0])
}

// settle ends a check that take reserved in t, counting it if it failed. t
// may have been forgotten to make room since. It reports, once per window,
// that the failure used up key's allowance: the moment to audit a lockout.
func (w *window) settle(key string, t *tally, failed bool) (lockedOut bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	t.pending--
	if failed {
		t.times = append(t.times, now)
	}
	if w.keys[key] != t {
		return false // forgotten: it blocks nothing, so it reports no lockout
	}
	w.live(key, now)
	if !failed || len(t.times) < w.max || now.Sub(t.reported) < FailureWindow {
		return false
	}
	t.reported = now
	return true
}

func (w *window) size() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.keys)
}

// attempt is a check reserved in a window, and in its parent's (the client's
// network) when parent is set. A nil attempt reserves nothing.
type attempt struct {
	w       *window
	key     string
	t       *tally
	settled bool
	parent  *attempt
}

func (w *window) attempt(key string) (*attempt, error) {
	t, err := w.take(key)
	if err != nil {
		return nil, err
	}
	return &attempt{w: w, key: key, t: t}, nil
}

// lockout is a client or network whose allowance a failure used up.
type lockout struct {
	client   string
	failures int
}

// fail counts the attempt as a failure, returning the keys whose allowance
// this used up (each once per window).
func (a *attempt) fail() []lockout {
	if a == nil {
		return nil
	}
	a.settled = true
	var out []lockout
	if a.w.settle(a.key, a.t, true) {
		out = append(out, lockout{a.key, a.w.max})
	}
	return append(out, a.parent.fail()...)
}

// done gives back the attempt unless it failed; defer it.
func (a *attempt) done() {
	if a == nil {
		return
	}
	if !a.settled {
		a.settled = true
		a.w.settle(a.key, a.t, false)
	}
	a.parent.done()
}

// network is the IPv6 /48 a client key (an IPv6 /64, from api.ClientKey)
// belongs to, or "" for an IPv4 client.
func network(client string) string {
	p, err := netip.ParsePrefix(client)
	if err != nil || !p.Addr().Is6() || p.Bits() < 48 {
		return ""
	}
	return netip.PrefixFrom(p.Addr(), 48).Masked().String()
}

func clientErr(err error) error {
	if err == errBlocked {
		return rateLimited()
	}
	return err
}

// clientAttempt reserves a failed sign-in from client, and from its network.
func (s *Store) clientAttempt(client string) (*attempt, error) {
	var parent *attempt
	if n := network(client); n != "" {
		var err error
		if parent, err = s.nets.attempt(n); err != nil {
			return nil, clientErr(err)
		}
	}
	a, err := s.clients.attempt(client)
	if err != nil {
		parent.done()
		return nil, clientErr(err)
	}
	a.parent = parent
	return a, nil
}

// clientBlocked reports whether client, or its network, is locked out.
func (s *Store) clientBlocked(client string) bool {
	n := network(client)
	return s.clients.blocked(client) || n != "" && s.nets.blocked(n)
}

// auditClientLockout records, within the transaction auditing a failure,
// the client and network lockouts it caused.
func auditClientLockout(t *sql.Tx, lockouts []lockout) error {
	for _, l := range lockouts {
		if err := appendAudit(t, System, "auth.client_lockout", "", map[string]any{
			"client": l.client, "failures": l.failures, "minutes": int(FailureWindow.Minutes())}); err != nil {
			return err
		}
	}
	return nil
}

type accountScope struct {
	userID int64
	scope  string
}

// count returns the failures recorded against k within the window.
func (s *Store) count(q querier, k accountScope) (int, error) {
	var n int
	err := q.QueryRow("SELECT COUNT(*) FROM auth_failures WHERE user_id = ? AND scope = ? AND at > ?",
		k.userID, k.scope, s.now().Add(-FailureWindow).UnixNano()).Scan(&n)
	return n, err
}

// accountAttempt reserves a password check for the account in scope, refusing
// it when the failures recorded plus the checks in progress reach
// MaxFailures. release must be called once the outcome is recorded.
func (s *Store) accountAttempt(userID int64, scope string) (release func(), locked bool, err error) {
	k := accountScope{userID, scope}
	s.acctMu.Lock()
	defer s.acctMu.Unlock()
	n, err := s.count(s.db, k)
	if err != nil {
		return nil, false, err
	}
	if n >= MaxFailures {
		return nil, true, nil
	}
	if n+s.checking[k] >= MaxFailures {
		return nil, false, errBusy
	}
	s.checking[k]++
	return func() {
		s.acctMu.Lock()
		defer s.acctMu.Unlock()
		if s.checking[k]--; s.checking[k] <= 0 {
			delete(s.checking, k)
		}
	}, false, nil
}

// accountFailure counts a failed password check for the account in scope and
// audits it, with the lockout when it reaches the limit, and the client and
// network lockouts it caused. Locked accounts are refused before
// their password is checked, so each account holds at most MaxFailures rows
// per scope.
func (s *Store) accountFailure(userID int64, username, scope string, actor *User, action string, detail map[string]any, lockouts []lockout) error {
	now := s.now()
	return s.tx(func(t *sql.Tx) error {
		if _, err := t.Exec("DELETE FROM auth_failures WHERE at <= ?", now.Add(-FailureWindow).UnixNano()); err != nil {
			return err
		}
		if _, err := t.Exec("INSERT INTO auth_failures (user_id, scope, at) VALUES (?, ?, ?)", userID, scope, now.UnixNano()); err != nil {
			return err
		}
		return s.audited(t, accountScope{userID, scope}, username, actor, action, detail, lockouts)
	})
}

// nameFailure records a failed sign-in as name, which matches no account,
// counted in a (from s.names), and audits it like accountFailure. It also
// deletes the stored failures of names the window forgot to make room, so
// the table holds what the window does.
func (s *Store) nameFailure(name string, a *attempt, detail map[string]any, lockouts []lockout) error {
	now := s.now()
	nameLockouts := a.fail()
	var drained []string
	return s.txUndo(func(t *sql.Tx) error {
		if _, err := t.Exec("DELETE FROM name_failures WHERE at <= ?", now.Add(-FailureWindow).UnixNano()); err != nil {
			return err
		}
		var held bool
		drained, held = s.names.drain(name, a.t)
		for _, k := range drained {
			if _, err := t.Exec("DELETE FROM name_failures WHERE name = ?", k); err != nil {
				return err
			}
		}
		if held {
			if _, err := t.Exec("INSERT INTO name_failures (name, at) VALUES (?, ?)", name, now.UnixNano()); err != nil {
				return err
			}
		}
		if err := appendAudit(t, System, "auth.failure", name, detail); err != nil {
			return err
		}
		if len(nameLockouts) > 0 {
			if err := appendAudit(t, System, "auth.lockout", name, map[string]any{"minutes": int(FailureWindow.Minutes()), "scope": ScopeSignIn}); err != nil {
				return err
			}
		}
		return auditClientLockout(t, lockouts)
	}, func() { s.names.requeue(drained) })
}

// loadNames reads back the unknown names' failures within the window.
func (s *Store) loadNames() error {
	rows, err := s.db.Query("SELECT name, at FROM name_failures WHERE at > ? ORDER BY at", s.now().Add(-FailureWindow).UnixNano())
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var at int64
		if err := rows.Scan(&name, &at); err != nil {
			return err
		}
		s.names.load(name, time.Unix(0, at))
	}
	return rows.Err()
}

// audited records a failure counted against k, and the lockouts it caused.
func (s *Store) audited(t *sql.Tx, k accountScope, target string, actor *User, action string, detail map[string]any, lockouts []lockout) error {
	n, err := s.count(t, k)
	if err != nil {
		return err
	}
	if err := appendAudit(t, actor, action, target, detail); err != nil {
		return err
	}
	if n == MaxFailures {
		lock := map[string]any{"minutes": int(FailureWindow.Minutes()), "scope": k.scope}
		if k.scope != ScopeSignIn && k.scope != ScopeSession {
			// An allowance of the server's own, which it gives at sign-in.
			lock["scope"] = ScopeSignIn
			lock["allowance"] = k.scope
		}
		if err := appendAudit(t, System, "auth.lockout", target, lock); err != nil {
			return err
		}
	}
	return auditClientLockout(t, lockouts)
}

func (s *Store) clearAccountFailures(userID int64, scope string) error {
	return s.tx(func(t *sql.Tx) error {
		_, err := t.Exec("DELETE FROM auth_failures WHERE user_id = ? AND scope = ?", userID, scope)
		return err
	})
}

// Unlock lifts an account lockout before it expires (willow user unlock).
func (s *Store) Unlock(actor *User, username string) error {
	if !actor.IsAdmin {
		return core.Forbidden("only administrators can unlock accounts")
	}
	return s.tx(func(t *sql.Tx) error {
		var id int64
		if err := t.QueryRow("SELECT id FROM users WHERE username = ?", username).Scan(&id); err != nil {
			if err == sql.ErrNoRows {
				return core.NotFound("user %q not found", username)
			}
			return err
		}
		if _, err := t.Exec("DELETE FROM auth_failures WHERE user_id = ?", id); err != nil {
			return err
		}
		return appendAudit(t, actor, "auth.unlock", username, map[string]any{})
	})
}
