package store

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ryanbarlow97/willow/core"
)

func errCode(err error) string {
	var we *core.Error
	if errors.As(err, &we) {
		return we.Code
	}
	return ""
}

func (f *fixture) countAudit(action string) int {
	f.t.Helper()
	var n int
	if err := f.s.db.QueryRow("SELECT COUNT(*) FROM audit WHERE action = ?", action).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *fixture) auditRows() int {
	return f.countAudit("auth.failure") + f.countAudit("auth.lockout") + f.countAudit("auth.client_lockout")
}

// A lockout is kept in the database: reopening the repository (a server
// restart) does not lift it. An administrator can, and the unlock is audited.
func TestLockoutSurvivesRestart(t *testing.T) {
	f := setup(t)
	for i := 0; i < MaxFailures; i++ {
		f.s.Authenticate("alice", "wrong", fmt.Sprintf("192.0.2.%d", i))
	}
	dir := f.s.dir
	f.s.Close()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.s = s
	t.Cleanup(func() { s.Close() })
	if _, err := s.Authenticate("alice", pw, "198.51.100.1"); errCode(err) != CodeTooManyAttempts {
		t.Fatalf("restart lifted the lockout: %v", err)
	}
	if f.countAudit("auth.lockout") != 1 {
		t.Fatal("lockout not audited once")
	}
	if err := s.Unlock(f.alice, "alice"); err == nil {
		t.Fatal("a non-administrator unlocked an account")
	}
	if err := s.Unlock(System, "alice"); err != nil {
		t.Fatal(err)
	}
	if f.countAudit("auth.unlock") != 1 {
		t.Fatal("unlock not audited")
	}
	if _, err := s.Authenticate("alice", pw, "198.51.100.1"); err != nil {
		t.Fatalf("still locked after unlock: %v", err)
	}
}

// A lockout ends with its window.
func TestLockoutExpires(t *testing.T) {
	f := setup(t)
	now := time.Now()
	f.s.now = func() time.Time { return now }
	for i := 0; i < MaxFailures; i++ {
		f.s.Authenticate("alice", "wrong", "192.0.2.1")
	}
	if _, err := f.s.Authenticate("alice", pw, "192.0.2.2"); errCode(err) != CodeTooManyAttempts {
		t.Fatalf("not locked: %v", err)
	}
	now = now.Add(FailureWindow + time.Second)
	if _, err := f.s.Authenticate("alice", pw, "192.0.2.2"); err != nil {
		t.Fatalf("still locked after the window: %v", err)
	}
}

