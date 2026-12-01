package api

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/ryanbarlow97/willow/sshauth"
	"github.com/ryanbarlow97/willow/store"
)

// TestRelayedSignInRefused: a server the user signed in to (evil.example)
// forwards their signature to the real Grove with its own Host header. With
// --public-url, Grove refuses it.
func TestRelayedSignInRefused(t *testing.T) {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	u, _ := s.CreateUser(nil, "alice", "Alice", "alice@example.org", "a-password", store.RoleProgrammer)
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	s.AddSSHKey(u, u, "", sshauth.MarshalPublicKey(signer.PublicKey()))
	h := (&Server{Store: s, PublicURL: "https://grove.example"}).Handler()
	var loginFrom func(remote, host, signedFor string) int

	login := func(host, signedFor string) int {
		return loginFrom("127.0.0.1:5555", host, signedFor)
	}
	loginFrom = func(remote, host, signedFor string) int {
		c, _ := s.NewChallenge("127.0.0.1")
		sig, _ := sshauth.Sign(rand.Reader, signer, signedFor, c)
		body, _ := json.Marshal(SSHLoginRequest{Challenge: c, PublicKey: sshauth.MarshalPublicKey(signer.PublicKey()), Signature: sshauth.EncodeSignature(sig)})
		req := httptest.NewRequest("POST", "/auth/ssh", bytes.NewReader(body))
		req.Host = host
		req.RemoteAddr = remote
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code
	}
	if code := login("evil.example", "evil.example"); code != http.StatusUnauthorized {
		t.Fatalf("relayed signature accepted: %d", code)
	}
	if code := login("grove.example", "grove.example"); code != http.StatusOK {
		t.Fatalf("honest sign-in: %d", code)
	}
	// Without a public URL, only loopback hosts can sign in.
	h = (&Server{Store: s}).Handler()
	if code := login("evil.example", "evil.example"); code != http.StatusUnauthorized {
		t.Fatalf("non-loopback sign-in without --public-url: %d", code)
	}
	for _, host := range []string{"localhost:8080", "127.0.0.1:8080", "[::1]:8080"} {
		if code := login(host, host); code != http.StatusOK {
			t.Fatalf("loopback %s: %d", host, code)
		}
	}
	// A remote connection claiming a loopback Host is refused.
	if code := loginFrom("203.0.113.9:4444", "localhost:8080", "localhost:8080"); code != http.StatusUnauthorized {
		t.Fatalf("remote caller with a loopback Host: %d", code)
	}
}
