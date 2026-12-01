package store

// The server's secret key encrypts the two-factor (TOTP) secrets in the database,
// so a copy of willow.db alone, such as a leaked file or a database backup,
// does not give away anyone's second factor. The key is 32 random bytes in a
// file outside the database (secret.key in the data directory unless the
// server is told otherwise), made when a repository is first opened.
//
// Each secret is sealed with AES-256-GCM under a key derived from it, with
// the user id as associated data, so a sealed secret copied to another
// user's row does not open. meta.secret_key_id records which key sealed the
// secrets: a missing or different key is refused with the way to recover,
// never taken to mean "no two-factor".

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ryanbarlow97/willow/core"
)

// SecretKeyName is the key file's name in the data directory, where Open
// looks for it unless given SecretKeyFile.
const SecretKeyName = "secret.key"

const (
	secretKeyLen = 32
	sealedPrefix = "aead1:"
)

// Option changes how Open and OpenExisting open a repository.
type Option func(*openOptions)

type openOptions struct {
	keyFile string
	noKey   bool
	program string
}

// CommandName names the command an administrator runs on this server, where
// a message tells them what to run: "willow", unless a server built on
// Willow, which runs Willow's commands under its own name, says otherwise.
func CommandName(name string) Option { return func(o *openOptions) { o.program = name } }

// SecretKeyFile names the secret key file, instead of secret.key in the data
// directory. It is made if it does not exist and nothing is sealed yet.
func SecretKeyFile(path string) Option { return func(o *openOptions) { o.keyFile = path } }

// WithoutSecretKey opens the repository without its secret key, for
// recovering from a lost one: two-factor secrets can then only be deleted
// (ResetTwoFactor, ResetAllTwoFactor), not read or written.
func WithoutSecretKey() Option { return func(o *openOptions) { o.noKey = true } }

// SecretKeyError is a secret key that is missing or is not the one the
// repository's two-factor secrets were sealed with.
type SecretKeyError struct {
	msg  string
	mode bool // the key file's permissions are wrong, not the key
}

func (e *SecretKeyError) Error() string { return e.msg }

// ErrNoSecretKey is returned by two-factor operations on a repository opened
// WithoutSecretKey.
var ErrNoSecretKey = &core.Error{Code: "no_secret_key", Status: 503,
	Message: "two-factor secrets cannot be read: the server was started without its secret key"}

type secretKey struct {
	id   string      // identifies the key without revealing it
	aead cipher.AEAD // seals two-factor secrets
}

func newSecretKey(master []byte) (*secretKey, error) {
	m := hmac.New(sha256.New, master)
	m.Write([]byte("willow secret key id"))
	sub, err := hkdf.Key(sha256.New, master, nil, "willow two-factor secrets v1", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(sub)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &secretKey{id: hex.EncodeToString(m.Sum(nil)[:8]), aead: aead}, nil
}

func secretAD(userID int64) []byte { return fmt.Appendf(nil, "willow-two-factor:%d", userID) }

func isSealed(v string) bool { return strings.HasPrefix(v, sealedPrefix) }

// sealSecret encrypts a user's two-factor secret for the database.
func (s *Store) sealSecret(userID int64, secret string) (string, error) {
	if s.key == nil {
		return "", ErrNoSecretKey
	}
	return s.key.seal(userID, secret)
}

func (k *secretKey) seal(userID int64, secret string) (string, error) {
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	out := k.aead.Seal(nonce, nonce, []byte(secret), secretAD(userID))
	return sealedPrefix + base64.RawStdEncoding.EncodeToString(out), nil
}

// openSecret decrypts a user's two-factor secret from the database. A secret
// that is not sealed, does not decrypt, or belongs to another user is an
// error, so the sign-in fails rather than two-factor being skipped.
func (s *Store) openSecret(userID int64, sealed string) (string, error) {
	if s.key == nil {
		return "", ErrNoSecretKey
	}
	return s.key.open(userID, sealed)
}

func (k *secretKey) open(userID int64, sealed string) (string, error) {
	if !isSealed(sealed) {
		return "", fmt.Errorf("the two-factor secret of user %d is not encrypted", userID)
	}
	b, err := base64.RawStdEncoding.DecodeString(sealed[len(sealedPrefix):])
	n := k.aead.NonceSize()
	if err != nil || len(b) < n {
		return "", fmt.Errorf("the two-factor secret of user %d is damaged", userID)
	}
	p, err := k.aead.Open(nil, b[:n], b[n:], secretAD(userID))
	if err != nil {
		return "", fmt.Errorf("the two-factor secret of user %d does not decrypt with the secret key", userID)
	}
	return string(p), nil
}

// readKeyFile reads a key file: 32 bytes, base64-encoded on one line.
func readKeyFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil {
		return nil, err
	} else if runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 {
		return nil, &SecretKeyError{msg: fmt.Sprintf("%s can be read by other users (mode %v); make it readable only by the server's user, with 'chmod 600 %s'", path, st.Mode().Perm(), path), mode: true}
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	k, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(k) != secretKeyLen {
		return nil, &SecretKeyError{msg: fmt.Sprintf("%s is not a Willow secret key (it must hold %d random bytes, base64-encoded)", path, secretKeyLen)}
	}
	return k, nil
}

// createKeyFile makes a new key file readable only by its owner. It is
// written in full under a temporary name and then linked into place, so a
// crash never leaves a partial key, and a key made meanwhile by another
// process is kept and used instead.
func createKeyFile(path string) ([]byte, error) {
	k := make([]byte, secretKeyLen)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".secret-key-*")
	if err != nil {
		return nil, fmt.Errorf("create the secret key: %w", err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0o600); err == nil {
		if _, err = f.WriteString(base64.StdEncoding.EncodeToString(k) + "\n"); err == nil {
			err = f.Sync()
		}
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, fmt.Errorf("create the secret key: %w", err)
	}
	if err := os.Link(tmp, path); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return readKeyFile(path)
		}
		return nil, fmt.Errorf("create the secret key: %w", err)
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return k, nil
}