// One client spraying names is refused after MaxClientFailures, writes one
// client lockout event instead of an event per attempt, and its refused
// attempts no longer count against accounts. Other clients are unaffected.
func TestClientLimit(t *testing.T) {
	f := setup(t)
	const spray = "203.0.113.7"
	for i := 0; i < MaxClientFailures; i++ {
		if _, err := f.s.Authenticate(fmt.Sprintf("nobody%d", i), "guess", spray); errCode(err) != "unauthorized" {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	rows := f.auditRows()
	if rows != MaxClientFailures+1 || f.countAudit("auth.client_lockout") != 1 {
		t.Fatalf("audit rows after the limit: %d, client lockouts %d", rows, f.countAudit("auth.client_lockout"))
	}
	for i := 0; i < 200; i++ {
		if _, err := f.s.Authenticate(fmt.Sprintf("more%d", i), "guess", spray); errCode(err) != CodeRateLimited {
			t.Fatalf("throttled client not refused: %v", err)
		}
		f.s.Authenticate("bob", "guess", spray)
	}
	if f.auditRows() != rows {
		t.Fatalf("a throttled client kept writing audit events: %d", f.auditRows()-rows)
	}
	if _, err := f.s.Authenticate("alice", pw, spray); errCode(err) != CodeRateLimited {
		t.Fatalf("throttled client signed in: %v", err)
	}
	if _, err := f.s.Authenticate("bob", pw, "198.51.100.1"); err != nil {
		t.Fatalf("a throttled client's attempts locked bob out: %v", err)
	}
	if _, err := f.s.NewChallenge(spray); errCode(err) != CodeRateLimited {
		t.Fatalf("throttled client got an SSH challenge: %v", err)
	}
	if n := f.nameRows(); n > MaxClientFailures {
		t.Fatalf("refused attempts tracked: %d name failures", n)
	}
}

// A lockout at the sign-in form does not stop the signed-in user from signing
// (or the reverse): strangers can lock the form, not a working session.
func TestSignInLockoutLeavesSessions(t *testing.T) {
	f := setup(t)
	for i := 0; i < MaxFailures; i++ {
		f.s.Authenticate("alice", "wrong", "203.0.113.9")
	}
	if _, err := f.s.Authenticate("alice", pw, "192.0.2.1"); errCode(err) != CodeTooManyAttempts {
		t.Fatalf("not locked: %v", err)
	}
	if err := f.s.reauthenticate(f.alice, "alice", pw); err != nil {
		t.Fatalf("sign-in lockout blocked signing: %v", err)
	}
	for i := 0; i < MaxFailures; i++ {
		f.s.reauthenticate(f.bob, "bob", "wrong")
	}
	if err := f.s.reauthenticate(f.bob, "bob", pw); err == nil {
		t.Fatal("signing not locked after failed signatures")
	}
	if _, err := f.s.Authenticate("bob", pw, "192.0.2.1"); err != nil {
		t.Fatalf("signature lockout blocked sign-in: %v", err)
	}
	if f.countAudit("auth.lockout") != 2 {
		t.Fatalf("lockouts audited: %d", f.countAudit("auth.lockout"))
	}
}

// Unknown names lock like accounts, so a lockout does not reveal which names
// exist, but in their own allowance: "Alice" (no such user) cannot use up
// alice's.
func TestUnknownNames(t *testing.T) {
	f := setup(t)
	for i := 0; i < MaxFailures; i++ {
		f.s.Authenticate("Alice", "wrong", fmt.Sprintf("192.0.2.%d", i))
	}
	if _, err := f.s.Authenticate("Alice", pw, "192.0.2.99"); errCode(err) != CodeTooManyAttempts {
		t.Fatalf("unknown name not locked like an account: %v", err)
	}
	if _, err := f.s.Authenticate("alice", pw, "192.0.2.99"); err != nil {
		t.Fatalf("a look-alike name locked alice out: %v", err)
	}
	// Likewise for two names that both do not exist: "zed" answers as a real
	// account would after "Zed" is locked.
	for i := 0; i < MaxFailures; i++ {
		f.s.Authenticate("Zed", "wrong", fmt.Sprintf("192.0.2.%d", i))
	}
	if _, err := f.s.Authenticate("zed", "wrong", "192.0.2.99"); errCode(err) != "unauthorized" {
		t.Fatalf("locking Zed locked zed: %v", err)
	}
	// Email addresses match ignoring case, so they lock that way too.
	for i := 0; i < MaxFailures; i++ {
		f.s.Authenticate("Nobody@Example.org", "wrong", fmt.Sprintf("192.0.2.%d", i))
	}
	if _, err := f.s.Authenticate("nobody@example.org", "wrong", "192.0.2.99"); errCode(err) != CodeTooManyAttempts {
		t.Fatalf("email lockout depends on case: %v", err)
	}
	// In any script, as sign-in matches them (see TestNonASCIIEmailCase).
	for i := 0; i < MaxFailures; i++ {
		f.s.Authenticate("ÉMILE@example.org", "wrong", fmt.Sprintf("192.0.2.%d", i))
	}
	if _, err := f.s.Authenticate("émile@example.org", "wrong", "192.0.2.99"); errCode(err) != CodeTooManyAttempts {
		t.Fatalf("email lockout depends on non-ASCII case: %v", err)
	}
}

func (f *fixture) nameRows() int {
	var n int
	f.s.db.QueryRow("SELECT COUNT(*) FROM name_failures").Scan(&n)
	return n
}

// The in-memory tables stay bounded however many keys are tried, and a full
// table forgets the least used keys first: an attacker flooding it with new
// keys cannot reset a key that is nearly locked out, or one that is.
func TestWindowBounded(t *testing.T) {
	w := newWindow(3)
	now := time.Now()
	w.now = func() time.Time { return now }
	fail := func(key string) {
		if a, err := w.attempt(key); err == nil {
			a.fail()
		}
	}
	for range 3 {
		fail("spray")
	}
	fail("near")
	fail("near")
	for i := 0; i < 2*maxTracked; i++ {
		fail(fmt.Sprint(i))
		now = now.Add(time.Microsecond)
	}
	if w.size() > maxTracked {
		t.Fatalf("%d keys held", w.size())
	}
	if !w.blocked("spray") || func() error { _, err := w.take("spray"); return err }() != errBlocked {
		t.Fatal("a full table let a blocked key in again")
	}
	if near := w.keys["near"]; near == nil || len(near.times) != 2 {
		t.Fatal("a full table reset a nearly blocked key")
	}
	// Only a table full of blocked keys forgets one; it still takes new keys.
	w2 := newWindow(1)
	w2.now = w.now
	for i := 0; i < maxTracked; i++ {
		if a, err := w2.attempt(fmt.Sprint(i)); err == nil {
			a.fail()
		}
	}
	if a, err := w2.attempt("new"); err != nil {
		t.Fatalf("a full table refused a new key: %v", err)
	} else {
		a.fail()
	}
	if w2.size() != maxTracked {
		t.Fatalf("%d keys held", w2.size())
	}
	now = now.Add(FailureWindow + 2*time.Minute)
	fail("y")
	if w.size() != 1 {
		t.Fatalf("expired keys not swept: %d", w.size())
	}
}

// One IPv6 /48 has 65,536 /64 client keys; together they get
// MaxNetworkFailures, and the network's lockout is audited.
func TestNetworkLimit(t *testing.T) {
	f := setup(t)
	if network("2001:db8:7:1::/64") != "2001:db8:7::/48" || network("192.0.2.1") != "" || network("garbage") != "" {
		t.Fatal("network keys")
	}
	for i := 0; i < MaxNetworkFailures-1; i++ {
		a, err := f.s.clientAttempt(fmt.Sprintf("2001:db8:7:%x::/64", i))
		if err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
		a.fail()
	}
	if _, err := f.s.Authenticate("nobody", "guess", "2001:db8:7:ffff::/64"); errCode(err) != "unauthorized" {
		t.Fatal(err)
	}
	var detail string
	f.s.db.QueryRow("SELECT detail FROM audit WHERE action = 'auth.client_lockout'").Scan(&detail)
	if !strings.Contains(detail, "2001:db8:7::/48") {
		t.Fatalf("network lockout audit: %q", detail)
	}
	if _, err := f.s.Authenticate("alice", pw, "2001:db8:7:abcd::/64"); errCode(err) != CodeRateLimited {
		t.Fatalf("a fresh /64 in a locked /48: %v", err)
	}
	if _, err := f.s.NewChallenge("2001:db8:7:abcd::/64"); errCode(err) != CodeRateLimited {
		t.Fatalf("a locked /48 got an SSH challenge: %v", err)
	}
	if _, err := f.s.Authenticate("alice", pw, "2001:db8:8::/64"); err != nil {
		t.Fatalf("another /48: %v", err)
	}
	// A refused network reserves nothing in its /64s.
	if f.s.clients.keys["2001:db8:7:abcd::/64"] != nil {
		t.Fatal("a refused attempt was tracked for its /64")
	}
}

// Unknown names' failures are kept in the database like accounts', so a
// restart does not tell them apart: three failures, a restart and two more
// lock both.
func TestUnknownNamesSurviveRestart(t *testing.T) {
	f := setup(t)
	for i := 0; i < 3; i++ {
		f.s.Authenticate("alice", "guess", fmt.Sprintf("203.0.113.%d", i))
		f.s.Authenticate("zed", "guess", fmt.Sprintf("203.0.113.%d", i))
	}
	dir := f.s.dir
	f.s.Close()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.s = s
	t.Cleanup(func() { s.Close() })
	for _, n := range []string{"alice", "zed"} {
		for i := 0; i < 2; i++ {
			if _, err := s.Authenticate(n, "guess", fmt.Sprintf("198.51.100.%d", i)); errCode(err) != "unauthorized" {
				t.Fatalf("%s attempt %d: %v", n, i, err)
			}
		}
		if _, err := s.Authenticate(n, "guess", "198.51.100.9"); errCode(err) != CodeTooManyAttempts {
			t.Fatalf("%s not locked after a restart: %v", n, err)
		}
	}
	if f.countAudit("auth.lockout") != 2 {
		t.Fatalf("lockouts audited: %d", f.countAudit("auth.lockout"))
	}
}

// The unknown-name table holds at most maxTracked names, reloaded on
// restart, and a new name in a full table pushes out a little-used one, not
// a locked or nearly locked name.
func TestUnknownNamesBounded(t *testing.T) {
	f := setup(t)
	tx, err := f.s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Minute).UnixNano()
	for i := 0; i < MaxFailures; i++ {
		tx.Exec("INSERT INTO name_failures (name, at) VALUES ('locked', ?)", at+int64(i))
		if i > 0 {
			tx.Exec("INSERT INTO name_failures (name, at) VALUES ('near', ?)", at+int64(i))
		}
	}
	tx.Exec("INSERT INTO name_failures (name, at) VALUES ('stale', ?)", at-int64(FailureWindow))
	for i := 2; i < maxTracked+10; i++ {
		tx.Exec("INSERT INTO name_failures (name, at) VALUES (?, ?)", fmt.Sprint("filler", i), at+int64(i))
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	dir := f.s.dir
	f.s.Close()
	if f.s, err = Open(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.s.Close() })
	if f.s.names.size() != maxTracked {
		t.Fatalf("%d names loaded", f.s.names.size())
	}
	for i := 0; i < 20; i++ {
		if _, err := f.s.Authenticate(fmt.Sprint("new", i), "guess", fmt.Sprintf("192.0.2.%d", i)); errCode(err) != "unauthorized" {
			t.Fatal(err)
		}
	}
	var names int
	f.s.db.QueryRow("SELECT COUNT(DISTINCT name) FROM name_failures").Scan(&names)
	if names > maxTracked+10 || f.s.names.size() != maxTracked {
		t.Fatalf("%d names stored, %d held", names, f.s.names.size())
	}
	if _, err := f.s.Authenticate("locked", "guess", "198.51.100.1"); errCode(err) != CodeTooManyAttempts {
		t.Fatalf("a full table reset a locked name: %v", err)
	}
	if near := f.s.names.keys["near"]; near == nil || len(near.times) != MaxFailures-1 {
		t.Fatal("a full table reset a nearly locked name")
	}
	// Stored failures of forgotten names are deleted as names are added.
	f.s.Authenticate("one more", "guess", "198.51.100.2")
	f.s.db.QueryRow("SELECT COUNT(DISTINCT name) FROM name_failures").Scan(&names)
	if names != maxTracked {
		t.Fatalf("%d names stored once the table caught up", names)
	}
}

// Checks in progress are not failures: they make others wait a moment, give
// back only themselves, and never count towards a lockout.
func TestPendingChecks(t *testing.T) {
	w := newWindow(2)
	ok, _ := w.attempt("k")
	bad, _ := w.attempt("k")
	if _, err := w.take("k"); err != errBusy {
		t.Fatalf("full of checks in progress: %v", err)
	}
	if len(bad.fail()) != 0 {
		t.Fatal("lockout reported with one failure")
	}
	ok.done()
	if w.blocked("k") || len(w.keys["k"].times) != 1 {
		t.Fatal("a success gave back a failure")
	}
	// A check whose tally was forgotten to make room settles on that tally,
	// not on the key's new one.
	old, _ := w.attempt("e")
	delete(w.keys, "e")
	cur, _ := w.attempt("e")
	old.done()
	if w.keys["e"].pending != 1 {
		t.Fatalf("an old check settled on the new tally: %d pending", w.keys["e"].pending)
	}
	cur.done()
	f := setup(t)
	release, locked, err := f.s.accountAttempt(f.alice.ID, ScopeSignIn)
	for i := 1; i < MaxFailures && err == nil; i++ {
		_, _, err = f.s.accountAttempt(f.alice.ID, ScopeSignIn)
	}
	if locked || err != nil {
		t.Fatal(locked, err)
	}
	if _, err := f.s.Authenticate("alice", pw, "192.0.2.1"); errCode(err) != "busy" {
		t.Fatalf("checks in progress reported as a lockout: %v", err)
	}
	release()
}

// Concurrent attempts cannot overrun an account's or a client's allowance.
func TestConcurrentAttempts(t *testing.T) {
	f := setup(t)
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			f.s.Authenticate("alice", "wrong", fmt.Sprintf("192.0.2.%d", i))
		}()
		go func() {
			defer wg.Done()
			f.s.Authenticate(fmt.Sprintf("nobody%d", i), "wrong", "203.0.113.7")
		}()
	}
	wg.Wait()
	var alice, spray int
	f.s.db.QueryRow("SELECT COUNT(*) FROM audit WHERE action = 'auth.failure' AND target = 'alice'").Scan(&alice)
	f.s.db.QueryRow("SELECT COUNT(*) FROM audit WHERE action = 'auth.failure' AND target LIKE 'nobody%'").Scan(&spray)
	if alice != MaxFailures || spray != MaxClientFailures || f.countAudit("auth.client_lockout") != 1 {
		t.Fatalf("password checks: alice %d, sprayer %d, client lockouts %d", alice, spray, f.countAudit("auth.client_lockout"))
	}
}

