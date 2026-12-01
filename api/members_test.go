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
