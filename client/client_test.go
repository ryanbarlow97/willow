package client

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ryanbarlow97/willow/api"
	"github.com/ryanbarlow97/willow/store"
)

const pw = "e2e-password-1"

// newWorkspace checks out root for user u from the test server.
func newWorkspace(t *testing.T, s *store.Store, srv *httptest.Server, u, root string) *Workspace {
	t.Helper()
	usr, _ := s.UserByName(u)
	tok, err := s.IssueToken(usr, "test", 12*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	w := &Workspace{Dir: dir, Cfg: WSConfig{Server: srv.URL, Root: root}, Files: map[string]ManifestEntry{},
		Conflicts: map[string]Conflict{}, Remote: NewRemote(srv.URL, tok), Cache: OpenCache(), Username: u}
	if _, err := w.Update(0); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestWorkspaceRoundTrip(t *testing.T) {
	t.Setenv("WILLOW_CACHE_DIR", t.TempDir())
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, u := range []string{"alice", "bob"} {
		if _, err := s.CreateUser(nil, u, u+" Example", u+"@example.org", pw, store.RoleProgrammer); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	mux.Handle("/api/v1/", http.StripPrefix("/api/v1", (&api.Server{Store: s}).Handler()))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	a := newWorkspace(t, s, srv, "alice", "S/CSR")
	os.MkdirAll(filepath.Join(a.Dir, "adam"), 0o755)
	os.WriteFile(filepath.Join(a.Dir, "adam", "adsl.sas"), []byte("data adsl; run;\n"), 0o644)
	os.WriteFile(filepath.Join(a.Dir, "adam", "adsl.sas7bdat"), []byte("\x00data"), 0o644)
	if added, err := a.Add([]string{"adam"}); err != nil || len(added) != 1 {
		t.Fatalf("add: %v %v (datasets must be ignored)", added, err)
	}
	res, err := a.Commit("first", nil, false)
	if err != nil || res.Changeset.Rev != 1 {
		t.Fatalf("commit: %v", err)
	}

	b := newWorkspace(t, s, srv, "bob", "S/CSR")
	bp := filepath.Join(b.Dir, "adam", "adsl.sas")
	if st, _ := os.Stat(bp); st.Mode().Perm()&0o200 != 0 {
		t.Fatal("unlocked file is writable")
	}
	// alice changes it on the server (she must lock first)
	if _, err := a.Lock([]string{"adam/adsl.sas"}, ""); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(a.Dir, "adam", "adsl.sas"), []byte("data adsl; set dm; run;\n"), 0o644)
	if _, err := a.Commit("second", nil, true); err != nil {
		t.Fatal(err)
	}
	// bob edits his stale copy anyway: update must keep his bytes and flag a conflict
	os.Chmod(bp, 0o644)
	os.WriteFile(bp, []byte("bob's edit\n"), 0o644)
	up, err := b.Update(0)
	if err != nil || len(up.Conflicts) != 1 {
		t.Fatalf("expected one conflict, got %+v %v", up, err)
	}
	if got, _ := os.ReadFile(bp); string(got) != "bob's edit\n" {
		t.Fatal("update overwrote a local edit")
	}
	if _, err := b.Commit("should fail", nil, false); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("commit with conflict allowed: %v", err)
	}
	// keep mine: bob locks and commits his version on top of alice's
	if err := b.Resolve("adam/adsl.sas", "mine"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Lock([]string{"adam/adsl.sas"}, ""); err != nil {
		t.Fatal(err)
	}
	res, err = b.Commit("bob's version", nil, false)
	if err != nil || res.Changeset.Rev != 3 {
		t.Fatalf("commit after resolve: %v", err)
	}
	// same-size edit with an identical mtime is still caught at commit time
	st, _ := os.Stat(bp)
	os.WriteFile(bp, []byte("BOB'S EDIT\n"), 0o644)
	os.Chtimes(bp, st.ModTime(), st.ModTime())
	if res, err := b.Commit("same size", nil, false); err != nil || res.Changeset.Rev != 4 {
		t.Fatalf("same-size edit lost: %v", err)
	}
}
