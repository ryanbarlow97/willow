// Package t tests the Willow programs as their users run them: each test
// starts a server with a repository of its own and runs commands against
// it, checking what they print and how they exit. This file is what the
// tests share.
package t

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ryanbarlow97/willow/api"
	"github.com/ryanbarlow97/willow/builtin"
	"github.com/ryanbarlow97/willow/store"
)

// TestMain lets these tests run wlw as a user does. Started with
// WLW_TEST_MAIN set, the test program is wlw: it runs the command with the
// arguments it was given. A test can then check what a command prints and
// how it exits, which a call to a function of the client package cannot.
func TestMain(m *testing.M) {
	if os.Getenv("WLW_TEST_MAIN") == "1" {
		builtin.Main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

const testPassword = "e2e-password-1"

// site is a Willow server with a repository of its own.
type site struct {
	t     *testing.T
	store *store.Store
	url   string
	cache string
}

func newSite(t *testing.T) *site {
	t.Helper()
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	mux := http.NewServeMux()
	mux.Handle("/api/v1/", http.StripPrefix("/api/v1", (&api.Server{Store: s}).Handler()))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &site{t: t, store: s, url: srv.URL, cache: t.TempDir()}
}

// commit stores files on the server as name, without a working copy.
func (s *site) commit(name string, files map[string]string) {
	s.t.Helper()
	u, err := s.store.UserByName(name)
	if err != nil {
		s.t.Fatal(err)
	}
	head, _ := s.store.Head()
	req := store.CommitRequest{Message: "set up"}
	for p, content := range files {
		h, err := s.store.PutContent(u, []byte(content))
		if err != nil {
			s.t.Fatal(err)
		}
		req.Changes = append(req.Changes, store.ChangeRequest{Path: p, Op: "add", Blob: h, BaseRev: head})
	}
	if _, err := s.store.Commit(u, req); err != nil {
		s.t.Fatal(err)
	}
}

// programmer is a user of the site, signed in, with a directory to work in.
type programmer struct {
	site   *site
	name   string
	config string
	home   string
}

// programmer creates the account name and signs it in as wlw login would
// have: with a token in a credentials file of its own.
func (s *site) programmer(name string) *programmer {
	s.t.Helper()
	u, err := s.store.CreateUser(nil, name, name+" Example", name+"@example.org", testPassword, store.RoleProgrammer)
	if err != nil {
		s.t.Fatal(err)
	}
	tok, err := s.store.IssueToken(u, "test", time.Hour)
	if err != nil {
		s.t.Fatal(err)
	}
	p := &programmer{site: s, name: name, config: s.t.TempDir(), home: s.t.TempDir()}
	creds, _ := json.Marshal(map[string]any{
		"default": s.url,
		"servers": map[string]any{s.url: map[string]string{
			"username": name, "token": tok, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		}},
	})
	if err := os.WriteFile(filepath.Join(p.config, "credentials.json"), creds, 0o600); err != nil {
		s.t.Fatal(err)
	}
	return p
}

// run runs wlw in dir (relative to the programmer's directory) with input on
// its standard input, and returns what it printed and its exit status.
func (p *programmer) run(dir, input string, args ...string) (stdout, stderr string, status int) {
	p.site.t.Helper()
	exe, err := os.Executable()
	if err != nil {
		p.site.t.Fatal(err)
	}
	cmd := exec.Command(exe, args...)
	cmd.Dir = filepath.Join(p.home, dir)
	cmd.Env = append(os.Environ(), "WLW_TEST_MAIN=1",
		"WILLOW_CONFIG_DIR="+p.config, "WILLOW_CACHE_DIR="+p.site.cache)
	cmd.Stdin = strings.NewReader(input)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			p.site.t.Fatal(err)
		}
		status = ee.ExitCode()
	}
	return out.String(), errb.String(), status
}

// wlw runs a command that must succeed and returns what it printed.
func (p *programmer) wlw(dir string, args ...string) string {
	p.site.t.Helper()
	out, errb, status := p.run(dir, "", args...)
	if status != 0 {
		p.site.t.Fatalf("%s: wlw %s: exit %d\n%s%s", p.name, strings.Join(args, " "), status, out, errb)
	}
	return out
}

// refused runs a command that must fail, saying want.
func (p *programmer) refused(dir, want string, args ...string) {
	p.site.t.Helper()
	out, errb, status := p.run(dir, "", args...)
	if status == 0 || !strings.Contains(errb, want) {
		p.site.t.Fatalf("%s: wlw %s: exit %d, want a failure saying %q\n%s%s", p.name, strings.Join(args, " "), status, want, out, errb)
	}
}

// write writes a file below the programmer's directory.
func (p *programmer) write(name, content string) {
	p.site.t.Helper()
	abs := filepath.Join(p.home, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		p.site.t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		p.site.t.Fatal(err)
	}
}
