package admin

import (
	"bufio"
	"context"
	"errors"
	"flag"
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
	tok, err := s.IssueToken(u, "web", 12*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	// Standard input is not a terminal under go test, so the password is read from it.
	stdin = bufio.NewReader(strings.NewReader("a new password\n"))
	if err := run("willow", "user set-password", []string{"--data", dir, "--username", "nobody"}, nil, nil); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown user: %v", err)
	}
	if err := run("willow", "user set-password", []string{"--data", dir, "--username", "bob"}, nil, nil); err != nil {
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

// TestInitKeepsTheRepositoryPrivate: a new repository is its owner's alone
// to read. Windows has no file modes: the folder's access list protects it.
func TestInitKeepsTheRepositoryPrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "repo")
	stdin = bufio.NewReader(strings.NewReader("a long password\n"))
	if err := run("willow", "init", []string{"--data", dir, "--admin", "root", "--name", "Root Example", "--email", "root@example.org"}, nil, nil); err != nil {
		t.Fatal(err)
	}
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
// its own name, which its messages use.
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
	if u := Commands("grove"); !strings.Contains(u, "grove user add-key") || strings.Contains(u, "PROG") {
		t.Fatalf("Commands: %s", u)
	}
	if _, err := Open("willow", empty); err == nil || !strings.Contains(err.Error(), "'willow init'") {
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
// holds all of them and verifies, and holds nothing but the database and
// the objects it names.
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
	if err := run("willow", "backup", []string{"--data", dir, "--out", out}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := run("willow", "backup", []string{"--data", dir, "--out", out}, nil, nil); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("a second backup into the same directory: %v", err)
	}
	// A file a server built on Willow keeps beside the repository (Grove's
	// key) is not copied, and nothing is left of the copy's making.
	if err := os.WriteFile(filepath.Join(dir, "secret.key"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	again := filepath.Join(t.TempDir(), "again")
	if err := run("willow", "backup", []string{"--data", dir, "--out", again}, nil, nil); err != nil {
		t.Fatal(err)
	}
	names, _ := os.ReadDir(again)
	if len(names) != 2 || names[0].Name() != "objects" || names[1].Name() != "willow.db" {
		t.Fatalf("the backup holds %v", names)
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
	err = run("willow", "area restrict", []string{"--data", dir, "--path", "S/QC", "x", "--open"}, nil, nil)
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

// TestRunWith: a server built on Willow runs these commands with flags of
// its own, parsed with Willow's, and opens the repository with its
// extension; willow then leaves that repository to it.
func TestRunWith(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "repo")
	var flagValue *string
	asked := 0
	ext := &store.Extension{Name: "grove", Tables: []string{"grove_notes"},
		Init: func(t *store.Tx) error {
			_, err := t.Exec("CREATE TABLE IF NOT EXISTS grove_notes (note TEXT NOT NULL)")
			return err
		},
		Verify: func(q store.Querier, r *store.VerifyReport) error {
			var n int
			if err := q.QueryRow("SELECT COUNT(*) FROM grove_notes").Scan(&n); err != nil {
				return err
			}
			r.Count("notes", n)
			return nil
		}}
	grove := func(args ...string) error {
		return RunWith("grove", args, func(fs *flag.FlagSet) { flagValue = fs.String("note-file", "", "") },
			func() ([]store.Option, error) {
				asked++
				if *flagValue == "refuse" {
					return nil, errors.New("no such note file")
				}
				return []store.Option{store.WithExtension(ext)}, nil
			})
	}
	stdin = bufio.NewReader(strings.NewReader("a long password\n"))
	if err := grove("init", "--note-file", "refuse", "--data", dir, "--admin", "root", "--name", "Root Example", "--email", "root@example.org"); err == nil || err.Error() != "no such note file" {
		t.Fatalf("init with options that fail: %v", err)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("a refused init created the repository")
	}
	if err := grove("init", "--note-file", "notes", "--data", dir, "--admin", "root", "--name", "Root Example", "--email", "root@example.org"); err != nil {
		t.Fatal(err)
	}
	if *flagValue != "notes" || asked != 2 {
		t.Fatalf("flag %q, options asked for %d times", *flagValue, asked)
	}
	if err := grove("verify", "--data", dir); err != nil {
		t.Fatalf("verify with the extension: %v", err)
	}
	// The repository is Grove's now: willow's own commands refuse it.
	stdin = bufio.NewReader(strings.NewReader("another password\n"))
	for _, cmd := range [][]string{{"checkpoint"}, {"user", "set-password", "--username", "root"}, {"backup", "--out", filepath.Join(t.TempDir(), "copy")}} {
		err := Run("willow", append(cmd, "--data", dir))
		if err == nil || !strings.Contains(err.Error(), "use 'grove <command>'") {
			t.Fatalf("willow %s on Grove's repository: %v", strings.Join(cmd, " "), err)
		}
	}
	if _, err := Open("willow", dir); err == nil {
		t.Fatal("Open without the extension opened Grove's repository")
	}
	// willow still verifies what is Willow's in it, and says what it left.
	before, _ := os.ReadFile(filepath.Join(dir, "willow.db"))
	out, err := printed(func() error { return Run("willow", []string{"verify", "--data", dir}) })
	if err != nil || !strings.Contains(out, "Not checked: what grove keeps in this repository ('grove verify' checks it)") ||
		!strings.Contains(out, "All of Willow's integrity checks passed.") || strings.Contains(out, "notes") {
		t.Fatalf("willow verify on Grove's repository: %v\n%s", err, out)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "willow.db")); string(after) != string(before) {
		t.Fatal("willow verify wrote to Grove's repository")
	}
	s, err := Open("grove", dir, store.WithExtension(ext))
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

// printed runs fn and returns what it wrote to standard output.
func printed(fn func() error) (string, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return "", err
	}
	stdout := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	err = fn()
	os.Stdout = stdout
	w.Close()
	return <-done, err
}

// TestWrongCommandDoesNotTakeARepository: a command that is wrong is told so
// before the repository is opened, so a server built on Willow has not made
// a Willow repository its own with a command that never ran.
func TestWrongCommandDoesNotTakeARepository(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "repo")
	stdin = bufio.NewReader(strings.NewReader("a long password\n"))
	if err := Run("willow", []string{"init", "--data", dir, "--admin", "root", "--name", "Root Example", "--email", "root@example.org"}); err != nil {
		t.Fatal(err)
	}
	ext := &store.Extension{Name: "grove", Tables: []string{"grove_notes"}, Init: func(t *store.Tx) error {
		_, err := t.Exec("CREATE TABLE IF NOT EXISTS grove_notes (note TEXT NOT NULL)")
		return err
	}}
	grove := func(args ...string) error {
		return RunWith("grove", append(args, "--data", dir), nil,
			func() ([]store.Option, error) { return []store.Option{store.WithExtension(ext)}, nil })
	}
	for _, args := range [][]string{
		{"backup"},
		{"user", "add", "--username", "pat"},
		{"user", "add-key", "--username", "root"},
		{"user", "set-password"},
		{"user", "set-email", "--username", "root"},
		{"user", "set-role", "--username", "root"},
		{"area", "access", "--path", "S"},
		{"area", "member", "--path", "S", "--username", "root"},
		{"area", "member", "--path", "S", "--remove"},
		{"area", "member", "--username", "root", "--remove"},
		{"area", "members"},
		{"area", "add", "--kind", "study", "--title", "A study"},
		{"area", "add", "--path", "S", "--title", "A study"},
		{"area", "restrict", "--open"},
		{"user", "deactivate"},
		{"user", "unlock"},
	} {
		if err := grove(args...); err == nil || !strings.HasPrefix(err.Error(), "usage: grove "+args[0]) {
			t.Fatalf("grove %s: %v", strings.Join(args, " "), err)
		}
	}
	if err := grove("verify", "--anchor", filepath.Join(t.TempDir(), "none.json")); err == nil {
		t.Fatal("verify with an anchor that is not there")
	}
	if err := grove("verify", "stray"); err == nil || !strings.Contains(err.Error(), "unexpected argument") {
		t.Fatalf("verify with an argument that is no flag: %v", err)
	}
	s, err := Open("willow", dir)
	if err != nil {
		t.Fatalf("willow, after grove commands that were wrong: %v", err)
	}
	s.Close()
	// A command that runs makes it Grove's.
	if err := grove("verify"); err != nil {
		t.Fatal(err)
	}
	if _, err := Open("willow", dir); !errors.Is(err, store.ErrOtherServer) {
		t.Fatalf("willow, after a grove command that ran: %v", err)
	}
	// The anchor is verify's: a command that reads none is not refused for
	// one that is not there.
	if err := grove("user", "unlock", "--username", "root", "--anchor", filepath.Join(t.TempDir(), "none.json")); err != nil {
		t.Fatalf("user unlock with an anchor: %v", err)
	}
}

// TestVerifyOfARepositoryTakenMeanwhile: a verify that opened the repository
// before another server took it reports on it as it would have had it
// opened it after, reading only.
func TestVerifyOfARepositoryTakenMeanwhile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "repo")
	stdin = bufio.NewReader(strings.NewReader("a long password\n"))
	if err := Run("willow", []string{"init", "--data", dir, "--admin", "root", "--name", "Root Example", "--email", "root@example.org"}); err != nil {
		t.Fatal(err)
	}
	s, err := Open("willow", dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	head, err := s.Verify(nil)
	if err != nil {
		t.Fatal(err)
	}
	ext := &store.Extension{Name: "grove", Tables: []string{"grove_notes"}, Init: func(t *store.Tx) error {
		_, err := t.Exec("CREATE TABLE IF NOT EXISTS grove_notes (note TEXT NOT NULL)")
		return err
	}}
	g, err := store.OpenExisting(dir, store.CommandName("grove"), store.WithExtension(ext))
	if err != nil {
		t.Fatal(err)
	}
	g.Close()
	if _, err := s.Verify(nil); !errors.Is(err, store.ErrOtherServer) {
		t.Fatalf("the store's own verify, once the repository is another server's: %v", err)
	}
	rep, err := verify(s, dir, "willow", []store.Anchor{head.Head})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Problems) > 0 || rep.NotChecked == "" || rep.Head.Rev != head.Head.Rev {
		t.Fatalf("the report: %+v", rep)
	}
	// The anchors are kept: one the repository does not hold is a problem.
	wrong := head.Head
	wrong.AuditHash = strings.Repeat("0", len(wrong.AuditHash))
	if rep, err = verify(s, dir, "willow", []store.Anchor{wrong}); err != nil || len(rep.Problems) == 0 {
		t.Fatalf("an anchor the repository does not hold: %v, %+v", err, rep)
	}
}
