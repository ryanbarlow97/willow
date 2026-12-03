package client

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/ryanbarlow97/willow/api"
	"github.com/ryanbarlow97/willow/core"
	"github.com/ryanbarlow97/willow/sshauth"
	"github.com/ryanbarlow97/willow/store"
)

// TestSSHLogin signs in with a key from ~/.ssh, then keeps working after the
// token is revoked by signing in again with the same key on its own.
func TestSSHLogin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SSH_AUTH_SOCK", "")
	t.Setenv("WILLOW_CONFIG_DIR", t.TempDir())
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	alice, _ := s.CreateUser(nil, "alice", "Alice Example", "alice@example.org", pw, store.RoleProgrammer)
	mux := http.NewServeMux()
	mux.Handle("/api/v1/", http.StripPrefix("/api/v1", (&api.Server{Store: s}).Handler()))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// No key at all: a helpful error.
	if _, err := Login(srv.URL, "", "", "test"); err == nil {
		t.Fatal("login without a key")
	}
	// An unregistered id_ed25519 and a registered willow_ed25519.
	os.MkdirAll(filepath.Join(home, ".ssh"), 0o700)
	writeKey := func(name string) ssh.Signer {
		_, priv, _ := ed25519.GenerateKey(rand.Reader)
		block, _ := ssh.MarshalPrivateKey(priv, "")
		os.WriteFile(filepath.Join(home, ".ssh", name), pem.EncodeToMemory(block), 0o600)
		sg, _ := ssh.NewSignerFromKey(priv)
		return sg
	}
	writeKey("id_ed25519")
	if _, err := Login(srv.URL, "", "", "test"); err == nil {
		t.Fatal("login with an unregistered key")
	}
	k := writeKey("willow_ed25519")
	if _, err := s.AddSSHKey(alice, alice, "", sshauth.MarshalPublicKey(k.PublicKey())); err != nil {
		t.Fatal(err)
	}
	res, err := Login(srv.URL, "", "", "test")
	if err != nil {
		t.Fatal(err)
	}
	if res.User.Username != "alice" || res.File != filepath.Join(home, ".ssh", "willow_ed25519") {
		t.Fatalf("signed in as %s with %s", res.User.Username, res.File)
	}
	if _, err := SaveLogin(srv.URL, res, true); err != nil {
		t.Fatal(err)
	}

	r, user := Connect(srv.URL)
	var me store.User
	if err := r.Get("/me", nil, &me); err != nil || user != "alice" {
		t.Fatalf("me: %v", err)
	}
	// Revoke the token: the next request signs in again and succeeds.
	if err := s.RevokeToken(r.Token); err != nil {
		t.Fatal(err)
	}
	old := r.Token
	if err := r.Get("/me", nil, &me); err != nil || r.Token == old {
		t.Fatalf("no silent re-login: %v", err)
	}
	if c := LoadCredentials().Servers[srv.URL]; c.Token != r.Token {
		t.Fatal("new token not saved")
	}
	// An expired saved token is replaced before the first request.
	creds := LoadCredentials()
	c := creds.Servers[srv.URL]
	c.ExpiresAt = time.Now().Add(-time.Hour).Format(time.RFC3339)
	creds.Servers[srv.URL] = c
	creds.Save()
	r2, _ := Connect(srv.URL)
	if r2.Token != "" {
		t.Fatal("expired token used")
	}
	if err := r2.Get("/me", nil, &me); err != nil {
		t.Fatal(err)
	}
	// The retired password endpoint explains what to do.
	if err := NewRemote(srv.URL, "").Post("/auth/token", map[string]string{"username": "alice", "password": pw}, nil); err == nil {
		t.Fatal("password login still works")
	}
}

// startAgent serves keys over a unix socket as ssh-agent does.
func startAgent(t *testing.T, keys ...any) {
	ring := agent.NewKeyring()
	for _, k := range keys {
		ring.Add(agent.AddedKey{PrivateKey: k})
	}
	sock := filepath.Join(t.TempDir(), "agent.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skip("no unix sockets:", err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go agent.ServeAgent(ring, c)
		}
	}()
	t.Setenv("SSH_AUTH_SOCK", sock)
}

// TestAgentKeyAndRenewal signs in with an RSA key from ssh-agent without
// asking for the passphrase of an unrelated encrypted key file, and renews
// only with the key it signed in with.
func TestAgentKeyAndRenewal(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("WILLOW_CONFIG_DIR", t.TempDir())
	s, _ := store.Open(t.TempDir())
	defer s.Close()
	alice, _ := s.CreateUser(nil, "alice", "Alice Example", "alice@example.org", pw, store.RoleProgrammer)
	bob, _ := s.CreateUser(nil, "bob", "Bob Example", "bob@example.org", pw, store.RoleProgrammer)
	mux := http.NewServeMux()
	mux.Handle("/api/v1/", http.StripPrefix("/api/v1", (&api.Server{Store: s}).Handler()))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	rsaKey, _ := rsa.GenerateKey(rand.Reader, 3072)
	_, bobKey, _ := ed25519.GenerateKey(rand.Reader)
	startAgent(t, rsaKey, bobKey)
	agentRSA, _ := ssh.NewSignerFromKey(rsaKey)
	agentBob, _ := ssh.NewSignerFromKey(bobKey)
	k, _ := s.AddSSHKey(alice, alice, "", sshauth.MarshalPublicKey(agentRSA.PublicKey()))
	s.AddSSHKey(bob, bob, "", sshauth.MarshalPublicKey(agentBob.PublicKey()))
	// An encrypted default key file that is not needed.
	os.MkdirAll(filepath.Join(home, ".ssh"), 0o700)
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	block, _ := ssh.MarshalPrivateKeyWithPassphrase(other, "", []byte("pp"))
	os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519"), pem.EncodeToMemory(block), 0o600)
	prompted := false
	PassphrasePrompt = func(string) ([]byte, error) { prompted = true; return []byte("pp"), nil }
	defer func() { PassphrasePrompt = nil }()

	// Alice's RSA key comes first in the agent, so login picks it.
	res, err := Login(srv.URL, "", "", "test")
	if err != nil || res.User.Username != "alice" || res.File != "" {
		t.Fatalf("agent login: %v", err)
	}
	if prompted {
		t.Fatal("asked for the passphrase of a key that was not needed")
	}
	SaveLogin(srv.URL, res, true)
	// Delete alice's key: renewal must fail, not sign in as bob.
	r, _ := Connect(srv.URL)
	if err := s.DeleteSSHKey(alice, k.ID); err != nil {
		t.Fatal(err)
	}
	var me store.User
	if err := r.Get("/me", nil, &me); err == nil {
		t.Fatalf("renewed as %s with another key", me.Username)
	}
	if c := LoadCredentials().Servers[srv.URL]; c.Username != "alice" {
		t.Fatal("credentials switched account")
	}
	// No saved sign-in: commands ask for wlw login instead of guessing.
	if err := (func() error { r, _ := Connect(srv.URL + "/other"); return r.Get("/me", nil, &me) })(); err == nil || !strings.Contains(err.Error(), "wlw login") {
		t.Fatalf("unsaved server: %v", err)
	}
}

