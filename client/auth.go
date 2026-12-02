package client

import (
	"cmp"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/ryanbarlow97/willow/api"
	"github.com/ryanbarlow97/willow/core"
	"github.com/ryanbarlow97/willow/sshauth"
)

// wlw authenticates with an SSH key registered on the server, as git does
// with a git host. It asks the server for a challenge, signs it with the key and
// gets an API token that lasts TokenTTLKey; when the token expires it signs
// in again with the same key, so after 'wlw login' users never sign in again
// until they change keys.

// DefaultKeyFiles are tried, in order, after the SSH agent's keys.
// willow_ed25519 is the name Grove, the web platform, suggests for a key it
// generates.
var DefaultKeyFiles = []string{"willow_ed25519", "id_ed25519", "id_ecdsa", "id_rsa"}

// PassphrasePrompt asks for the passphrase of an encrypted key file. wlw sets
// it when it can prompt; when nil, encrypted key files are skipped.
var PassphrasePrompt func(path string) ([]byte, error)

// keyCandidate is a key wlw may sign in with. Keys in encrypted files are
// loaded (asking for the passphrase) only when they are reached.
type keyCandidate struct {
	signer ssh.Signer
	pub    ssh.PublicKey // known before loading, when the file records it
	file   string        // private key file; "" for an agent key
}

func (k keyCandidate) String() string {
	pub := k.publicKey()
	name := k.file
	if name == "" {
		name = "ssh-agent"
	}
	if pub == nil {
		return name
	}
	return ssh.FingerprintSHA256(pub) + " (" + name + ")"
}

func sshDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".ssh"
	}
	return filepath.Join(home, ".ssh")
}