// setUpSecretKey loads (or, for a repository with nothing sealed yet, makes)
// the secret key, checks it is the one the repository's secrets are sealed
// with, and seals any secret stored in plain text by an earlier version.
func setUpSecretKey(db *sql.DB, path, program string) (*secretKey, error) {
	var want string
	if err := db.QueryRow("SELECT value FROM meta WHERE key = 'secret_key_id'").Scan(&want); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var total, sealed, users int
	if err := db.QueryRow("SELECT COUNT(*), COALESCE(SUM(secret LIKE ?), 0), COALESCE(SUM(enabled_at != ''), 0) FROM two_factor",
		sealedPrefix+"%").Scan(&total, &sealed, &users); err != nil {
		return nil, err
	}
	pinned := keyPinned(want, total, sealed)
	recovery := fmt.Sprintf("If the key is lost, '%s user reset-2fa --all' removes the authenticator app of the %d %s who %s it on, so they can set it up again; "+
		"users who also have security keys keep them and their recovery codes.",
		program, users, plural(users, "user", "users"), plural(users, "has", "have"))
	master, err := readKeyFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if pinned {
			return nil, &SecretKeyError{msg: fmt.Sprintf("the two-factor secrets in this repository are encrypted with a secret key (id %s) that is not at %s. "+
				"Restore that key file from its backup, or name it with --secret-key. %s", orUnrecorded(want), path, recovery)}
		}
		master, err = createKeyFile(path)
	}
	var ke *SecretKeyError
	if err != nil {
		if pinned && !(errors.As(err, &ke) && ke.mode) {
			return nil, &SecretKeyError{msg: fmt.Sprintf("%v. The two-factor secrets in this repository are encrypted with secret key id %s: "+
				"restore that key file from its backup, or name it with --secret-key. %s", err, orUnrecorded(want), recovery)}
		}
		return nil, err
	}
	k, err := newSecretKey(master)
	if err != nil {
		return nil, err
	}
	if pinned && k.id != want {
		return nil, &SecretKeyError{msg: fmt.Sprintf("%s (id %s) is not the secret key this repository's two-factor secrets are encrypted with (id %s). "+
			"Restore the right key file, or name it with --secret-key. %s", path, k.id, orUnrecorded(want), recovery)}
	}

	// Sealing secrets that were in plain text must not leave them in the
	// file: secure_delete zeroes the space their old values held, and a
	// truncating checkpoint, retried at every open until one completes,
	// moves the new pages into willow.db and empties the WAL.
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "PRAGMA secure_delete = ON"); err != nil {
		return nil, err
	}
	t, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer t.Rollback()
	// Only a repository that has never recorded a key (one from before
	// encryption) has secrets in plain text; in any other, a secret that is
	// not sealed is damage for willow verify to report.
	var recorded string
	err = t.QueryRow("SELECT value FROM meta WHERE key = 'secret_key_id'").Scan(&recorded)
	unkeyed := errors.Is(err, sql.ErrNoRows)
	if err != nil && !unkeyed {
		return nil, err
	}
	if err := bindSecretKey(t, k); err != nil {
		return nil, err
	}
	if unkeyed {
		if err := sealPlainSecrets(t, k); err != nil {
			return nil, err
		}
	}
	if err := t.Commit(); err != nil {
		return nil, err
	}
	var cleanup int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM meta WHERE key = 'secret_cleanup'").Scan(&cleanup); err != nil {
		return nil, err
	}
	if cleanup > 0 {
		var busy, logged, moved int
		err := conn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logged, &moved)
		if err == nil && busy == 0 {
			if _, err := conn.ExecContext(ctx, "DELETE FROM meta WHERE key = 'secret_cleanup'"); err != nil {
				return nil, err
			}
		}
	}
	return k, nil
}