// TestIdentityKeptWhenAgentSigns: 'wlw login -i FILE' with the same key in
// ssh-agent signs with the agent's copy but remembers FILE for renewal.
func TestIdentityKeptWhenAgentSigns(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WILLOW_CONFIG_DIR", t.TempDir())
	s, _ := store.Open(t.TempDir())
	defer s.Close()
	alice, _ := s.CreateUser(nil, "alice", "Alice Example", "alice@example.org", pw, store.RoleProgrammer)
	mux := http.NewServeMux()
	mux.Handle("/api/v1/", http.StripPrefix("/api/v1", (&api.Server{Store: s}).Handler()))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	startAgent(t, priv)
	block, _ := ssh.MarshalPrivateKey(priv, "")
	file := filepath.Join(home, "grove_batch")
	os.WriteFile(file, pem.EncodeToMemory(block), 0o600)
	sg, _ := ssh.NewSignerFromKey(priv)
	s.AddSSHKey(alice, alice, "", sshauth.MarshalPublicKey(sg.PublicKey()))
	res, err := Login(srv.URL, file, "", "test")
	if err != nil || res.File != file {
		t.Fatalf("login -i: %v, file %q", err, res.File)
	}
}

// TestLoginRateLimited shows a clear error when Grove, or a proxy in front of
// it, refuses a sign-in with 429, instead of a bare status or a key error.
func TestLoginRateLimited(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SSH_AUTH_SOCK", "")
	t.Setenv("WILLOW_CONFIG_DIR", t.TempDir())
	os.MkdirAll(filepath.Join(home, ".ssh"), 0o700)
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	block, _ := ssh.MarshalPrivateKey(priv, "")
	os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519"), pem.EncodeToMemory(block), 0o600)

	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mux := http.NewServeMux()
	mux.Handle("/api/v1/", http.StripPrefix("/api/v1", (&api.Server{Store: s}).Handler()))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	// Another program on this computer holds every challenge it may.
	for {
		if _, err := s.NewChallenge("127.0.0.1"); err != nil {
			break
		}
	}
	_, err = Login(srv.URL, "", "", "test")
	var we *core.Error
	if !errors.As(err, &we) || we.Code != "rate_limited" ||
		err.Error() != "cannot sign in to "+srv.URL+": too many sign-ins in progress from your network; try again in a minute" {
		t.Fatalf("Grove's 429: %v", err)
	}

	// A proxy's own 429, without Grove's JSON body.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "30")
		http.Error(w, "<html>slow down</html>", http.StatusTooManyRequests)
	}))
	defer proxy.Close()
	_, err = Login(proxy.URL, "", "", "test")
	if err == nil || err.Error() != "cannot sign in to "+proxy.URL+": the server is limiting requests from your network (429 Too Many Requests); try again in 30 seconds" {
		t.Fatalf("proxy's 429: %v", err)
	}
}

// TestServerNameWithoutAScheme: a server named without http:// or https://
// is reached over https, so a token and a signing password are not sent in
// the clear by default. This machine stays http, and so does a server the
// user is already signed in to over http, as Willow 0.1.0 signed them in.
func TestServerNameWithoutAScheme(t *testing.T) {
	t.Setenv("WILLOW_CONFIG_DIR", t.TempDir())
	creds := LoadCredentials()
	creds.Servers["http://intranet:8080"] = ServerCred{Username: "alice"}
	if err := creds.Save(); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"willow.example.com":         "https://willow.example.com",
		"willow.example:8443/":       "https://willow.example:8443",
		"http://willow.example.com":  "http://willow.example.com",
		"https://willow.example.com": "https://willow.example.com",
		"localhost:8080":             "http://localhost:8080",
		"127.0.0.1:8080":             "http://127.0.0.1:8080",
		"[::1]:8080":                 "http://[::1]:8080",
		"intranet:8080":              "http://intranet:8080",
		"LOCALHOST:8080":             "http://LOCALHOST:8080",
		// the host is willow.example.com; "localhost:pw" is a user and a password
		"localhost:pw@willow.example.com": "https://localhost:pw@willow.example.com",
		"":                                "",
	} {
		if got := NormServer(name); got != want {
			t.Errorf("NormServer(%q) = %q, want %q", name, got, want)
		}
	}
}
