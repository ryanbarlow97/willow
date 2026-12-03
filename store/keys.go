package store

import (
	"container/list"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"github.com/ryanbarlow97/willow/core"
	"github.com/ryanbarlow97/willow/sshauth"
)

// SSH keys are how wlw authenticates, as with git hosting: an administrator
// registers a user's SSH public keys (willow user add-key), or users register
// their own in Grove, and wlw proves it holds one of those keys to get a short-lived API
// token. Passwords are never sent by wlw except to sign records.

// SSHKey is a registered public key. The private key never reaches the
// server, except for the moment Grove generates a key pair for the user.
type SSHKey struct {
	ID          int64  `json:"id"`
	Username    string `json:"username"`
	Title       string `json:"title"`
	Type        string `json:"type"`
	PublicKey   string `json:"public_key"`
	Fingerprint string `json:"fingerprint"`
	CreatedAt   string `json:"created_at"`
	LastUsedAt  string `json:"last_used_at"`
}

const (
	// MaxSSHKeys bounds the keys one user may register.
	MaxSSHKeys = 50
	// TokenTTLKey is the life of an API token obtained with an SSH key. wlw
	// gets a new one with the key whenever it expires.
	TokenTTLKey = 12 * time.Hour
	// ChallengeTTL is how long a sign-in challenge may be answered.
	ChallengeTTL = 2 * time.Minute

	maxChallenges     = 10000
	maxChallengeTries = 10
	maxKeyTitle       = 100
)

const keyCols = "k.id, u.username, k.title, k.key_type, k.public_key, k.fingerprint, k.created_at, k.last_used_at"

func scanKey(row interface{ Scan(...any) error }) (*SSHKey, error) {
	var k SSHKey
	if err := row.Scan(&k.ID, &k.Username, &k.Title, &k.Type, &k.PublicKey, &k.Fingerprint, &k.CreatedAt, &k.LastUsedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, core.NotFound("SSH key not found")
		}
		return nil, err
	}
	return &k, nil
}

// SSHKeys lists a user's keys, newest first.
func (s *Store) SSHKeys(owner *User) ([]SSHKey, error) {
	rows, err := s.db.Query("SELECT "+keyCols+" FROM ssh_keys k JOIN users u ON u.id = k.user_id WHERE k.user_id = ? ORDER BY k.id DESC", owner.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SSHKey{}
	for rows.Next() {
		k, err := scanKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *k)
	}
	return out, rows.Err()
}

// AddSSHKey registers a public key (one authorized_keys line) for owner. The
// actor is the owner, or an administrator.
func (s *Store) AddSSHKey(actor, owner *User, title, publicKey string) (*SSHKey, error) {
	pub, comment, err := sshauth.ParseNewPublicKey(publicKey)
	if err != nil {
		return nil, core.BadRequest("%s", err.Error())
	}
	if strings.TrimSpace(title) == "" {
		title = comment
	}
	return s.addKey(actor, owner, title, pub, "sshkey.add")
}

// GenerateSSHKey creates an Ed25519 key pair for the user, registers the
// public key and returns the private key in OpenSSH format, encrypted with
// passphrase when one is given. The private key is not kept: this is the only
// time anyone sees it.
func (s *Store) GenerateSSHKey(u *User, title, passphrase string) (*SSHKey, []byte, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	spub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return nil, nil, err
	}
	comment := u.Username + "@willow"
	var block *pem.Block
	if passphrase != "" {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(priv, comment, []byte(passphrase))
	} else {
		block, err = ssh.MarshalPrivateKey(priv, comment)
	}
	if err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(title) == "" {
		title = "Generated in Grove"
	}
	k, err := s.addKey(u, u, title, spub, "sshkey.generate")
	if err != nil {
		return nil, nil, err
	}
	return k, pem.EncodeToMemory(block), nil
}

