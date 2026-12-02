// Package client implements the wlw side of Willow: talking to the server and
// managing sparse working copies.
package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ryanbarlow97/willow/core"
)

// Remote is an authenticated connection to a Willow server.
type Remote struct {
	Base  string
	Token string
	// Refresh, when set, gets a new token: before the first request if
	// there is none, and once more if the server rejects the token.
	Refresh func() (string, error)
	http    *http.Client
}

func NewRemote(base, token string) *Remote {
	return &Remote{Base: strings.TrimRight(base, "/"), Token: token, http: &http.Client{Timeout: 5 * time.Minute}}
}

func (r *Remote) do(method, path string, q url.Values, body []byte, ctype string) (*http.Response, error) {
	u := r.Base + "/api/v1" + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	refreshed := false
	refresh := func() error {
		tok, err := r.Refresh()
		if err != nil {
			return err
		}
		r.Token, refreshed = tok, true
		return nil
	}
	public := strings.HasPrefix(path, "/auth/")
	if r.Token == "" && r.Refresh != nil && !public {
		if err := refresh(); err != nil {
			return nil, err
		}
	}
	for {
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, err := http.NewRequest(method, u, rd)
		if err != nil {
			return nil, err
		}
		if r.Token != "" && !public {
			req.Header.Set("Authorization", "Bearer "+r.Token)
		}
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		resp, err := r.http.Do(req)
		if err != nil {
			return nil, fmt.Errorf("cannot reach %s: %w", r.Base, err)
		}
		if resp.StatusCode < 400 {
			return resp, nil
		}
		var e core.Error
		ok := json.NewDecoder(resp.Body).Decode(&e) == nil && e.Message != ""
		resp.Body.Close()
		if !ok {
			if resp.StatusCode == http.StatusTooManyRequests {
				return nil, &core.Error{Code: "rate_limited", Status: resp.StatusCode,
					Message: "the server is limiting requests from your network (" + resp.Status + "); try again " + retryAfter(resp)}
			}
			return nil, fmt.Errorf("server returned %s", resp.Status)
		}
		e.Status = resp.StatusCode
		// Only a rejected token is retried: other 401s, such as a wrong
		// signing password, must not be sent twice.
		if e.Code == core.CodeAuthRequired && r.Refresh != nil && !refreshed && !public {
			if err := refresh(); err != nil {
				return nil, err
			}
			continue
		}
		return nil, &e
	}
}

// retryAfter describes when a 429 response's Retry-After header says to try
// again: "in N seconds" or, without a usable header, "later".
func retryAfter(resp *http.Response) string {
	if n, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && n > 0 {
		if n >= 120 {
			return fmt.Sprintf("in %d minutes", (n+59)/60)
		}
		return fmt.Sprintf("in %d seconds", n)
	}
	return "later"
}

// Call sends a JSON request (in may be nil) and decodes a JSON response into out.
func (r *Remote) Call(method, path string, q url.Values, in, out any) error {
	var body []byte
	ctype := ""
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body, ctype = b, "application/json"
	}
	resp, err := r.do(method, path, q, body, ctype)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (r *Remote) Get(path string, q url.Values, out any) error {
	return r.Call("GET", path, q, nil, out)
}
func (r *Remote) Post(path string, in, out any) error { return r.Call("POST", path, nil, in, out) }

// Q builds query parameters from alternating key, value pairs, dropping empty values.
func Q(kv ...string) url.Values {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			v.Set(kv[i], kv[i+1])
		}
	}
	return v
}

func Itoa(n int64) string { return strconv.FormatInt(n, 10) }

// Rev formats an optional revision for a query: 0 (head) is omitted.
func Rev(n int64) string {
	if n == 0 {
		return ""
	}
	return Itoa(n)
}

// ---------------------------------------------------------------- blobs

// Cache is the per-user object cache. Objects are immutable, so the cache is
// shared by every workspace of the user and never needs invalidating.
type Cache struct{ dir string }

func OpenCache() *Cache {
	dir := os.Getenv("WILLOW_CACHE_DIR")
	if dir == "" {
		base, err := os.UserCacheDir()
		if err != nil {
			base = os.TempDir()
		}
		dir = filepath.Join(base, "willow", "objects")
	}
	return &Cache{dir: dir}
}

