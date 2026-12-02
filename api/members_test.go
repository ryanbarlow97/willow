package api

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ryanbarlow97/willow/store"
)

// An area's members are listed only for a registered area the caller can
// see; a hidden area and a path that is no area answer alike.
func TestAreaMembersNotFoundIsUniform(t *testing.T) {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const pw = "correct horse battery staple"
	admin, _ := s.CreateUser(nil, "admin", "Admin", "admin@example.org", pw, store.RoleAdmin)
	s.CreateUser(nil, "alice", "Alice", "alice@example.org", pw, store.RoleProgrammer)
	bob, _ := s.CreateUser(nil, "bob", "Bob", "bob@example.org", pw, store.RoleProgrammer)
	s.CreateArea(admin, store.Area{Path: "S", Kind: "study", Title: "S"})
	s.CreateArea(admin, store.Area{Path: "S/DMC", Kind: "effort", Title: "DMC"})
	s.SetAreaAccess(admin, "S/DMC", true, []string{"alice"})
	tok, _ := s.IssueToken(bob, "test", time.Hour)
	get := func(p string) (int, string) {
		req := httptest.NewRequest("GET", "/areas/members?path="+p, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		(&Server{Store: s}).Handler().ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	if code, _ := get("S"); code != 200 {
		t.Fatalf("visible area: %d", code)
	}
	hidden, hb := get("S/DMC")
	none, nb := get("S/CSR")
	if hidden != 404 || none != 404 || strings.Replace(hb, "S/DMC", "S/CSR", 1) != nb {
		t.Fatalf("hidden %d %s, not an area %d %s", hidden, hb, none, nb)
	}
}

// Registering a case variant of an area updates that area and returns it.
func TestCreateAreaCaseVariant(t *testing.T) {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	admin, _ := s.CreateUser(nil, "admin", "Admin", "admin@example.org", "correct horse battery staple", store.RoleAdmin)
	s.CreateArea(admin, store.Area{Path: "S", Kind: "study", Title: "S"})
	tok, _ := s.IssueToken(admin, "test", time.Hour)
	req := httptest.NewRequest("POST", "/areas", strings.NewReader(`{"path":"s","kind":"study","title":"Study S"}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	(&Server{Store: s}).Handler().ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"path":"S"`) || !strings.Contains(w.Body.String(), "Study S") {
		t.Fatalf("case variant: %d %s", w.Code, w.Body)
	}
}

// TestHiddenEntriesDoNotCountTowardsALimit: revisions and audit events the
// caller may not see are left out of a page, and the page is still filled
// from the ones before them. An empty page would read as the end of the
// history. The user list gives someone who is no administrator the names
// only.
func TestHiddenEntriesDoNotCountTowardsALimit(t *testing.T) {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const pw = "correct horse battery staple"
	admin, _ := s.CreateUser(nil, "admin", "Admin", "admin@example.org", pw, store.RoleAdmin)
	alice, _ := s.CreateUser(nil, "alice", "Alice", "alice@example.org", pw, store.RoleProgrammer)
	bob, _ := s.CreateUser(nil, "bob", "Bob", "bob@example.org", pw, store.RoleProgrammer)
	add := func(p string) {
		t.Helper()
		h, err := s.PutContent(alice, []byte(p))
		if err != nil {
			t.Fatal(err)
		}
		head, _ := s.Head()
		if _, err := s.Commit(alice, store.CommitRequest{Message: "add " + p, Changes: []store.ChangeRequest{{Path: p, Op: "add", Blob: h, BaseRev: head}}}); err != nil {
			t.Fatal(err)
		}
	}
	add("S/open.sas")
	for _, p := range []string{"S/DMC/a.sas", "S/DMC/b.sas", "S/DMC/c.sas"} {
		add(p)
	}
	s.CreateArea(admin, store.Area{Path: "S/DMC", Kind: "effort", Title: "DMC"})
	s.SetAreaAccess(admin, "S/DMC", true, []string{"alice"})

	get := func(u *store.User, url string) string {
		t.Helper()
		tok, _ := s.IssueToken(u, "test", time.Hour)
		req := httptest.NewRequest("GET", url, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		(&Server{Store: s}).Handler().ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("GET %s: %d %s", url, w.Code, w.Body)
		}
		return w.Body.String()
	}
	// Locks are events about a path, which the audit trail shows to
	// someone who can see the path.
	for _, p := range []string{"S/open.sas", "S/DMC/b.sas", "S/DMC/c.sas"} {
		if _, err := s.AcquireLocks(alice, store.LockRequest{Paths: []string{p}, Head: true}); err != nil {
			t.Fatal(err)
		}
	}
	// The newest two revisions and events are of the area bob cannot see.
	for _, url := range []string{"/log?path=S&limit=2", "/audit?limit=2"} {
		if body := get(bob, url); !strings.Contains(body, "S/open.sas") || strings.Contains(body, "DMC") {
			t.Errorf("bob's GET %s: %s", url, body)
		}
		if body := get(alice, url); strings.Contains(body, "S/open.sas") || !strings.Contains(body, "S/DMC/c.sas") || !strings.Contains(body, "S/DMC/b.sas") {
			t.Errorf("alice's GET %s: %s", url, body)
		}
	}

	if body := get(bob, "/users"); !strings.HasPrefix(body, `[{"username":"admin","full_name":"Admin","active":true},{"username":"alice",`) {
		t.Errorf("the user list for bob: %s", body)
	}
	if body := get(admin, "/users"); !strings.Contains(body, "alice@example.org") || !strings.Contains(body, `"role":"programmer"`) {
		t.Errorf("the user list for an administrator: %s", body)
	}

	// alice holds locks in the area; taken out of it, she can still give
	// them up, as willowaccess(7) says.
	if err := s.SetAreaAccess(admin, "S/DMC", true, []string{"bob"}); err != nil {
		t.Fatal(err)
	}
	if a, err := s.Access(alice); err != nil || a.Can("S/DMC/b.sas") {
		t.Fatalf("alice still sees the area: %v", err)
	}
	tok, _ := s.IssueToken(alice, "test", time.Hour)
	req := httptest.NewRequest("POST", "/locks/release", strings.NewReader(`{"paths":["S/DMC/b.sas"]}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	(&Server{Store: s}).Handler().ServeHTTP(w, req)
	if w.Code != 200 {
		t.Errorf("alice releasing her lock where she no longer has access: %d %s", w.Code, w.Body)
	}
}