func (s *Store) addKey(actor, owner *User, title string, pub ssh.PublicKey, action string) (*SSHKey, error) {
	if actor.ID != owner.ID && !actor.IsAdmin {
		return nil, core.Forbidden("you can only add SSH keys to your own account")
	}
	if !owner.Active {
		return nil, core.BadRequest("%s is deactivated", owner.Username)
	}
	title = strings.Join(strings.Fields(title), " ")
	if title == "" {
		title = "SSH key"
	}
	if utf8.RuneCountInString(title) > maxKeyTitle {
		title = string([]rune(title)[:maxKeyTitle])
	}
	fp := ssh.FingerprintSHA256(pub)
	var id int64
	err := s.tx(func(t *sql.Tx) error {
		var n int
		if err := t.QueryRow("SELECT COUNT(*) FROM ssh_keys WHERE user_id = ?", owner.ID).Scan(&n); err != nil {
			return err
		}
		if n >= MaxSSHKeys {
			return core.BadRequest("an account can have at most %d SSH keys; delete one you no longer use", MaxSSHKeys)
		}
		res, err := t.Exec(`INSERT INTO ssh_keys(user_id, title, key_type, public_key, fingerprint, created_at) VALUES (?,?,?,?,?,?)`,
			owner.ID, title, pub.Type(), sshauth.MarshalPublicKey(pub), fp, core.Now())
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return core.BadRequest("this key is already registered; each key can belong to only one account")
			}
			return err
		}
		id, _ = res.LastInsertId()
		return appendAudit(t, actor, action, owner.Username, map[string]any{"title": title, "fingerprint": fp, "type": pub.Type()})
	})
	if err != nil {
		return nil, err
	}
	return scanKey(s.db.QueryRow("SELECT "+keyCols+" FROM ssh_keys k JOIN users u ON u.id = k.user_id WHERE k.id = ?", id))
}

// DeleteSSHKey removes one of the actor's own keys and revokes every API
// token obtained with it. (Deactivating a user refuses all of their keys.)
func (s *Store) DeleteSSHKey(actor *User, id int64) error {
	return s.tx(func(t *sql.Tx) error {
		k, err := scanKey(t.QueryRow("SELECT "+keyCols+" FROM ssh_keys k JOIN users u ON u.id = k.user_id WHERE k.id = ?", id))
		if err != nil {
			return err
		}
		if k.Username != actor.Username {
			return core.NotFound("SSH key not found")
		}
		if _, err := t.Exec("DELETE FROM tokens WHERE key_id = ?", id); err != nil {
			return err
		}
		if _, err := t.Exec("DELETE FROM ssh_keys WHERE id = ?", id); err != nil {
			return err
		}
		return appendAudit(t, actor, "sshkey.delete", k.Username, map[string]any{"title": k.Title, "fingerprint": k.Fingerprint})
	})
}

// ---------------------------------------------------------------- sign-in challenges

type challenge struct {
	expires time.Time
	tries   int
	nets    []string      // the client's networks, one per challengeLimits entry
	order   *list.Element // its place in s.chOrder
}

// challengeLimits caps the challenges outstanding for one client and for
// the networks around it, so that nobody holding a large block of addresses
// (an IPv6 /48 has 65,536 /64s) can fill maxChallenges and stop everyone
// else from signing in. Each entry is a prefix length for IPv4 and for IPv6
// and the challenges that prefix may hold. The first is ClientKey's client:
// an IPv4 address or an IPv6 /64.
var challengeLimits = []struct{ v4, v6, max int }{
	{32, 64, maxClientChallenges},
	{24, 48, 100},
	{16, 32, 1000},
}

// challengeNets returns the networks client (a ClientKey) belongs to, one
// per challengeLimits entry, or only client itself when it is not an address.
func challengeNets(client string) []string {
	a, err := netip.ParseAddr(client)
	if err != nil {
		p, perr := netip.ParsePrefix(client)
		if perr != nil {
			return []string{client}
		}
		a = p.Addr()
	}
	a = a.Unmap().WithZone("")
	nets := make([]string, len(challengeLimits))
	for i, l := range challengeLimits {
		bits := l.v6
		if a.Is4() {
			bits = l.v4
		}
		nets[i] = netip.PrefixFrom(a, bits).Masked().String()
	}
	return nets
}

// dropChallenge forgets a challenge; s.chMu is held.
func (s *Store) dropChallenge(k string, c *challenge) {
	delete(s.challenges, k)
	s.chOrder.Remove(c.order)
	for _, n := range c.nets {
		if s.chPerNet[n]--; s.chPerNet[n] <= 0 {
			delete(s.chPerNet, n)
		}
	}
}

// expireChallenges forgets challenges whose time is up; s.chMu is held.
// Challenges expire in the order they were issued, so only the oldest are
// looked at: a refused request costs nothing like a scan of every challenge.
func (s *Store) expireChallenges(now time.Time) {
	for e := s.chOrder.Front(); e != nil; e = s.chOrder.Front() {
		k := e.Value.(string)
		c := s.challenges[k]
		if !now.After(c.expires) {
			return
		}
		s.dropChallenge(k, c)
	}
}