func (c *Cache) path(h string) string { return filepath.Join(c.dir, h[:2], h) }

func (c *Cache) Get(h string) ([]byte, bool) {
	b, err := os.ReadFile(c.path(h))
	if err != nil || core.HashBytes(b) != h {
		return nil, false
	}
	return b, true
}

func (c *Cache) Put(h string, b []byte) {
	p := c.path(h)
	// Private: the cache can hold restricted study code on shared servers.
	if os.MkdirAll(filepath.Dir(p), 0o700) != nil {
		return
	}
	tmp := p + ".tmp" + strconv.Itoa(os.Getpid())
	if os.WriteFile(tmp, b, 0o600) == nil {
		if os.Rename(tmp, p) != nil {
			os.Remove(tmp)
		}
	}
}

// Blob returns object content, from the cache or the server.
func (r *Remote) Blob(c *Cache, h string) ([]byte, error) {
	if b, ok := c.Get(h); ok {
		return b, nil
	}
	resp, err := r.do("GET", "/blobs/"+h, nil, nil, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if core.HashBytes(b) != h {
		return nil, fmt.Errorf("object %s failed its integrity check", h)
	}
	c.Put(h, b)
	return b, nil
}

// Upload sends any of the given contents the server does not already have.
func (r *Remote) Upload(c *Cache, contents map[string][]byte) error {
	var hashes []string
	for h := range contents {
		hashes = append(hashes, h)
	}
	if len(hashes) == 0 {
		return nil
	}
	var m struct {
		Missing []string `json:"missing"`
	}
	if err := r.Post("/blobs/missing", map[string]any{"hashes": hashes}, &m); err != nil {
		return err
	}
	for _, h := range m.Missing {
		resp, err := r.do("PUT", "/blobs/"+h, nil, contents[h], "application/octet-stream")
		if err != nil {
			return err
		}
		resp.Body.Close()
	}
	for h, b := range contents {
		c.Put(h, b)
	}
	return nil
}

// ---------------------------------------------------------------- credentials

type Credentials struct {
	Default string                `json:"default"`
	Servers map[string]ServerCred `json:"servers"`
}

// ServerCred is what wlw keeps per server: a short-lived API token and the
// SSH key that gets the next one. The private key itself is never copied.
type ServerCred struct {
	Username  string `json:"username"`
	Token     string `json:"token,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
	Key       string `json:"key,omitempty"`      // fingerprint of the SSH key
	Identity  string `json:"identity,omitempty"` // its private key file, unless it is in ssh-agent
}

func configDir() string {
	if d := os.Getenv("WILLOW_CONFIG_DIR"); d != "" {
		return d
	}
	base, err := os.UserConfigDir()
	if err != nil {
		base = "."
	}
	return filepath.Join(base, "willow")
}

func credPath() string { return filepath.Join(configDir(), "credentials.json") }

func LoadCredentials() *Credentials {
	c := &Credentials{Servers: map[string]ServerCred{}}
	if b, err := os.ReadFile(credPath()); err == nil {
		json.Unmarshal(b, c)
	}
	if c.Servers == nil {
		c.Servers = map[string]ServerCred{}
	}
	return c
}

func (c *Credentials) Save() error {
	if err := os.MkdirAll(configDir(), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(credPath(), b, 0o600)
}

// NormServer returns the URL of the server a user named. A name without a
// scheme is taken as https, so that a sign-in token and a signing password
// are not sent in the clear by default. Two kinds of name stay http: this
// machine (localhost or a loopback address), and a server the user is
// already signed in to over http, as every name without a scheme was by
// Willow 0.1.0.
func NormServer(s string) string {
	s = strings.TrimRight(strings.TrimSpace(s), "/")
	if s == "" || strings.Contains(s, "://") {
		return s
	}
	if u, err := url.Parse("https://" + s); err == nil {
		host := u.Hostname() // what a request to the URL would connect to
		if ip := net.ParseIP(host); strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback() {
			return "http://" + s
		}
	}
	if _, signedIn := LoadCredentials().Servers["http://"+s]; signedIn {
		return "http://" + s
	}
	return "https://" + s
}
