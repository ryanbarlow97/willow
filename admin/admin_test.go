package admin

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ryanbarlow97/willow/store"
)

func TestUserSetPassword(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.CreateUser(nil, "bob", "Bob Example", "bob@example.org", "forgotten password", store.RoleProgrammer)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := s.IssueToken(u, "web", store.TokenTTLWeb)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	// Standard input is not a terminal under go test, so the password is read from it.
	stdin = bufio.NewReader(strings.NewReader("a new password\n"))
	if err := run("willow", "user set-password", []string{"--data", dir, "--username", "nobody"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown user: %v", err)
	}
	if err := run("willow", "user set-password", []string{"--data", dir, "--username", "bob"}); err != nil {
		t.Fatal(err)
	}

	s, err = store.OpenExisting(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Authenticate("bob", "a new password", "192.0.2.1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UserForToken(tok); err == nil {
		t.Fatal("session survived the reset")
	}
	evs, err := s.Audit(store.AuditQuery{Target: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	if e := evs[0]; e.Action != "user.password_reset" || e.Username != "system" {
		t.Fatalf("latest audit event %s by %s", e.Action, e.Username)
	}
}

// TestLostSecretKey: without its secret key a repository with two-factor
// secrets refuses to verify or serve, and reset-2fa --all recovers it.
func TestLostSecretKey(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := s.CreateUser(nil, "alice", "Alice Example", "alice@example.org", "a long password", store.RoleProgrammer)
	secret, err := s.BeginTwoFactor(u)
	if err != nil {
		t.Fatal(err)
	}
	code, _ := store.TOTP(secret, time.Now())
	if _, err := s.EnableTwoFactor(u, "a long password", code, ""); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if err := run("willow", "verify", []string{"--data", dir}); err != nil {
		t.Fatalf("verify with the key: %v", err)
	}
	moved := filepath.Join(t.TempDir(), "elsewhere.key")
	if err := os.Rename(filepath.Join(dir, store.SecretKeyName), moved); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"verify", "serve", "user unlock"} {
		err := run("willow", cmd, []string{"--data", dir, "--username", "alice"})
		if err == nil || !strings.Contains(err.Error(), "'willow user reset-2fa --all'") {
			t.Fatalf("%s without the key: %v", cmd, err)
		}
	}
	// A server built on Willow tells its administrators to run its own
	// command: they may not have willow installed.
	if err := Run("grove", []string{"verify", "--data", dir}); err == nil || !strings.Contains(err.Error(), "'grove user reset-2fa --all'") {
		t.Fatalf("verify as grove without the key: %v", err)
	}
	if s, err := Open("grove", dir, ""); err == nil || !strings.Contains(err.Error(), "'grove user reset-2fa --all'") {
		if s != nil {
			s.Close()
		}
		t.Fatalf("Open as grove without the key: %v", err)
	}
	if err := run("willow", "verify", []string{"--data", dir, "--secret-key", moved}); err != nil {
		t.Fatalf("verify with --secret-key: %v", err)
	}
	t.Setenv("WILLOW_SECRET_KEY_FILE", moved)
	if err := run("willow", "verify", []string{"--data", dir}); err != nil {
		t.Fatalf("verify with WILLOW_SECRET_KEY_FILE: %v", err)
	}
	t.Setenv("WILLOW_SECRET_KEY_FILE", "")
	if err := run("willow", "user reset-2fa", []string{"--data", dir, "--all", "--username", "alice"}); err == nil {
		t.Fatal("--all with --username accepted")
	}
	if err := run("willow", "user reset-2fa", []string{"--data", dir, "--all"}); err != nil {
		t.Fatalf("reset all without the key: %v", err)
	}
	if err := run("willow", "verify", []string{"--data", dir}); err != nil {
		t.Fatalf("verify after reset: %v", err)
	}
	s, err = store.OpenExisting(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if on, _ := s.SecondFactorRequired(u); on {
		t.Fatal("two-factor still on")
	}
}

// TestInitMakesKey: init makes the secret key, readable only by its owner.
func TestInitMakesKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "repo")
	stdin = bufio.NewReader(strings.NewReader("a long password\n"))
	if err := run("willow", "init", []string{"--data", dir, "--admin", "root", "--name", "Root Example", "--email", "root@example.org"}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(dir, store.SecretKeyName))
	if err != nil {
		t.Fatalf("key after init: %v", err)
	}
	// Windows has no file modes: the folder's access list protects the key.
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("key after init has mode %v", st.Mode())
	}
	// Nor is the rest of a new repository anyone else's to read.
	for name, want := range map[string]os.FileMode{"": 0o700, "willow.db": 0o600, "objects": 0o700} {
		st, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && st.Mode().Perm() != want {
			t.Errorf("%s after init has mode %v, want %v", filepath.Join(dir, name), st.Mode().Perm(), want)
		}
	}
}

// TestRunNamesTheProgram: a server built on Willow runs these commands under
// its own name, which its messages and its environment variable use.
func TestRunNamesTheProgram(t *testing.T) {
	empty := t.TempDir()
	err := Run("grove", []string{"verify", "--data", empty})
	if err == nil || !strings.Contains(err.Error(), "'grove init'") {
		t.Fatalf("verify without a repository: %v", err)
	}
	if err := Run("grove", []string{"demo", "--data", empty}); !errors.Is(err, ErrUnknownCommand) {
		t.Fatalf("a command Run does not have: %v", err)
	}
	if _, err := os.Stat(filepath.Join(empty, "willow.db")); err == nil {
		t.Fatal("an unknown command created a repository")
	}
	if got := SecretKeyEnv("grove"); got != "GROVE_SECRET_KEY_FILE" {
		t.Fatalf("SecretKeyEnv = %s", got)
	}
	if u := Commands("grove"); !strings.Contains(u, "grove user add-key") || strings.Contains(u, "PROG") {
		t.Fatalf("Commands: %s", u)
	}
	if _, err := Open("willow", empty, ""); err == nil || !strings.Contains(err.Error(), "'willow init'") {
		t.Fatalf("Open without a repository: %v", err)
	}
}

func TestPublicURL(t *testing.T) {
	if got, err := PublicURL("https://willow.example.com/"); err != nil || got != "https://willow.example.com" {
		t.Fatalf("PublicURL = %q, %v", got, err)
	}
	for _, bad := range []string{"willow.example.com", "ftp://willow.example.com", "https://user@willow.example.com", "https://willow.example.com/?x=1", "https://willow.example.com/#top"} {
		if _, err := PublicURL(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// TestBackupOfARunningRepository: a backup taken while the repository is
// open and has revisions the database has not yet folded into willow.db
// holds all of them, verifies, and leaves the secret key behind.
func TestBackupOfARunningRepository(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	u, err := s.CreateUser(nil, "alice", "Alice Example", "alice@example.org", "a long password", store.RoleProgrammer)
	if err != nil {
		t.Fatal(err)
	}
	for i, content := range []string{"data adsl; run;\n", "data adae; run;\n"} {
		h, err := s.PutContent(u, []byte(content))
		if err != nil {
			t.Fatal(err)
		}
		req := store.CommitRequest{Message: "add", Changes: []store.ChangeRequest{{Path: "S/p" + string(rune('a'+i)) + ".sas", Op: "add", Blob: h, BaseRev: int64(i)}}}
		if _, err := s.Commit(u, req); err != nil {
			t.Fatal(err)
		}
	}

	// A file among the objects that is not one of them is not copied.
	if err := os.WriteFile(filepath.Join(dir, "objects", "not-an-object"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	// The server still has the repository open: back it up as another
	// process would.
	out := filepath.Join(t.TempDir(), "copy")
	if err := run("willow", "backup", []string{"--data", dir, "--out", out}); err != nil {
		t.Fatal(err)
	}
	if err := run("willow", "backup", []string{"--data", dir, "--out", out}); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("a second backup into the same directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, store.SecretKeyName)); err == nil {
		t.Fatal("the backup holds the secret key")
	}
	if _, err := os.Stat(filepath.Join(out, "objects", "not-an-object")); err == nil {
		t.Fatal("the backup holds a file that is not an object")
	}
	b, err := store.OpenExisting(out)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	rep, err := b.Verify(nil)
	if err != nil || len(rep.Problems) > 0 || rep.Changesets != 2 || rep.Blobs != 2 {
		t.Fatalf("the backup verifies as %+v, %v", rep, err)
	}
	if data, _, err := b.ReadFile("S/pb.sas", 0); err != nil || string(data) != "data adae; run;\n" {
		t.Fatalf("the backup's newest file: %q, %v", data, err)
	}
}

// TestServeFinishesRequestsInProgress: when the server is told to stop, a
// request already being handled is completed and answered before Serve
// returns, and no new connection is accepted.
func TestServeFinishesRequestsInProgress(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started, finish := make(chan struct{}), make(chan struct{})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-finish
		io.WriteString(w, "committed")
	})
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- Serve(ctx, ln, h) }()

	answer := make(chan string, 1)
	go func() {
		resp, err := http.Get("http://" + ln.Addr().String() + "/")
		if err != nil {
			answer <- err.Error()
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		answer <- string(b)
	}()
	<-started
	stop()
	// It stops listening, however long that takes to show from here.
	for deadline := time.Now().Add(10 * time.Second); ; {
		c, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
		if err != nil {
			break
		}
		c.Close()
		if time.Now().After(deadline) {
			t.Fatal("a stopping server still accepts connections")
		}
	}
	select {
	case err := <-served:
		t.Fatalf("Serve returned with a request in progress: %v", err)
	default:
	}
	close(finish)
	if got := <-answer; got != "committed" {
		t.Fatalf("the request in progress was answered %q", got)
	}
	if err := <-served; err != nil {
		t.Fatal(err)
	}
}

// TestArgumentThatIsNoFlagIsRefused: flags end at the first argument that
// is not one, so a stray word used to switch off every flag after it:
// "area restrict --path S/QC x --open" restricted the area.
func TestArgumentThatIsNoFlagIsRefused(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	admin, _ := s.CreateUser(nil, "admin", "Admin", "admin@example.org", "a long password", store.RoleAdmin)
	if err := s.CreateArea(admin, store.Area{Path: "S/QC", Kind: "effort", Title: "QC"}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	err = run("willow", "area restrict", []string{"--data", dir, "--path", "S/QC", "x", "--open"})
	if err == nil || !strings.Contains(err.Error(), `unexpected argument "x"`) {
		t.Fatalf("a stray argument: %v", err)
	}
	s, err = store.OpenExisting(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if as, _ := s.Areas(); len(as) != 1 || as[0].Restricted {
		t.Fatalf("the refused command changed the area: %+v", as)
	}
}