// NewChallenge issues a one-time sign-in challenge to client (its address).
// Challenges live in memory: a server restart only makes clients ask again.
// A client, and each network around it, may hold only so many at once
// (challengeLimits), so no one client or network can use up maxChallenges;
// past its limit a client is refused with rate_limited until some of its
// challenges are used or expire.
func (s *Store) NewChallenge(client string) (string, error) {
	if s.clientBlocked(client) {
		return "", rateLimited()
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	c := hex.EncodeToString(raw)
	nets := challengeNets(client)
	s.chMu.Lock()
	defer s.chMu.Unlock()
	now := time.Now()
	s.expireChallenges(now)
	for i, n := range nets {
		if s.chPerNet[n] >= challengeLimits[i].max {
			return "", &core.Error{Code: CodeRateLimited, Status: 429,
				Message: "too many sign-ins in progress from your network; try again in a minute"}
		}
	}
	if len(s.challenges) >= maxChallenges {
		return "", &core.Error{Code: "busy", Message: "too many sign-ins in progress; try again in a minute", Status: 503}
	}
	s.challenges[c] = &challenge{expires: now.Add(ChallengeTTL), nets: nets, order: s.chOrder.PushBack(c)}
	for _, n := range nets {
		s.chPerNet[n]++
	}
	return c, nil
}

// takeChallenge checks that chal is outstanding. With try, it counts a
// signature check against it; with consume, it uses it up. A challenge is
// gone after a successful sign-in, maxChallengeTries signature checks, or
// ChallengeTTL.
func (s *Store) takeChallenge(chal string, try, consume bool) bool {
	s.chMu.Lock()
	defer s.chMu.Unlock()
	c, ok := s.challenges[chal]
	if !ok {
		return false
	}
	if try {
		c.tries++
	}
	if time.Now().After(c.expires) || c.tries > maxChallengeTries {
		s.dropChallenge(chal, c)
		return false
	}
	if consume {
		s.dropChallenge(chal, c)
	}
	return true
}

// AuthenticateSSH checks that the caller holds a registered key: sig must be
// the key's signature of challenge for host, the host this server answers to.
// Asking about unregistered keys does not use up the challenge, so a client
// can offer every key it has. A signature that does not verify counts as a
// failed sign-in from client.
func (s *Store) AuthenticateSSH(client, host, chal, publicKey, signature string) (*User, *SSHKey, error) {
	ca, err := s.clientAttempt(client)
	if err != nil {
		return nil, nil, err
	}
	defer ca.done()
	expired := core.Unauthorized("the sign-in challenge has expired; try again")
	if !s.takeChallenge(chal, false, false) {
		return nil, nil, expired
	}
	pub, _, err := sshauth.ParsePublicKey(publicKey)
	if err != nil {
		return nil, nil, core.BadRequest("%s", err.Error())
	}
	fp := ssh.FingerprintSHA256(pub)
	k, err := scanKey(s.db.QueryRow("SELECT "+keyCols+" FROM ssh_keys k JOIN users u ON u.id = k.user_id WHERE k.fingerprint = ?", fp))
	if err != nil {
		if isNotFound(err) {
			return nil, nil, &core.Error{Code: "unknown_key", Status: 401,
				Message: "SSH key " + fp + " is not registered on this server; an administrator can register it with '" + s.program + " user add-key', or add it yourself in Grove under Settings, SSH keys"}
		}
		return nil, nil, err
	}
	u, err := s.UserByName(k.Username)
	if err != nil {
		return nil, nil, err
	}
	if !s.takeChallenge(chal, true, false) {
		return nil, nil, expired
	}
	sig, err := sshauth.DecodeSignature(signature)
	if err == nil {
		err = sshauth.Verify(pub, host, chal, sig)
	}
	if err != nil {
		lockouts := ca.fail()
		if err := s.tx(func(t *sql.Tx) error {
			if err := appendAudit(t, System, "auth.key_failure", u.Username, map[string]any{"fingerprint": fp, "client": client}); err != nil {
				return err
			}
			return auditClientLockout(t, lockouts)
		}); err != nil {
			return nil, nil, err
		}
		return nil, nil, core.Unauthorized("the SSH signature did not verify")
	}
	if !u.Active {
		return nil, nil, core.Unauthorized("%s is deactivated", u.Username)
	}
	if !s.takeChallenge(chal, false, true) {
		return nil, nil, expired // a concurrent request used it first
	}
	return u, k, nil
}

func isNotFound(err error) bool {
	var we *core.Error
	return errors.As(err, &we) && we.Status == 404
}

// IssueKeyToken creates an API token for a user who proved they hold key.
// Deleting the key revokes the token.
func (s *Store) IssueKeyToken(u *User, k *SSHKey, label string) (string, time.Time, error) {
	exp := time.Now().UTC().Add(TokenTTLKey)
	tok, err := s.issueToken(u, label, k, exp, map[string]any{"label": label, "fingerprint": k.Fingerprint})
	return tok, exp, err
}

// ClientNetworks returns the networks client (an api.ClientKey) belongs to,
// narrowest first (its /32 or /64, /24 or /48, /16 or /32), for limiting
// what one client or network may hold at once.
func ClientNetworks(client string) []string { return challengeNets(client) }
