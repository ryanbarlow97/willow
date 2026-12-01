package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ryanbarlow97/willow/store"
)

func TestClientKey(t *testing.T) {
	trusted, err := ParseTrustedProxies([]string{"10.0.0.0/8, 192.0.2.5", "::1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseTrustedProxies([]string{"proxy.example"}); err == nil {
		t.Fatal("a host name accepted as a proxy")
	}
	for _, c := range []struct {
		remote, xff string
		trusted     bool
		want        string
	}{
		{"203.0.113.7:5000", "", true, "203.0.113.7"},
		// Without a trusted proxy the header is the caller's to forge.
		{"203.0.113.7:5000", "198.51.100.1", false, "203.0.113.7"},
		{"203.0.113.7:5000", "198.51.100.1", true, "203.0.113.7"},
		// Through a trusted proxy: the rightmost untrusted hop.
		{"10.1.2.3:5000", "198.51.100.1", true, "198.51.100.1"},
		{"10.1.2.3:5000", "6.6.6.6, 198.51.100.1, 192.0.2.5", true, "198.51.100.1"},
		{"10.1.2.3:5000", "198.51.100.1", false, "10.1.2.3"},
		{"10.1.2.3:5000", "", true, "10.1.2.3"},
		{"10.1.2.3:5000", "garbage", true, "10.1.2.3"},
		// IPv6 clients are keyed by their /64.
		{"[2001:db8:1:2:3:4:5:6]:5000", "", true, "2001:db8:1:2::/64"},
		{"[::1]:5000", "2001:db8:aa:bb::9", true, "2001:db8:aa:bb::/64"},
		{"[::ffff:203.0.113.7]:5000", "", true, "203.0.113.7"},
	} {
		r := httptest.NewRequest("POST", "/", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		tp := trusted
		if !c.trusted {
			tp = nil
		}
		if got := ClientKey(r, tp); got != c.want {
			t.Errorf("%s via %q (trusted %v): %s, want %s", c.remote, c.xff, c.trusted, got, c.want)
		}
	}
}

// Failed SSH sign-ins limit the client that made them, at both API sign-in
// endpoints, and not other clients.
func TestSSHSignInClientLimit(t *testing.T) {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	u, _ := s.CreateUser(nil, "alice", "Alice", "alice@example.org", "a-password", store.RoleProgrammer)
	key := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIPwVAHvh7Zf8i5Dq0n5tS8xWl1g6m2RkQ+0VZ0J8b3cF"
	if _, err := s.AddSSHKey(u, u, "", key); err != nil {
		t.Fatal(err)
	}
	h := (&Server{Store: s}).Handler()
	post := func(remote, path string, body any) int {
		b, _ := json.Marshal(body)
		req := httptest.NewRequest("POST", path, bytes.NewReader(b))
		req.Host = "localhost:8080"
		req.RemoteAddr = remote
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code
	}
	for i := 0; i < store.MaxClientFailures; i++ {
		c, err := s.NewChallenge("127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		if code := post("127.0.0.1:4000", "/auth/ssh", SSHLoginRequest{Challenge: c, PublicKey: key, Signature: "AAAA"}); code != http.StatusUnauthorized {
			t.Fatalf("bad signature %d: %d", i, code)
		}
	}
	if code := post("127.0.0.1:4000", "/auth/challenge", nil); code != http.StatusTooManyRequests {
		t.Fatalf("throttled client got a challenge: %d", code)
	}
	if code := post("127.0.0.1:4000", "/auth/ssh", SSHLoginRequest{PublicKey: key, Signature: "AAAA"}); code != http.StatusTooManyRequests {
		t.Fatalf("throttled client could try a signature: %d", code)
	}
	if code := post("[::1]:4000", "/auth/challenge", nil); code != http.StatusOK {
		t.Fatalf("another client refused: %d", code)
	}
}

// Challenge requests forwarded by a trusted proxy are limited per client and
// per network: a flood from every /64 of one IPv6 /48 is answered rate_limited
// and does not fill Grove's challenges, so others still get one.
func TestChallengeFloodFromOneNetwork(t *testing.T) {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	proxies, _ := ParseTrustedProxies([]string{"127.0.0.1"})
	h := (&Server{Store: s, TrustedProxies: proxies}).Handler()
	challenge := func(client string) (int, string) {
		req := httptest.NewRequest("POST", "/auth/challenge", bytes.NewReader([]byte("{}")))
		req.RemoteAddr = "127.0.0.1:4000"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", client)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var e struct {
			Error string `json:"error"`
		}
		json.Unmarshal(w.Body.Bytes(), &e)
		return w.Code, e.Error
	}
	codes := map[int]int{}
	for i := 0; i < 12000; i++ {
		code, e := challenge(fmt.Sprintf("2001:db8:1:%x::1", i%4096))
		if code != http.StatusOK && (code != http.StatusTooManyRequests || e != "rate_limited") {
			t.Fatalf("request %d: %d %s", i, code, e)
		}
		codes[code]++
	}
	if codes[http.StatusOK] > 100 {
		t.Fatalf("one /48 got %d challenges", codes[http.StatusOK])
	}
	if code, e := challenge("2001:db8:2::1"); code != http.StatusOK {
		t.Fatalf("another network refused during the flood: %d %s", code, e)
	}
}
