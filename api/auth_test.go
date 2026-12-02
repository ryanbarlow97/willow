package api

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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

// endless is a request body that never ends, and counts what is read of it.
type endless struct{ read int }

func (e *endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	e.read += len(p)
	return len(p), nil
}

// TestSignInBodyIsSmall: a sign-in is read before the server knows or counts
// who is asking, so it must not read megabytes on anyone's say-so. A request
// with a token may be as large as a commit of many files.
func TestSignInBodyIsSmall(t *testing.T) {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := (&Server{Store: s}).Handler()
	body := &endless{}
	req := httptest.NewRequest("POST", "/auth/ssh", body)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("an endless sign-in body answered %d: %s", w.Code, w.Body)
	}
	if body.read > 128<<10 {
		t.Fatalf("read %d bytes of a sign-in request before refusing it", body.read)
	}
	// The limit is on the whole body, also when it begins with a request
	// that is complete, and on the route whose body says nothing.
	padded := append([]byte(`{}`), bytes.Repeat([]byte(" "), 65<<10)...)
	for _, route := range []string{"/auth/ssh", "/auth/challenge"} {
		req := httptest.NewRequest("POST", route, bytes.NewReader(padded))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("POST %s with a padded body answered %d: %s", route, w.Code, w.Body)
		}
	}
	for _, small := range []string{"", "{}"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/auth/challenge", bytes.NewReader([]byte(small))))
		if w.Code != http.StatusOK {
			t.Errorf("a challenge asked for with the body %q answered %d: %s", small, w.Code, w.Body)
		}
	}

	u, _ := s.CreateUser(nil, "alice", "Alice", "alice@example.org", "a-password", store.RoleProgrammer)
	tok, _ := s.IssueToken(u, "test", 12*time.Hour)
	hashes := bytes.Repeat([]byte(`"0000000000000000000000000000000000000000000000000000000000000000",`), 20000) // 1.3 MiB
	req = httptest.NewRequest("POST", "/blobs/missing", bytes.NewReader(append(append([]byte(`{"hashes":[`), hashes[:len(hashes)-1]...), "]}"...)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("a large request with a token answered %d: %s", w.Code, w.Body)
	}
}