// A client whose oldest failures expire may try again as they do, but its
// lockout is audited once per window.
func TestClientLockoutAuditedOnce(t *testing.T) {
	f := setup(t)
	now := time.Now()
	f.s.clients.now = func() time.Time { return now }
	start := now
	for i := 0; i < MaxClientFailures+3; i++ {
		if i == MaxClientFailures {
			now = start.Add(FailureWindow + time.Second/2)
		}
		if _, err := f.s.Authenticate(fmt.Sprintf("nobody%d", i), "wrong", "203.0.113.7"); errCode(err) != "unauthorized" {
			t.Fatalf("attempt %d: %v", i, err)
		}
		if !f.s.clients.blocked("203.0.113.7") {
			if i >= MaxClientFailures-1 {
				t.Fatalf("not locked after attempt %d", i)
			}
		}
		now = now.Add(time.Second)
	}
	if f.countAudit("auth.failure") != MaxClientFailures+3 || f.countAudit("auth.client_lockout") != 1 {
		t.Fatalf("failures %d, client lockouts %d", f.countAudit("auth.failure"), f.countAudit("auth.client_lockout"))
	}
}

// One client cannot hold every outstanding SSH challenge.
func TestChallengesPerClient(t *testing.T) {
	f := setup(t)
	for i := 0; i < maxClientChallenges; i++ {
		if _, err := f.s.NewChallenge("203.0.113.7"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.s.NewChallenge("203.0.113.7"); errCode(err) != CodeRateLimited {
		t.Fatalf("client exceeded its challenges: %v", err)
	}
	c, err := f.s.NewChallenge("198.51.100.1")
	if err != nil {
		t.Fatal(err)
	}
	if !f.s.takeChallenge(c, false, true) || len(f.s.chPerNet) != len(challengeLimits) || f.s.chOrder.Len() != maxClientChallenges {
		t.Fatalf("a used challenge still counts against its client: %v", f.s.chPerNet)
	}
}

// Many clients in one network, such as the /64s of one IPv6 /48 or the
// addresses of one IPv4 /24, cannot fill every outstanding challenge, so a
// flood from one place leaves sign-in open to everyone else.
func TestChallengesPerNetwork(t *testing.T) {
	f := setup(t)
	flood := func(client func(int) string) (refused int) {
		for i := 0; i < maxChallenges; i++ {
			if _, err := f.s.NewChallenge(client(i)); errCode(err) == CodeRateLimited {
				refused++
			} else if err != nil {
				t.Fatalf("client %s: %v", client(i), err)
			}
		}
		return refused
	}
	// 10,000 /64s from one /48, each well within its own limit.
	if n := flood(func(i int) string { return fmt.Sprintf("2001:db8:1:%x::/64", i) }); n != maxChallenges-challengeLimits[1].max {
		t.Fatalf("one /48 refused %d challenges", n)
	}
	// Addresses across one IPv4 /16: no /24 is over its limit, the /16 is.
	if n := flood(func(i int) string { return fmt.Sprintf("10.9.%d.%d", i%256, i/256) }); n != maxChallenges-challengeLimits[2].max {
		t.Fatalf("one /16 refused %d challenges", n)
	}
	if len(f.s.challenges) >= maxChallenges/2 {
		t.Fatalf("two networks hold %d challenges", len(f.s.challenges))
	}
	for _, client := range []string{"2001:db8:2::/64", "10.10.0.1", "192.0.2.1"} {
		if _, err := f.s.NewChallenge(client); err != nil {
			t.Fatalf("%s refused during the flood: %v", client, err)
		}
	}
	// Expired challenges stop counting, without a sweep of every challenge.
	f.s.chMu.Lock()
	f.s.expireChallenges(time.Now().Add(ChallengeTTL + time.Second))
	n, nets, order := len(f.s.challenges), len(f.s.chPerNet), f.s.chOrder.Len()
	f.s.chMu.Unlock()
	if n != 0 || nets != 0 || order != 0 {
		t.Fatalf("after expiry: %d challenges, %d networks, %d queued", n, nets, order)
	}
	if _, err := f.s.NewChallenge("2001:db8:1:ffff::/64"); err != nil {
		t.Fatalf("the /48 is still refused after its challenges expired: %v", err)
	}
}

func TestChallengeNets(t *testing.T) {
	for client, want := range map[string]string{
		"203.0.113.7":        "203.0.113.7/32 203.0.113.0/24 203.0.0.0/16",
		"2001:db8:1:2::/64":  "2001:db8:1:2::/64 2001:db8:1::/48 2001:db8::/32",
		"::ffff:203.0.113.7": "203.0.113.7/32 203.0.113.0/24 203.0.0.0/16",
		"@":                  "@",
	} {
		if got := strings.Join(challengeNets(client), " "); got != want {
			t.Errorf("%s: %s, want %s", client, got, want)
		}
	}
}

// Bad SSH signatures count against the client.
func TestBadSignaturesThrottleClient(t *testing.T) {
	f := setup(t)
	key := newSigner(t)
	if _, err := f.s.AddSSHKey(f.alice, f.alice, "", pubLine(key)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxClientFailures; i++ {
		c, _ := f.s.NewChallenge("203.0.113.7")
		f.s.AuthenticateSSH("203.0.113.7", "h", c, pubLine(key), "AAAA")
	}
	if _, err := f.s.NewChallenge("203.0.113.7"); errCode(err) != CodeRateLimited {
		t.Fatalf("bad signatures not throttled: %v", err)
	}
	if _, _, err := f.sshLogin(key, "h", "h"); err != nil {
		t.Fatalf("another client refused: %v", err)
	}
}

// A failure counted in a name's tally after the table forgot that name is
// audited but not stored, and the forgotten name's stored failures go: the
// table never holds more than the window.
func TestForgottenNameNotStored(t *testing.T) {
	f := setup(t)
	f.s.nameFailure("old", mustAttempt(t, f.s.names, "old"), map[string]any{}, nil)
	a := mustAttempt(t, f.s.names, "x")
	f.s.names.mu.Lock()
	delete(f.s.names.keys, "x")
	delete(f.s.names.keys, "old")
	f.s.names.evicted = append(f.s.names.evicted, "x", "old")
	f.s.names.mu.Unlock()
	if err := f.s.nameFailure("x", a, map[string]any{}, nil); err != nil {
		t.Fatal(err)
	}
	if n := f.nameRows(); n != 0 {
		t.Fatalf("%d failures stored for forgotten names", n)
	}
	if f.countAudit("auth.failure") != 2 {
		t.Fatal("the failure was not audited")
	}
}

func mustAttempt(t *testing.T, w *window, key string) *attempt {
	t.Helper()
	a, err := w.attempt(key)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// A transaction that fails after draining evicted names puts them back, so
// their stored failures are still deleted later.
func TestDrainedNamesRequeuedOnFailure(t *testing.T) {
	f := setup(t)
	f.s.names.requeue([]string{"old"})
	if _, err := f.s.db.Exec("CREATE TRIGGER fail BEFORE INSERT ON name_failures BEGIN SELECT RAISE(ABORT, 'refused'); END"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.nameFailure("x", mustAttempt(t, f.s.names, "x"), map[string]any{}, nil); err == nil {
		t.Fatal("the transaction did not fail")
	}
	if ev := f.s.names.evicted; len(ev) != 1 || ev[0] != "old" {
		t.Fatalf("evicted names after a failed transaction: %v", ev)
	}
}