// sealPlainSecrets seals the secrets an earlier version stored in plain text,
// and marks the database for the checkpoint that removes their old copies.
func sealPlainSecrets(t *sql.Tx, k *secretKey) error {
	rows, err := t.Query("SELECT f.user_id, u.username, f.secret FROM two_factor f JOIN users u ON u.id = f.user_id WHERE f.secret NOT LIKE ? ORDER BY f.user_id", sealedPrefix+"%")
	if err != nil {
		return err
	}
	type plain struct {
		id           int64
		name, secret string
	}
	var plains []plain
	for rows.Next() {
		var p plain
		if err := rows.Scan(&p.id, &p.name, &p.secret); err != nil {
			rows.Close()
			return err
		}
		plains = append(plains, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, p := range plains {
		v, err := k.seal(p.id, p.secret)
		if err != nil {
			return err
		}
		if _, err := t.Exec("UPDATE two_factor SET secret = ? WHERE user_id = ? AND secret = ?", v, p.id, p.secret); err != nil {
			return err
		}
		if err := appendAudit(t, System, "user.2fa_secret_encrypt", p.name, map[string]any{"key_id": k.id}); err != nil {
			return err
		}
	}
	if len(plains) > 0 {
		_, err = t.Exec("INSERT OR IGNORE INTO meta(key, value) VALUES ('secret_cleanup', '1')")
	}
	return err
}

// keyPinned reports whether the recorded key must be the one used: once a
// key is recorded, while any two-factor secret exists, and whenever any
// secret is sealed.
func keyPinned(want string, total, sealed int) bool { return sealed > 0 || (want != "" && total > 0) }

// bindSecretKey records k as the repository's secret key, inside the
// transaction that relies on it. Another key may replace the record only
// while no secret depends on it, so a process started with another key (or
// none, making a new one) cannot rebind a repository whose secrets this one
// seals.
func bindSecretKey(t querier, k *secretKey) error {
	var want string
	if err := t.QueryRow("SELECT value FROM meta WHERE key = 'secret_key_id'").Scan(&want); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if want == k.id {
		return nil
	}
	var total, sealed int
	if err := t.QueryRow("SELECT COUNT(*), COALESCE(SUM(secret LIKE ?), 0) FROM two_factor", sealedPrefix+"%").Scan(&total, &sealed); err != nil {
		return err
	}
	if keyPinned(want, total, sealed) {
		return &SecretKeyError{msg: fmt.Sprintf("this server's secret key (id %s) is not the one the repository's two-factor secrets are now encrypted with (id %s); "+
			"another server process opened the repository with a different key. Restart the server with the right key (--secret-key).", k.id, orUnrecorded(want))}
	}
	_, err := t.Exec("INSERT INTO meta(key, value) VALUES ('secret_key_id', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", k.id)
	return err
}

func orUnrecorded(id string) string {
	if id == "" {
		return "unrecorded"
	}
	return id
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// ResetAllTwoFactor is an administrator removing everyone's authenticator
// app, and discarding set-ups not yet confirmed, after the secret key is
// lost. It works on a repository opened WithoutSecretKey. Security keys need
// no secret key, so users who have them keep them and their recovery codes;
// for the others two-factor sign-in is off. It returns the users whose
// two-factor sign-in it turned off (off) and those who keep it with their
// security keys (kept).
func (s *Store) ResetAllTwoFactor(actor *User) (off, kept []string, err error) {
	if !actor.IsAdmin {
		return nil, nil, core.Forbidden("only administrators can reset two-factor authentication")
	}
	err = s.tx(func(t *sql.Tx) error {
		off, kept = nil, nil
		rows, err := t.Query(`SELECT u.username, (SELECT COUNT(*) FROM security_keys k WHERE k.user_id = u.id)
			FROM two_factor f JOIN users u ON u.id = f.user_id WHERE f.enabled_at != '' ORDER BY u.username`)
		if err != nil {
			return err
		}
		keys := map[string]int{}
		for rows.Next() {
			var n string
			var k int
			if err := rows.Scan(&n, &k); err != nil {
				rows.Close()
				return err
			}
			if keys[n] = k; k > 0 {
				kept = append(kept, n)
			} else {
				off = append(off, n)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if _, err := t.Exec("DELETE FROM recovery_codes WHERE user_id NOT IN (SELECT user_id FROM security_keys)"); err != nil {
			return err
		}
		if _, err := t.Exec("DELETE FROM two_factor"); err != nil {
			return err
		}
		for _, n := range append(append([]string(nil), off...), kept...) {
			if err := appendAudit(t, actor, "user.2fa_reset", n, map[string]any{"all": true, "security_keys": keys[n]}); err != nil {
				return err
			}
		}
		return nil
	})
	return off, kept, err
}