// agentConn connects to the running SSH agent: SSH_AUTH_SOCK, or on Windows
// the OpenSSH agent's named pipe.
func agentConn() io.ReadWriteCloser {
	sock := os.Getenv("SSH_AUTH_SOCK")
	if runtime.GOOS == "windows" && (sock == "" || strings.HasPrefix(sock, `\\.\pipe\`)) {
		if sock == "" {
			sock = `\\.\pipe\openssh-ssh-agent`
		}
		if f, err := os.OpenFile(sock, os.O_RDWR, 0); err == nil {
			return f
		}
		return nil
	}
	if sock == "" {
		return nil
	}
	c, err := net.DialTimeout("unix", sock, 5*time.Second)
	if err != nil {
		return nil
	}
	return c
}

func loadKeyFile(path string, prompt bool) (ssh.Signer, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	signer, err := ssh.ParsePrivateKey(b)
	var missing *ssh.PassphraseMissingError
	if errors.As(err, &missing) {
		if !prompt || PassphrasePrompt == nil {
			return nil, fmt.Errorf("%s is encrypted with a passphrase; load it into ssh-agent or sign in from a terminal", path)
		}
		pp, perr := PassphrasePrompt(path)
		if perr != nil {
			return nil, perr
		}
		signer, err = ssh.ParsePrivateKeyWithPassphrase(b, pp)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := sshauth.Allowed(signer.PublicKey()); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return signer, nil
}

// keyFile reads a private key file without asking for a passphrase: an
// unencrypted key comes back loaded, an encrypted one with only its public
// key (when the file records it), to load later.
func keyFile(path string) (keyCandidate, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return keyCandidate{}, err
	}
	signer, err := ssh.ParsePrivateKey(b)
	var missing *ssh.PassphraseMissingError
	if errors.As(err, &missing) {
		return keyCandidate{pub: missing.PublicKey, file: path}, nil
	}
	if err != nil {
		return keyCandidate{}, fmt.Errorf("%s: %w", path, err)
	}
	return keyCandidate{signer: signer, file: path}, nil
}

func (k keyCandidate) publicKey() ssh.PublicKey {
	if k.signer != nil {
		return k.signer.PublicKey()
	}
	return k.pub
}

// keyCandidates lists the keys to try, in order: the agent's keys, then key
// files, with encrypted files last. With identity, only that file's key (from
// the agent if it is loaded there). With want (a fingerprint), only that key:
// renewal never switches key.
func keyCandidates(identity, want string) ([]keyCandidate, func(), error) {
	done := func() {}
	var files []keyCandidate
	if identity != "" {
		k, err := keyFile(identity)
		if err != nil && want == "" {
			return nil, done, err
		}
		if err == nil {
			files = append(files, k)
			if p := k.publicKey(); p != nil && want == "" {
				if err := sshauth.Allowed(p); err != nil {
					return nil, done, fmt.Errorf("%s: %w", identity, err)
				}
				want = ssh.FingerprintSHA256(p)
			}
		}
	} else {
		for _, name := range DefaultKeyFiles {
			if k, err := keyFile(filepath.Join(sshDir(), name)); err == nil {
				files = append(files, k)
			}
		}
	}
	var out, encrypted []keyCandidate
	seen := map[string]bool{}
	add := func(k keyCandidate) {
		pub := k.publicKey()
		if pub == nil { // an encrypted file that does not record its public key
			if want == "" || identity != "" {
				encrypted = append(encrypted, k)
			}
			return
		}
		fp := ssh.FingerprintSHA256(pub)
		if seen[fp] || (want != "" && fp != want) || sshauth.Allowed(pub) != nil {
			return
		}
		seen[fp] = true
		if k.signer == nil {
			encrypted = append(encrypted, k)
		} else {
			out = append(out, k)
		}
	}
	if identity == "" || want != "" {
		if conn := agentConn(); conn != nil {
			done = func() { conn.Close() }
			if signers, err := agent.NewClient(conn).Signers(); err == nil {
				for _, s := range signers {
					add(keyCandidate{signer: s})
				}
			}
		}
	}
	for _, k := range files {
		add(k)
	}
	return append(out, encrypted...), done, nil
}

// LoginResult is a successful sign-in.
type LoginResult struct {
	api.LoginResponse
	File string // key file used; "" for an agent key
}

// Login signs in to server with an SSH key and returns a fresh API token.
// identity names a private key file; when empty wlw tries the agent and the
// default key files. want, when set, is the only key fingerprint to use.
func Login(server, identity, want, label string) (*LoginResult, error) {
	u, err := url.Parse(server)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid server %q", server)
	}
	keys, done, err := keyCandidates(identity, want)
	defer done()
	if err != nil {
		return nil, err
	}
	settings := server + "/settings/keys" // Grove's page for a user's own keys
	if len(keys) == 0 {
		if want != "" {
			return nil, fmt.Errorf("the SSH key you signed in with (%s) is not in ssh-agent or %s; run 'wlw login %s'", want, cmp.Or(identity, sshDir()), server)
		}
		return nil, fmt.Errorf("no SSH key found. Create one with 'ssh-keygen -t ed25519' and have its .pub file registered on the server: "+
			"an administrator does that with 'willow user add-key'. If the server runs Grove, add it yourself at %s, "+
			"or generate one there and save it as %s", settings, filepath.Join(sshDir(), DefaultKeyFiles[0]))
	}
	r := NewRemote(server, "")
	var ch api.ChallengeResponse
	if err := r.Post("/auth/challenge", struct{}{}, &ch); err != nil {
		return nil, signInRefused(server, err)
	}
	var tried []string
	for _, k := range keys {
		if k.signer == nil {
			if k.signer, err = loadKeyFile(k.file, true); err != nil {
				tried = append(tried, err.Error())
				continue
			}
			if want != "" && ssh.FingerprintSHA256(k.signer.PublicKey()) != want {
				continue
			}
			// The passphrase may have taken a while: start a fresh challenge.
			if err := r.Post("/auth/challenge", struct{}{}, &ch); err != nil {
				return nil, signInRefused(server, err)
			}
		}
		sig, err := sshauth.Sign(rand.Reader, k.signer, u.Host, ch.Challenge)
		if err != nil {
			tried = append(tried, k.String()+": "+err.Error())
			continue
		}
		var res api.LoginResponse
		err = r.Post("/auth/ssh", api.SSHLoginRequest{Challenge: ch.Challenge, Host: u.Host,
			PublicKey: sshauth.MarshalPublicKey(k.signer.PublicKey()), Signature: sshauth.EncodeSignature(sig), Label: label}, &res)
		var we *core.Error
		if errors.As(err, &we) && we.Code == "unknown_key" {
			tried = append(tried, k.String())
			continue
		}
		if err != nil {
			return nil, signInRefused(server, err)
		}
		// Keep the -i file even when the agent's copy signed, so renewal
		// still works once the agent is gone.
		return &LoginResult{LoginResponse: res, File: cmp.Or(k.file, identity)}, nil
	}
	if want != "" {
		return nil, fmt.Errorf("could not sign in to %s with the SSH key you signed in with (%s); run 'wlw login %s'\n  %s",
			server, want, server, strings.Join(tried, "\n  "))
	}
	return nil, fmt.Errorf("none of your SSH keys is registered on %s. An administrator registers one with 'willow user add-key'; "+
		"if the server runs Grove, add one yourself at %s. Then run 'wlw login' again.\nTried:\n  %s",
		server, settings, strings.Join(tried, "\n  "))
}

// signInRefused says which server refused a sign-in when it is limiting
// sign-ins (rate_limited, 429) or has too many in progress (busy, 503), so
// that an automatic sign-in before some other command is not mistaken for
// that command failing. It keeps the error's code and status for wlw --json.
// Other errors are returned as they are.
func signInRefused(server string, err error) error {
	var we *core.Error
	if errors.As(err, &we) && (we.Status == http.StatusTooManyRequests || we.Status == http.StatusServiceUnavailable) {
		return &core.Error{Code: we.Code, Status: we.Status, Message: "cannot sign in to " + server + ": " + we.Message}
	}
	return err
}

// Connect returns a Remote for server that, whenever it has no valid token,
// signs in again with the key and account of the last 'wlw login', and saves
// the new token. It never signs in with a different key or as someone else.
func Connect(server string) (*Remote, string) {
	creds := LoadCredentials()
	c := creds.Servers[server]
	r := NewRemote(server, "")
	if t, err := time.Parse(time.RFC3339, c.ExpiresAt); err == nil && time.Until(t) > time.Minute {
		r.Token = c.Token
	}
	r.Refresh = func() (string, error) {
		if c.Key == "" || c.Username == "" {
			return "", fmt.Errorf("not signed in to %s: run 'wlw login %s'", server, server)
		}
		host, _ := os.Hostname()
		res, err := Login(server, c.Identity, c.Key, "wlw@"+host)
		if err != nil {
			return "", err
		}
		if res.User.Username != c.Username {
			return "", fmt.Errorf("the SSH key now belongs to %s, not %s; run 'wlw login %s'", res.User.Username, c.Username, server)
		}
		// The new token works for this command even if it cannot be saved.
		if c, err = SaveLogin(server, res, false); err != nil {
			fmt.Fprintf(os.Stderr, "wlw: warning: signed in again but could not save the sign-in: %v\n", err)
		}
		return res.Token, nil
	}
	return r, c.Username
}

// SaveLogin records a sign-in in the credentials file and returns the entry.
// makeDefault also makes server the default for commands run outside a
// working copy.
func SaveLogin(server string, res *LoginResult, makeDefault bool) (ServerCred, error) {
	creds := LoadCredentials()
	c := ServerCred{Username: res.User.Username, Token: res.Token, ExpiresAt: res.ExpiresAt, Key: res.Key, Identity: res.File}
	if res.File != "" {
		if abs, err := filepath.Abs(res.File); err == nil {
			c.Identity = abs
		}
	}
	creds.Servers[server] = c
	if makeDefault || creds.Default == "" {
		creds.Default = server
	}
	return c, creds.Save()
}
