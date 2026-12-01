package api

import (
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ryanbarlow97/willow/store"
)

// A closed review's approval scope is its stored pins, so a restricted
// dependency linked after it closed must not hide it (Sol loop r1 S2).
func TestClosedApprovalScopeIgnoresLaterLinks(t *testing.T) {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const pw = "correct horse battery staple"
	admin, _ := s.CreateUser(nil, "admin", "Admin", "admin@example.org", pw, store.RoleAdmin)
	alice, _ := s.CreateUser(nil, "alice", "Alice", "alice@example.org", pw, store.RoleProgrammer)
	bob, _ := s.CreateUser(nil, "bob", "Bob", "bob@example.org", pw, store.RoleProgrammer)
	carol, _ := s.CreateUser(nil, "carol", "Carol", "carol@example.org", pw, store.RoleProgrammer)
	put := func(p, content string) {
		h, _ := s.PutContent(alice, []byte(content))
		head, _ := s.Head()
		if _, err := s.Commit(alice, store.CommitRequest{Message: "add " + p, Changes: []store.ChangeRequest{{Path: p, Op: "add", Blob: h, BaseRev: head}}}); err != nil {
			t.Fatal(err)
		}
	}
	put("S/p.sas", "p\n")
	put("S/H/m.sas", "m\n")
	rv, err := s.RequestQC(alice, "S/p.sas", "bob", store.SigningCredentials{Username: "alice", Password: pw}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	_, h, err := s.ApprovalScope(rv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApproveQC(bob, rv.ID, store.SigningCredentials{Username: "bob", Password: pw}, "", h); err != nil {
		t.Fatal(err)
	}
	s.CreateArea(admin, store.Area{Path: "S/H", Kind: "effort", Title: "Hidden"})
	s.SetAreaAccess(admin, "S/H", true, []string{"alice"})
	if _, err := s.SetProgramLinks(alice, "S/p.sas", nil, []string{"S/H/m.sas"}); err != nil {
		t.Fatal(err)
	}
	tok, _ := s.IssueToken(carol, "test", time.Hour)
	req := httptest.NewRequest("GET", fmt.Sprintf("/reviews/%d/approval-scope", rv.ID), nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	(&Server{Store: s}).Handler().ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("closed review's scope: %d %s", w.Code, w.Body)
	}
}
