package client

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/ryanbarlow97/willow/api"
	"github.com/ryanbarlow97/willow/core"
	"github.com/ryanbarlow97/willow/store"
)

// twoUsers starts a store and API server with programmers alice and bob.
func twoUsers(t *testing.T) (*store.Store, *httptest.Server) {
	t.Helper()
	t.Setenv("WILLOW_CACHE_DIR", t.TempDir())
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for _, u := range []string{"alice", "bob"} {
		if _, err := s.CreateUser(nil, u, u+" Example", u+"@example.org", pw, store.RoleProgrammer); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	mux.Handle("/api/v1/", http.StripPrefix("/api/v1", (&api.Server{Store: s}).Handler()))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return s, srv
}

func write(t *testing.T, w *Workspace, local, content string, mode os.FileMode) {
	t.Helper()
	abs := w.Abs(local)
	os.MkdirAll(filepath.Dir(abs), 0o755)
	os.Chmod(abs, 0o644)
	if err := os.WriteFile(abs, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(abs, mode); err != nil {
		t.Fatal(err)
	}
}

func statusOf(t *testing.T, w *Workspace) string {
	t.Helper()
	sts, err := w.Status(true)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range sts {
		x := s.Code + " " + s.Path
		if s.From != "" {
			x += " <" + s.From
		}
		out = append(out, x)
	}
	return strings.Join(out, ", ")
}

func serverFile(t *testing.T, s *store.Store, p string) (string, *store.Entry) {
	t.Helper()
	data, e, err := s.ReadFile(p, 0)
	if err != nil {
		t.Fatal(err)
	}
	return string(data), e
}

// The executable flag travels with the file, as svn:executable does: chmod
// +x is committed, and a checkout gets an executable, still read-only file.
// Where the file system has no executable bit, wlw chmod keeps the flag.
func TestExecutableFlagTravels(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no executable bits on Windows")
	}
	s, srv := twoUsers(t)
	a := newWorkspace(t, s, srv, "alice", "S/CSR")
	write(t, a, "run_all.sh", "#!/bin/sh\nsas adsl.sas\n", 0o755)
	if _, err := a.Add([]string{"run_all.sh"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Commit("run-all script", nil, false); err != nil {
		t.Fatal(err)
	}
	if _, e := serverFile(t, s, "S/CSR/run_all.sh"); !e.Exec {
		t.Fatal("the executable bit was not committed")
	}
	b := newWorkspace(t, s, srv, "bob", "S/CSR")
	st, err := os.Stat(b.Abs("run_all.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if m := st.Mode().Perm(); m&0o100 == 0 || m&0o222 != 0 {
		t.Fatalf("checked out as %v, want executable and read-only", m)
	}
	if got := statusOf(t, b); got != "" {
		t.Fatalf("fresh checkout shows %q", got)
	}

	// alice clears the flag; bob's update follows it.
	if _, err := a.Lock([]string{"run_all.sh"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := a.Chmod([]string{"run_all.sh"}, false); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, a); got != "M run_all.sh" {
		t.Fatalf("status after chmod -x: %q", got)
	}
	if d, _ := a.LocalDiff(nil); !strings.Contains(d, "no longer executable") {
		t.Fatalf("diff does not show the mode change:\n%s", d)
	}
	if _, err := a.Commit("not executable", nil, false); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Update(0); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(b.Abs("run_all.sh")); st.Mode().Perm()&0o111 != 0 {
		t.Fatalf("update did not clear the executable bits: %v", st.Mode().Perm())
	}

	// A file system without executable bits (Windows, some shares): the
	// flag set with wlw chmod is what gets committed.
	noBits := false
	a.Cfg.ExecBits = &noBits
	if err := a.Chmod([]string{"run_all.sh"}, true); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, a); got != "M run_all.sh" {
		t.Fatalf("status after a recorded chmod +x: %q", got)
	}
	if _, err := a.Commit("executable again", nil, false); err != nil {
		t.Fatal(err)
	}
	if _, e := serverFile(t, s, "S/CSR/run_all.sh"); !e.Exec {
		t.Fatal("the recorded flag was not committed")
	}
	if got := statusOf(t, a); got != "" || len(a.Pending.Exec) != 0 {
		t.Fatalf("after commit: status %q, pending %v", got, a.Pending.Exec)
	}
}

// wlw mv renames with history: status shows R, the commit is a move on the
// server, the lock follows the file, another workspace's update renames it,
// and revert undoes an uncommitted rename.
func TestMoveRoundTrip(t *testing.T) {
	s, srv := twoUsers(t)
	a := newWorkspace(t, s, srv, "alice", "S/CSR")
	write(t, a, "adsl.sas", "data adsl;\nrun;\n", 0o644)
	if _, err := a.Add([]string{"adsl.sas"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Commit("adsl", nil, false); err != nil {
		t.Fatal(err)
	}
	b := newWorkspace(t, s, srv, "bob", "S/CSR")

	// An uncommitted rename can be reverted.
	if err := a.Move("adsl.sas", "adam/adsl.sas"); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, a); got != "R adam/adsl.sas <adsl.sas" {
		t.Fatalf("status after mv: %q", got)
	}
	if _, err := a.Revert([]string{"adam/adsl.sas"}); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, a); got != "" || !fileExists(a.Abs("adsl.sas")) || fileExists(a.Abs("adam/adsl.sas")) {
		t.Fatalf("revert did not undo the rename: %q", got)
	}

	if _, err := a.Lock([]string{"adsl.sas"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := a.Move("adsl.sas", "adam/adsl.sas"); err != nil {
		t.Fatal(err)
	}
	write(t, a, "adam/adsl.sas", "data adsl;\n  set dm;\nrun;\n", 0o644)
	if got := statusOf(t, a); got != "R adam/adsl.sas <adsl.sas" {
		t.Fatalf("status after mv and edit: %q", got)
	}
	// update with the rename pending keeps it
	if _, err := a.Update(0); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, a); got != "R adam/adsl.sas <adsl.sas" {
		t.Fatalf("status after update: %q", got)
	}
	res, err := a.Commit("move ADSL into adam", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, a); got != "" {
		t.Fatalf("status after commit: %q", got)
	}
	var paths []string
	for _, c := range res.Changeset.Changes {
		paths = append(paths, c.Action+" "+c.Path+" "+c.From)
	}
	if strings.Join(paths, "; ") != "A S/CSR/adam/adsl.sas S/CSR/adsl.sas; D S/CSR/adsl.sas " {
		t.Fatalf("committed %v", paths)
	}
	if h, _ := s.History("S/CSR/adam/adsl.sas", 0, nil); len(h) != 2 || h[0].Path != "S/CSR/adsl.sas" {
		t.Fatalf("history did not follow: %+v", h)
	}
	if st, _ := os.Stat(a.Abs("adam/adsl.sas")); st.Mode().Perm()&0o200 == 0 {
		t.Fatal("the lock did not follow the renamed file")
	}
	up, err := b.Update(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(up.Removed) != 1 || len(up.Added) != 1 || fileExists(b.Abs("adsl.sas")) || !fileExists(b.Abs("adam/adsl.sas")) {
		t.Fatalf("update after a rename: %+v", up)
	}
}

// With eol=crlf a checkout gets CRLF files, they are clean, and a commit
// stores LF, so a Windows/Linux flip is never a whole-file change. Content
// committed with CRLF before the policy is left alone until it is edited.
func TestLineEndingPolicyInWorkspace(t *testing.T) {
	s, srv := twoUsers(t)
	alice, _ := s.UserByName("alice")
	commit := func(p, content string) {
		t.Helper()
		h, err := s.PutContent(alice, []byte(content))
		if err != nil {
			t.Fatal(err)
		}
		head, _ := s.Head()
		ch := store.ChangeRequest{Path: p, Op: "add", Blob: h, BaseRev: head}
		if _, err := s.Commit(alice, store.CommitRequest{Message: "add " + p, Changes: []store.ChangeRequest{ch}}); err != nil {
			t.Fatal(err)
		}
	}
	commit("S/CSR/legacy.sas", "old;\r\nfile;\r\n")
	commit(core.AttributesFile, "* text=auto\n*.sas eol=crlf\n")
	commit("S/CSR/adsl.sas", "data adsl;\nrun;\n")

	a := newWorkspace(t, s, srv, "alice", "S/CSR")
	if got, _ := os.ReadFile(a.Abs("adsl.sas")); string(got) != "data adsl;\r\nrun;\r\n" {
		t.Fatalf("checked out as %q, want CRLF", got)
	}
	if got, _ := os.ReadFile(a.Abs("legacy.sas")); string(got) != "old;\r\nfile;\r\n" {
		t.Fatalf("legacy file checked out as %q", got)
	}
	if got := statusOf(t, a); got != "" {
		t.Fatalf("fresh checkout shows %q", got)
	}
	if _, err := a.Lock([]string{"adsl.sas", "legacy.sas"}, ""); err != nil {
		t.Fatal(err)
	}
	// Saving the file with LF endings (a Linux editor) is not a change.
	write(t, a, "adsl.sas", "data adsl;\nrun;\n", 0o644)
	if got := statusOf(t, a); got != "" {
		t.Fatalf("a line-ending flip shows as %q", got)
	}
	write(t, a, "adsl.sas", "data adsl;\r\n  set dm;\r\nrun;\r\n", 0o644)
	write(t, a, "legacy.sas", "old;\r\nfile;\r\nedited;\r\n", 0o644)
	write(t, a, "t_ae.R", "x <- 1\r\n", 0o644)
	if _, err := a.Add([]string{"t_ae.R"}); err != nil {
		t.Fatal(err)
	}
	if d, _ := a.LocalDiff([]string{"adsl.sas"}); !strings.Contains(d, "\n+  set dm;\n") || strings.Count(d, "\n+") != 2 || strings.Contains(d, "\n-") {
		t.Fatalf("local diff is not one added line:\n%s", d)
	}
	if _, err := a.Commit("edit", nil, false); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{
		"S/CSR/adsl.sas":   "data adsl;\n  set dm;\nrun;\n",
		"S/CSR/legacy.sas": "old;\nfile;\nedited;\n",
		"S/CSR/t_ae.R":     "x <- 1\n",
	} {
		if got, _ := serverFile(t, s, p); got != want {
			t.Errorf("%s stored as %q, want %q", p, got, want)
		}
	}
	if got := statusOf(t, a); got != "" {
		t.Fatalf("status after commit: %q", got)
	}
}

// Checked-out files and directories get the permissions the umask allows,
// less the write bits until the file is locked, as git and SVN create them.
func TestCheckoutHonoursUmask(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no umask on Windows")
	}
	s, srv := twoUsers(t)
	a := newWorkspace(t, s, srv, "alice", "S/CSR")
	write(t, a, "adam/adsl.sas", "data adsl; run;\n", 0o644)
	if _, err := a.Add([]string{"adam"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Commit("adsl", nil, false); err != nil {
		t.Fatal(err)
	}
	old := setUmask(0o027)
	defer setUmask(old)
	b := newWorkspace(t, s, srv, "bob", "S/CSR")
	check := func(p string, want os.FileMode) {
		t.Helper()
		st, err := os.Stat(b.Abs(p))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != want {
			t.Fatalf("%s is %v, want %v", p, st.Mode().Perm(), want)
		}
	}
	check("adam", 0o750)
	check("adam/adsl.sas", 0o440)
	if _, err := b.Lock([]string{"adam/adsl.sas"}, ""); err != nil {
		t.Fatal(err)
	}
	check("adam/adsl.sas", 0o640)
}

// wlw add stores names in NFC, renaming a decomposed file name, and refuses
// a name that only differs in letter case or Unicode form from a tracked one.
func TestAddComposesUnicodeNames(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("macOS file systems treat both forms as one name")
	}
	s, srv := twoUsers(t)
	a := newWorkspace(t, s, srv, "alice", "S/CSR")
	nfd, nfc := "résumé.sas", "résumé.sas"
	write(t, a, nfd, "x\n", 0o644)
	added, err := a.Add([]string{nfd})
	if err != nil || len(added) != 1 || added[0] != nfc {
		t.Fatalf("add: %q %v", added, err)
	}
	if fileExists(a.Abs(nfd)) || !fileExists(a.Abs(nfc)) {
		t.Fatal("the file was not renamed to its NFC name")
	}
	if _, err := a.Commit("résumé", nil, false); err != nil {
		t.Fatal(err)
	}
	write(t, a, "RÉSUMÉ.sas", "y\n", 0o644)
	if _, err := a.Add([]string{"RÉSUMÉ.sas"}); err == nil || !strings.Contains(err.Error(), "letter case") {
		t.Fatalf("a name differing only in case was added: %v", err)
	}
}

// commitAs commits one file through the store, as another client would.
func commitAs(t *testing.T, s *store.Store, user, p, content string, exec *bool) {
	t.Helper()
	u, _ := s.UserByName(user)
	h, err := s.PutContent(u, []byte(content))
	if err != nil {
		t.Fatal(err)
	}
	head, _ := s.Head()
	ch := store.ChangeRequest{Path: p, Op: "add", Blob: h, BaseRev: head, Exec: exec}
	if e, err := s.Stat(p, 0); err == nil {
		ch.Op, ch.BaseBlob = "modify", e.Blob
		if _, err := s.AcquireLocks(u, store.LockRequest{Paths: []string{p}, Head: true}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Commit(u, store.CommitRequest{Message: "edit " + p, Changes: []store.ChangeRequest{ch}, ReleaseLocks: true}); err != nil {
		t.Fatal(err)
	}
}

// When the policy changes, an untouched checkout follows it instead of
// turning into local changes; an edited file keeps its bytes.
func TestPolicyChangeRewritesCleanFiles(t *testing.T) {
	s, srv := twoUsers(t)
	commitAs(t, s, "alice", core.AttributesFile, "*.sas eol=crlf\n", nil)
	commitAs(t, s, "alice", "S/CSR/a.sas", "a;\nrun;\n", nil)
	commitAs(t, s, "alice", "S/CSR/b.sas", "b;\nrun;\n", nil)
	w := newWorkspace(t, s, srv, "bob", "S/CSR")
	write(t, w, "b.sas", "b;\r\nmine;\r\n", 0o644)
	commitAs(t, s, "alice", core.AttributesFile, "*.sas -text\n", nil)
	if _, err := w.Update(0); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(w.Abs("a.sas")); string(got) != "a;\nrun;\n" {
		t.Fatalf("clean file left as %q", got)
	}
	if got, _ := os.ReadFile(w.Abs("b.sas")); string(got) != "b;\r\nmine;\r\n" {
		t.Fatalf("edited file rewritten to %q", got)
	}
	if got := statusOf(t, w); got != "M b.sas" {
		t.Fatalf("status after the policy changed: %q", got)
	}
}

// A renamed file can be locked under its new name, a name scheduled for
// deletion is free for a case variant, and an executable flag changed on
// the server is not overwritten by a pending rename.
func TestPendingRenameEdges(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses executable bits")
	}
	s, srv := twoUsers(t)
	a := newWorkspace(t, s, srv, "alice", "S/CSR")
	write(t, a, "a.sas", "a\n", 0o644)
	write(t, a, "Old.sas", "o\n", 0o644)
	if _, err := a.Add([]string{"a.sas", "Old.sas"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Commit("two", nil, false); err != nil {
		t.Fatal(err)
	}
	if err := a.Move("a.sas", "b.sas"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Lock([]string{"b.sas"}, ""); err != nil {
		t.Fatalf("lock after mv: %v", err)
	}
	if ls, _ := s.Locks("S/CSR"); len(ls) != 1 || ls[0].Path != "S/CSR/a.sas" {
		t.Fatalf("locked %+v, want the path the server knows", ls)
	}
	if err := a.Unlock([]string{"b.sas"}, false, ""); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(a.Abs("b.sas")); st.Mode().Perm()&0o200 != 0 {
		t.Fatal("unlock left the renamed file writable")
	}

	exec := true
	commitAs(t, s, "bob", "S/CSR/a.sas", "a\n", &exec)
	if _, err := a.Update(0); err == nil || !strings.Contains(err.Error(), "changed on the server") {
		t.Fatalf("update over a server-side chmod of a renamed file: %v", err)
	}

	if err := a.Remove([]string{"Old.sas"}, false); err != nil {
		t.Fatal(err)
	}
	write(t, a, "old.sas", "new\n", 0o644)
	if _, err := a.Add([]string{"old.sas"}); err != nil {
		t.Fatalf("add a case variant of a file scheduled for deletion: %v", err)
	}
}

// Committing the policy from a working copy applies it there at once, the
// stat cache survives CRLF checkouts, and a file with only a chmod of yours
// follows a policy change without becoming a content change.
func TestPolicyCommittedFromWorkspace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses executable bits")
	}
	s, srv := twoUsers(t)
	a := newWorkspace(t, s, srv, "alice", "")
	write(t, a, core.AttributesFile, "*.sas eol=crlf\n", 0o644)
	write(t, a, "S/run.sas", "a;\nrun;\n", 0o644)
	if _, err := a.Add([]string{core.AttributesFile, "S/run.sas"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Commit("policy", nil, false); err != nil {
		t.Fatal(err)
	}
	// no update in between: the next commit already converts
	write(t, a, "S/new.sas", "n;\r\nrun;\r\n", 0o644)
	if _, err := a.Add([]string{"S/new.sas"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Commit("crlf file", nil, false); err != nil {
		t.Fatalf("commit right after committing the policy: %v", err)
	}
	if got, _ := serverFile(t, s, "S/new.sas"); got != "n;\nrun;\n" {
		t.Fatalf("stored %q", got)
	}
	// run.sas was clean, so adopting the policy gave it CRLF
	if got, _ := os.ReadFile(a.Abs("S/run.sas")); string(got) != "a;\r\nrun;\r\n" {
		t.Fatalf("clean file after the policy was committed: %q", got)
	}
	if err := a.Save(); err != nil { // a later save re-examines racy entries
		t.Fatal(err)
	}
	if m := a.Files["S/run.sas"]; m.Size < 0 {
		t.Fatal("a clean CRLF checkout lost its stat data, so status would hash it every time")
	}

	// chmod only, then the policy changes: still only a chmod
	if _, err := a.Lock([]string{"S/run.sas", core.AttributesFile}, ""); err != nil {
		t.Fatal(err)
	}
	if err := a.Chmod([]string{"S/run.sas"}, true); err != nil {
		t.Fatal(err)
	}
	write(t, a, core.AttributesFile, "*.sas -text\n", 0o644)
	if _, err := a.Commit("policy off", []string{core.AttributesFile}, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(a.Abs("S/run.sas")); string(got) != "a;\nrun;\n" {
		t.Fatalf("chmod-only file kept its old line endings: %q", got)
	}
	if st, _ := os.Stat(a.Abs("S/run.sas")); st.Mode().Perm()&0o100 == 0 {
		t.Fatal("the policy rewrite dropped a local chmod +x")
	}
	if d, _ := a.LocalDiff([]string{"S/run.sas"}); strings.Contains(d, "@@") || !strings.Contains(d, "now executable") {
		t.Fatalf("a chmod turned into a content change:\n%s", d)
	}
}

// The old name of a pending rename stays taken until the rename is committed.
func TestOldNameOfPendingRenameIsTaken(t *testing.T) {
	s, srv := twoUsers(t)
	a := newWorkspace(t, s, srv, "alice", "S/CSR")
	write(t, a, "a.sas", "a\n", 0o644)
	write(t, a, "c.sas", "c\n", 0o644)
	if _, err := a.Add([]string{"a.sas", "c.sas"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Commit("two", nil, false); err != nil {
		t.Fatal(err)
	}
	if err := a.Move("a.sas", "b.sas"); err != nil {
		t.Fatal(err)
	}
	if err := a.Move("c.sas", "a.sas"); err == nil || !strings.Contains(err.Error(), "old name") {
		t.Fatalf("renamed onto the old name of a pending rename: %v", err)
	}
	write(t, a, "a.sas", "again\n", 0o644)
	if _, err := a.Add([]string{"a.sas"}); err == nil || !strings.Contains(err.Error(), "old name") {
		t.Fatalf("added the old name of a pending rename: %v", err)
	}
	os.Remove(a.Abs("a.sas"))
	// nor a case variant of it: reverting the rename would then collide
	write(t, a, "A.sas", "variant\n", 0o644)
	if _, err := a.Add([]string{"A.sas"}); err == nil || !strings.Contains(err.Error(), "old name") {
		t.Fatalf("added a case variant of a pending rename's old name: %v", err)
	}
	os.Remove(a.Abs("A.sas"))
	// A rename that only changes letter case does not make its own new
	// name "the old name": adding the directory still works.
	if err := a.Move("c.sas", "C.sas"); err != nil {
		t.Fatal(err)
	}
	write(t, a, "new.sas", "n\n", 0o644)
	if added, err := a.Add([]string{"C.sas", "new.sas"}); err != nil || len(added) != 1 || added[0] != "new.sas" {
		t.Fatalf("add beside a case-only rename: %v %v", added, err)
	}
	if _, err := a.Revert([]string{"new.sas", "C.sas"}); err != nil {
		t.Fatal(err)
	}
	os.Remove(a.Abs("new.sas"))
	if err := a.Move("b.sas", "a.sas"); err != nil { // renaming it back is fine
		t.Fatal(err)
	}
	if got := statusOf(t, a); got != "" {
		t.Fatalf("status after renaming back: %q", got)
	}
}

// TestUpdateKeepsAFileWrittenAfterRemove: 'wlw rm' deletes a file and
// schedules the deletion. A file at that name afterwards was written since;
// when the server deletes the old file too, update must settle the removal
// without deleting what is there now, whatever it holds.
func TestUpdateKeepsAFileWrittenAfterRemove(t *testing.T) {
	s, srv := twoUsers(t)
	a := newWorkspace(t, s, srv, "alice", "S/CSR")
	write(t, a, "notes.sas", "old notes\n", 0o644)
	write(t, a, "same.sas", "kept as it was\n", 0o644)
	if _, err := a.Add([]string{"notes.sas", "same.sas"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Commit("add", nil, false); err != nil {
		t.Fatal(err)
	}
	b := newWorkspace(t, s, srv, "bob", "S/CSR")

	// bob removes both, then starts something new at one name and puts the
	// other back exactly as it was.
	if err := b.Remove([]string{"notes.sas", "same.sas"}, false); err != nil {
		t.Fatal(err)
	}
	write(t, b, "notes.sas", "bob's new work, never committed\n", 0o644)
	write(t, b, "same.sas", "kept as it was\n", 0o644)

	// Meanwhile alice deletes both on the server.
	if _, err := a.Lock([]string{"notes.sas", "same.sas"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := a.Remove([]string{"notes.sas", "same.sas"}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Commit("delete", nil, true); err != nil {
		t.Fatal(err)
	}

	if _, err := b.Update(0); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(b.Abs("notes.sas")); string(got) != "bob's new work, never committed\n" {
		t.Fatalf("update left %q of the file written after the remove", got)
	}
	if got, _ := os.ReadFile(b.Abs("same.sas")); string(got) != "kept as it was\n" {
		t.Fatalf("update left %q of the file put back after the remove", got)
	}
	if got := statusOf(t, b); got != "? notes.sas, ? same.sas" {
		t.Fatalf("status after the update: %q", got)
	}
}

// An update checks a file, downloads the new version and writes it. A file
// saved in between, by an editor that was open all along, is a local change:
// it stays, and the server's version arrives as a conflict.
func TestUpdateKeepsASaveMadeDuringTheDownload(t *testing.T) {
	s, _ := twoUsers(t)
	// during holds, by object, what happens here while it is downloaded.
	var during sync.Map
	h := http.StripPrefix("/api/v1", (&api.Server{Store: s}).Handler())
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/", func(rw http.ResponseWriter, r *http.Request) {
		if f, ok := during.LoadAndDelete(path.Base(r.URL.Path)); ok && r.Method == "GET" {
			f.(func())()
		}
		h.ServeHTTP(rw, r)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	commitAs(t, s, "alice", "S/CSR/adsl.sas", "data adsl; run;\n", nil)
	commitAs(t, s, "alice", "S/CSR/adae.sas", "data adae; run;\n", nil)
	commitAs(t, s, "alice", "S/CSR/run_all.sh", "sas adsl.sas\n", nil)
	b := newWorkspace(t, s, srv, "bob", "S/CSR")
	const adsl, adae, runAll = "data adsl; set dm; run;\n", "data adae; set ae; run;\n", "sas adsl.sas adae.sas\n"
	commitAs(t, s, "alice", "S/CSR/adsl.sas", adsl, nil)
	commitAs(t, s, "alice", "S/CSR/adae.sas", adae, nil)
	commitAs(t, s, "alice", "S/CSR/run_all.sh", runAll, nil)

	// One file is saved with new content while its new version is on the
	// way, the other with what the server has.
	during.Store(core.HashBytes([]byte(adsl)), func() { write(t, b, "adsl.sas", "bob's save\n", 0o644) })
	during.Store(core.HashBytes([]byte(adae)), func() { write(t, b, "adae.sas", adae, 0o644) })
	want := "adsl.sas"
	if b.execBits() {
		// A flag changed meanwhile is a local change too.
		during.Store(core.HashBytes([]byte(runAll)), func() { os.Chmod(b.Abs("run_all.sh"), 0o755) })
		want += ",run_all.sh"
	}
	res, err := b.Update(0)
	if err != nil {
		t.Fatal(err)
	}
	during.Range(func(k, _ any) bool {
		t.Fatalf("object %v was not downloaded, so the test proved nothing", k)
		return false
	})
	if got, _ := os.ReadFile(b.Abs("adsl.sas")); string(got) != "bob's save\n" {
		t.Fatalf("the save was written over: %q", got)
	}
	if strings.Join(res.Conflicts, ",") != want {
		t.Fatalf("conflicts %v, want %s", res.Conflicts, want)
	}
	if got, _ := os.ReadFile(b.Abs("adae.sas")); string(got) != adae || strings.Contains(statusOf(t, b), "adae.sas") {
		t.Fatalf("adae.sas holds %q, status %q; want the server's version, unchanged", got, statusOf(t, b))
	}
}

// 'wlw rm' checks every name before it deletes anything. A tracked name that
// is now a directory is refused, with --force too: the directory is not the
// file, and the file named before it must not be deleted for nothing.
func TestRemoveRefusesADirectoryBeforeDeletingAnything(t *testing.T) {
	s, srv := twoUsers(t)
	commitAs(t, s, "alice", "S/CSR/a.sas", "a;\n", nil)
	commitAs(t, s, "alice", "S/CSR/b.sas", "b;\n", nil)
	w := newWorkspace(t, s, srv, "bob", "S/CSR")
	os.Chmod(w.Abs("b.sas"), 0o644)
	os.Remove(w.Abs("b.sas"))
	os.MkdirAll(w.Abs("b.sas"), 0o755)
	os.WriteFile(filepath.Join(w.Abs("b.sas"), "notes.txt"), []byte("keep\n"), 0o644)
	before, _ := os.Stat(w.Abs("b.sas"))

	err := w.Remove([]string{"a.sas", "b.sas"}, true)
	if err == nil || !strings.Contains(err.Error(), "b.sas is now a directory") {
		t.Fatalf("rm --force of a directory: %v", err)
	}
	if _, err := os.Stat(w.Abs("a.sas")); err != nil {
		t.Fatalf("a.sas was deleted although the command was refused: %v", err)
	}
	if st, err := os.Stat(w.Abs("b.sas")); err != nil || st.Mode() != before.Mode() {
		t.Fatalf("the directory was touched: %v", err)
	}
	if len(w.Pending.Remove) != 0 {
		t.Fatalf("scheduled %v after a refusal", w.Pending.Remove)
	}
}

// When 'wlw rm' cannot delete a file (on Windows, one that a program has
// open), the files it deleted before that one are saved as scheduled
// deletions, not left as files that went missing.
func TestRemoveRecordsWhatItDeleted(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs Unix permissions that apply to this user")
	}
	s, srv := twoUsers(t)
	commitAs(t, s, "alice", "S/CSR/a.sas", "a;\n", nil)
	commitAs(t, s, "alice", "S/CSR/held/b.sas", "b;\n", nil)
	w := newWorkspace(t, s, srv, "bob", "S/CSR")
	os.Chmod(w.Abs("held"), 0o555)
	t.Cleanup(func() { os.Chmod(w.Abs("held"), 0o755) })

	if err := w.Remove([]string{"a.sas", "held/b.sas"}, false); err == nil {
		t.Fatal("deleting from a read-only directory succeeded")
	}
	if _, err := os.Stat(w.Abs("a.sas")); err == nil {
		t.Fatal("a.sas is still there, so the test proved nothing")
	}
	w.Close()
	saved, err := LoadWorkspace(w.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer saved.Close()
	if strings.Join(saved.Pending.Remove, ",") != "a.sas" {
		t.Fatalf("scheduled %v, want a.sas, which was deleted, and not the file that is still there", saved.Pending.Remove)
	}
}

// A file you scheduled for deletion that someone else has since made
// executable is a conflict, as it is when they changed its content: the
// commit would delete a version you have not seen.
func TestFlagChangeOverPendingDeleteIsAConflict(t *testing.T) {
	s, srv := twoUsers(t)
	commitAs(t, s, "alice", "S/CSR/run_all.sh", "sas adsl.sas\n", nil)
	w := newWorkspace(t, s, srv, "bob", "S/CSR")
	if err := w.Remove([]string{"run_all.sh"}, false); err != nil {
		t.Fatal(err)
	}
	exec := true
	commitAs(t, s, "alice", "S/CSR/run_all.sh", "sas adsl.sas\n", &exec)
	res, err := w.Update(0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.Conflicts, ",") != "run_all.sh" {
		t.Fatalf("conflicts %v, updated %v; want a conflict on run_all.sh", res.Conflicts, res.Updated)
	}
	if got := statusOf(t, w); got != "C run_all.sh" {
		t.Fatalf("status %q", got)
	}
}

// 'wlw mv' does not move a file into a directory that is a symbolic link,
// which add, commit and revert refuse to pass through as well.
func TestMoveIntoLinkedDirectoryIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating a symbolic link needs a privilege on Windows")
	}
	s, srv := twoUsers(t)
	commitAs(t, s, "alice", "S/CSR/adsl.sas", "data adsl; run;\n", nil)
	w := newWorkspace(t, s, srv, "bob", "S/CSR")
	os.MkdirAll(w.Abs("real"), 0o755)
	if err := os.Symlink("real", w.Abs("linked")); err != nil {
		t.Fatal(err)
	}
	if err := w.Move("adsl.sas", "linked/adsl.sas"); err == nil || !strings.Contains(err.Error(), "symbolically linked") {
		t.Fatalf("mv into a linked directory: %v", err)
	}
	if _, err := os.Stat(w.Abs("adsl.sas")); err != nil {
		t.Fatalf("the file was moved: %v", err)
	}
	if _, moved := w.Pending.Moves["linked/adsl.sas"]; moved {
		t.Fatal("the rename was recorded")
	}
}

// Willow 0.1.0 locked the name as it was typed, so a lock can exist under a
// spelling no file has. 'wlw unlock' with that spelling releases it; when the
// file's own name is locked, that is the lock meant.
func TestUnlockReleasesALockUnderTheTypedSpelling(t *testing.T) {
	s, srv := twoUsers(t)
	commitAs(t, s, "alice", "S/CSR/adam/adsl.sas", "data adsl; run;\n", nil)
	w := newWorkspace(t, s, srv, "bob", "S/CSR")
	bob, _ := s.UserByName("bob")
	old := func() {
		t.Helper()
		// No call of the store's makes such a lock any more, so the row is
		// written as that release wrote it, straight into the database.
		db, err := sql.Open("sqlite", "file:"+filepath.Join(s.Dir(), "willow.db")+"?_pragma=busy_timeout(10000)")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec("INSERT INTO locks (path, user_id, comment, acquired_at) VALUES (?, ?, '', '2026-11-30T09:00:00Z')",
			"S/CSR/ADAM/adsl.sas", bob.ID); err != nil {
			t.Fatal(err)
		}
	}
	locked := func() string {
		t.Helper()
		ls, err := s.Locks("S/CSR")
		if err != nil {
			t.Fatal(err)
		}
		var ps []string
		for _, l := range ls {
			ps = append(ps, l.Path)
		}
		return strings.Join(ps, ",")
	}

	old()
	if err := w.Unlock([]string{"ADAM/adsl.sas"}, false, ""); err != nil {
		t.Fatalf("unlock of the 0.1.0 lock: %v", err)
	}
	if got := locked(); got != "" {
		t.Fatalf("still locked: %s", got)
	}

	old()
	if _, err := w.Lock([]string{"adam/adsl.sas"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := w.Unlock([]string{"ADAM/adsl.sas"}, false, ""); err != nil {
		t.Fatal(err)
	}
	if got := locked(); got != "S/CSR/ADAM/adsl.sas" {
		t.Fatalf("locks left: %q, want only the 0.1.0 one", got)
	}
	if err := w.Unlock([]string{"ADAM/adsl.sas"}, false, ""); err != nil {
		t.Fatal(err)
	}
	if got := locked(); got != "" {
		t.Fatalf("still locked: %s", got)
	}
}

// foldsCase reports whether the file system holding dir takes names that
// differ in letter case for one file, as Windows and macOS do.
func foldsCase(dir string) bool {
	p := filepath.Join(dir, "Probe")
	os.WriteFile(p, nil, 0o644)
	defer os.Remove(p)
	_, err := os.Stat(filepath.Join(dir, "pROBE"))
	return err == nil
}

// names lists a directory as the file system spells it.
func names(t *testing.T, dir string) string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if e.Name() != metaDir {
			out = append(out, e.Name())
		}
	}
	return strings.Join(out, ",")
}

// Where letter case is not told apart, a file renamed on the server to
// another spelling of its name is the same file here. A copy edited here
// follows the rename and keeps the edit. It used to become a deletion in
// conflict beside an addition in conflict, and resolving the first deleted
// the file the second was about.
func TestUpdateFollowsACaseOnlyRenameOfAnEditedFile(t *testing.T) {
	s, srv := twoUsers(t)
	a := newWorkspace(t, s, srv, "alice", "S/CSR")
	if !foldsCase(a.Dir) {
		t.Skip("this file system tells letter case apart")
	}
	rename := func(from, to, content string) {
		t.Helper()
		if _, err := a.Lock([]string{from}, ""); err != nil {
			t.Fatal(err)
		}
		if err := a.Move(from, to); err != nil {
			t.Fatal(err)
		}
		if content != "" {
			write(t, a, to, content, 0o644)
		}
	}
	commit := func(msg string) {
		t.Helper()
		if _, err := a.Commit(msg, nil, true); err != nil {
			t.Fatal(err)
		}
	}
	write(t, a, "ADAM/ADSL.sas", "data adsl; run;\n", 0o644)
	write(t, a, "ADAM/adae.sas", "data adae; run;\n", 0o644)
	if _, err := a.Add([]string{"ADAM/ADSL.sas", "ADAM/adae.sas"}); err != nil {
		t.Fatal(err)
	}
	commit("add")
	b := newWorkspace(t, s, srv, "bob", "S/CSR")
	// As on Windows: an executable flag is kept by wlw, not by the file.
	noBits := false
	b.Cfg.ExecBits = &noBits
	write(t, b, "ADAM/ADSL.sas", "bob's edit\n", 0o644)
	check := func(conflicts, status, dir, file string) *UpdateResult {
		t.Helper()
		res, err := b.Update(0)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(res.Conflicts, ","); got != conflicts {
			t.Fatalf("conflicts %q, want %q", got, conflicts)
		}
		if got := statusOf(t, b); got != status {
			t.Fatalf("status %q, want %q", got, status)
		}
		if got := names(t, b.Dir); got != dir {
			t.Fatalf("the working copy holds %q, want %q", got, dir)
		}
		if got := names(t, filepath.Join(b.Dir, dir)); got != file {
			t.Fatalf("%s holds %q, want %q", dir, got, file)
		}
		if got, _ := os.ReadFile(b.Abs(dir + "/adsl.sas")); string(got) != "bob's edit\n" {
			t.Fatalf("the edit is gone: %q", got)
		}
		return res
	}

	// The file is renamed: the edit follows, and nothing is in conflict.
	rename("ADAM/ADSL.sas", "ADAM/adsl.sas", "")
	commit("lower case")
	check("", "M ADAM/adsl.sas", "ADAM", "adae.sas,adsl.sas")

	// Renamed and changed: one conflict, under the new name.
	rename("ADAM/adsl.sas", "ADAM/Adsl.sas", "data adsl; set dm; run;\n")
	commit("capital, and a change")
	check("ADAM/Adsl.sas", "C ADAM/Adsl.sas", "ADAM", "Adsl.sas,adae.sas")
	if c := b.Conflicts["ADAM/Adsl.sas"]; c.Kind != "modify" {
		t.Fatalf("a %s conflict, want modify", c.Kind)
	}
	if err := b.Resolve("ADAM/Adsl.sas", "mine"); err != nil {
		t.Fatal(err)
	}

	// The directory is renamed, and the file in it once more: both are
	// renamed here, and so is what else the directory holds: a second
	// edited file, a file nobody edited, a file scheduled for addition,
	// typed in a spelling of its own, a file renamed into the directory
	// here, and an edited file that was deleted in the same revision,
	// which is the one conflict. An executable flag set here stays with
	// its file.
	write(t, a, "ADAM/admh.sas", "data admh; run;\n", 0o644)
	write(t, a, "ADAM/adlb.sas", "data adlb; run;\n", 0o644)
	write(t, a, "dm.sas", "data dm; run;\n", 0o644)
	if _, err := a.Add([]string{"ADAM/admh.sas", "ADAM/adlb.sas", "dm.sas"}); err != nil {
		t.Fatal(err)
	}
	commit("one more")
	if _, err := b.Update(0); err != nil {
		t.Fatal(err)
	}
	write(t, b, "ADAM/adae.sas", "bob's other edit\n", 0o644)
	write(t, b, "ADAM/admh.sas", "bob's third edit\n", 0o644)
	write(t, b, "AdAm/advs.sas", "data advs; run;\n", 0o644)
	if _, err := b.Add([]string{"AdAm/advs.sas"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Chmod([]string{"ADAM/Adsl.sas", "AdAm/advs.sas"}, true); err != nil {
		t.Fatal(err)
	}
	if err := b.Move("dm.sas", "ADAM/addm.sas"); err != nil {
		t.Fatal(err)
	}
	rename("ADAM/Adsl.sas", "adam/ADSL.sas", "")
	rename("ADAM/adae.sas", "adam/adae.sas", "")
	rename("ADAM/adlb.sas", "adam/ADLB.sas", "")
	if _, err := a.Lock([]string{"ADAM/admh.sas"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := a.Remove([]string{"ADAM/admh.sas"}, false); err != nil {
		t.Fatal(err)
	}
	commit("lower-case directory")
	res := check("adam/admh.sas", "M adam/ADSL.sas, M adam/adae.sas, R adam/addm.sas <dm.sas, C adam/admh.sas, A adam/advs.sas", "adam", "ADLB.sas,ADSL.sas,adae.sas,addm.sas,admh.sas,advs.sas")
	if got := strings.Join(res.Updated, ","); got != "adam/ADLB.sas,adam/ADSL.sas,adam/adae.sas" {
		t.Fatalf("update reports %q as renamed", got)
	}
	if len(b.Pending.Moves) != 1 || b.Pending.Moves["adam/addm.sas"] != "dm.sas" {
		t.Fatalf("the rename made here is recorded as %v", b.Pending.Moves)
	}
	if len(b.Pending.Exec) != 2 || !b.Pending.Exec["adam/ADSL.sas"] || !b.Pending.Exec["adam/advs.sas"] {
		t.Fatalf("executable flags after the renames: %v", b.Pending.Exec)
	}
	// Keeping the deleted file adds it again, under the directory's name.
	if err := b.Resolve("adam/admh.sas", "mine"); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, b); got != "M adam/ADSL.sas, M adam/adae.sas, R adam/addm.sas <dm.sas, A adam/admh.sas, A adam/advs.sas" {
		t.Fatalf("status after keeping the deleted file: %q", got)
	}
}

// What the renaming leaves alone. An update that is refused because of a
// rename made here changes nothing, as the manual says, so it renames
// nothing either. And a file removed here and written again under another
// spelling of its name, or of its directory's, is not the file the server
// renamed: the removal is settled, as for any file deleted on both sides,
// and what was written is in conflict with the file that has the name now.
func TestUpdateRenamesOnlyTheFileItFollows(t *testing.T) {
	s, srv := twoUsers(t)
	a := newWorkspace(t, s, srv, "alice", "S/CSR")
	if !foldsCase(a.Dir) {
		t.Skip("this file system tells letter case apart")
	}
	rename := func(from, to string) {
		t.Helper()
		if _, err := a.Lock([]string{from}, ""); err != nil {
			t.Fatal(err)
		}
		if err := a.Move(from, to); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(w *Workspace, msg string) {
		t.Helper()
		if _, err := w.Commit(msg, nil, true); err != nil {
			t.Fatal(err)
		}
	}
	all := []string{"ADAM/ADSL.sas", "ADAM/adae.sas", "ADSL.sas", "dm.sas"}
	for _, name := range all {
		write(t, a, name, "data "+name+"; run;\n", 0o644)
	}
	if _, err := a.Add(all); err != nil {
		t.Fatal(err)
	}
	commit(a, "add")
	b := newWorkspace(t, s, srv, "bob", "S/CSR")
	refused := func(why, holds string) {
		t.Helper()
		if _, err := b.Update(0); err == nil || !strings.Contains(err.Error(), why) {
			t.Fatalf("update answered %v, want it refused: %s", err, why)
		}
		if got := names(t, b.Dir); got != holds {
			t.Fatalf("a refused update left %q, want %q", got, holds)
		}
	}
	replace := func(removed, written string) {
		t.Helper()
		if err := b.Remove([]string{removed}, false); err != nil {
			t.Fatal(err)
		}
		write(t, b, written, "bob's own\n", 0o644)
		if _, err := b.Add([]string{written}); err != nil {
			t.Fatal(err)
		}
	}
	conflict := func(local, holds string) {
		t.Helper()
		res, err := b.Update(0)
		if err != nil {
			t.Fatal(err)
		}
		if got := statusOf(t, b); got != "C "+local || strings.Join(res.Conflicts, ",") != local {
			t.Fatalf("status %q, conflicts %v, want one conflict on %s", got, res.Conflicts, local)
		}
		if got, _ := os.ReadFile(b.Abs(local)); string(got) != "bob's own\n" {
			t.Fatalf("what was written is gone: %q", got)
		}
		if got := names(t, b.Dir); got != holds {
			t.Fatalf("the working copy holds %q, want %q", got, holds)
		}
		if err := b.Resolve(local, "theirs"); err != nil {
			t.Fatal(err)
		}
	}

	// The source of a rename made here changed.
	if err := b.Move("dm.sas", "dm2.sas"); err != nil {
		t.Fatal(err)
	}
	rename("ADSL.sas", "adsl.sas")
	if _, err := a.Lock([]string{"dm.sas"}, ""); err != nil {
		t.Fatal(err)
	}
	write(t, a, "dm.sas", "data dm; set raw.dm; run;\n", 0o644)
	commit(a, "lower case, and a change")
	refused("dm.sas changed on the server", "ADAM,ADSL.sas,dm2.sas")
	if err := b.Move("dm2.sas", "dm.sas"); err != nil {
		t.Fatal(err)
	}

	// A file removed and written again under the other spelling.
	replace("ADSL.sas", "adsl.sas")
	conflict("adsl.sas", "ADAM,adsl.sas,dm.sas")

	// The name a file was renamed to here was taken, in the spelling the
	// server gave its directory.
	if err := b.Move("dm.sas", "ADAM/addm.sas"); err != nil {
		t.Fatal(err)
	}
	rename("ADAM/ADSL.sas", "adam/ADSL.sas")
	rename("ADAM/adae.sas", "adam/adae.sas")
	write(t, a, "adam/addm.sas", "data addm; run;\n", 0o644)
	if _, err := a.Add([]string{"adam/addm.sas"}); err != nil {
		t.Fatal(err)
	}
	commit(a, "lower-case directory, and one more")
	refused("adam/addm.sas was added on the server", "ADAM,adsl.sas")
	if err := b.Move("ADAM/addm.sas", "dm.sas"); err != nil {
		t.Fatal(err)
	}

	// A file removed and written again in a directory that is renamed.
	replace("ADAM/ADSL.sas", "adam/ADSL.sas")
	conflict("adam/ADSL.sas", "adam,adsl.sas,dm.sas")

	// A file renamed here from the directory's new spelling to the old
	// one is, once the directory is renamed, where the server has it: no
	// rename is left to commit.
	for _, name := range []string{"ADSL.sas", "adae.sas", "addm.sas"} {
		rename("adam/"+name, "Adam/"+name)
	}
	commit(a, "capital")
	write(t, b, "Adam/advs.sas", "data advs; run;\n", 0o644)
	if _, err := b.Add([]string{"Adam/advs.sas"}); err != nil {
		t.Fatal(err)
	}
	commit(b, "one more")
	if err := b.Move("Adam/advs.sas", "adam/advs.sas"); err != nil {
		t.Fatal(err)
	}
	rename("dm.sas", "DM.sas")
	commit(a, "later")
	res, err := b.Update(0)
	if err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, b); got != "" || len(b.Pending.Moves) != 0 {
		t.Fatalf("status %q, renames %v", got, b.Pending.Moves)
	}
	if m := b.Files["Adam/advs.sas"]; m.Rev != res.Rev {
		t.Fatalf("the file is at r%d after an update to r%d", m.Rev, res.Rev)
	}
	if got := names(t, b.Dir); got != "Adam,DM.sas,adsl.sas" {
		t.Fatalf("the working copy holds %q", got)
	}
}

// A file removed here leaves its name free, in any spelling of it, for a
// file renamed here: update goes ahead, and one commit takes both.
func TestUpdateAllowsARenameOntoARemovedName(t *testing.T) {
	s, srv := twoUsers(t)
	a := newWorkspace(t, s, srv, "alice", "S/CSR")
	write(t, a, "adsl.sas", "data adsl; run;\n", 0o644)
	write(t, a, "dm.sas", "data dm; run;\n", 0o644)
	if _, err := a.Add([]string{"adsl.sas", "dm.sas"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Commit("add", nil, true); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Lock([]string{"adsl.sas", "dm.sas"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := a.Remove([]string{"adsl.sas"}, false); err != nil {
		t.Fatal(err)
	}
	if err := a.Move("dm.sas", "ADSL.sas"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Update(0); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, a); got != "R ADSL.sas <dm.sas, D adsl.sas" {
		t.Fatalf("status %q", got)
	}
	if _, err := a.Commit("one for the other", nil, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := serverFile(t, s, "S/CSR/ADSL.sas"); got != "data dm; run;\n" {
		t.Fatalf("the server has %q", got)
	}
}

// A file removed here gives its name up, and another file may take another
// spelling of it: one renamed to it, or added under it. Where letter case is
// not told apart, that file is the one a write to the removed name replaces.
// 'wlw resolve --theirs' and 'wlw revert' of the removed file wrote over it,
// and the edits in it were lost. Both are refused until the name is free
// again, on every file system: the repository holds one of the two names.
func TestARemovedFileDoesNotComeBackOverAnother(t *testing.T) {
	const (
		first   = "data foo; run;\n"
		changed = "data foo; set x; run;\n"
		bobs    = "bob's own work\n"
	)
	takers := map[string]struct {
		take   func(t *testing.T, b *Workspace)
		status string // of the file that took the name, under the name given
	}{
		"renamed": {func(t *testing.T, b *Workspace) {
			if err := b.Move("bar.sas", "FOO.sas"); err != nil {
				t.Fatal(err)
			}
			write(t, b, "FOO.sas", bobs, 0o644)
		}, "R %s <bar.sas"},
		"added": {func(t *testing.T, b *Workspace) {
			write(t, b, "FOO.sas", bobs, 0o644)
			if _, err := b.Add([]string{"FOO.sas"}); err != nil {
				t.Fatal(err)
			}
		}, "A %s"},
	}
	for _, how := range []string{"resolve --theirs", "revert"} {
		for _, taker := range []string{"renamed", "added"} {
			t.Run(how+" over a file "+taker, func(t *testing.T) {
				s, srv := twoUsers(t)
				a := newWorkspace(t, s, srv, "alice", "S/CSR")
				write(t, a, "foo.sas", first, 0o644)
				write(t, a, "bar.sas", "data bar; run;\n", 0o644)
				if _, err := a.Add([]string{"foo.sas", "bar.sas"}); err != nil {
					t.Fatal(err)
				}
				if _, err := a.Commit("add", nil, true); err != nil {
					t.Fatal(err)
				}
				b := newWorkspace(t, s, srv, "bob", "S/CSR")
				if err := b.Remove([]string{"foo.sas"}, false); err != nil {
					t.Fatal(err)
				}
				takers[taker].take(t, b)
				removed, want := "D foo.sas", first
				back := func() error {
					_, err := b.Revert([]string{"foo.sas"})
					return err
				}
				if how == "resolve --theirs" {
					if _, err := a.Lock([]string{"foo.sas"}, ""); err != nil {
						t.Fatal(err)
					}
					write(t, a, "foo.sas", changed, 0o644)
					if _, err := a.Commit("change", nil, true); err != nil {
						t.Fatal(err)
					}
					if _, err := b.Update(0); err != nil {
						t.Fatal(err)
					}
					removed, want = "C foo.sas", changed
					back = func() error { return b.Resolve("foo.sas", "theirs") }
				}
				holds := func(name, content string) {
					t.Helper()
					if got, err := os.ReadFile(b.Abs(name)); err != nil || string(got) != content {
						t.Fatalf("%s holds %q (%v), want %q", name, got, err, content)
					}
				}
				before := fmt.Sprintf(takers[taker].status, "FOO.sas") + ", " + removed
				if got := statusOf(t, b); got != before {
					t.Fatalf("status %q, want %q", got, before)
				}
				// Reverting FOO.sas is not the way out: that discards the
				// edits in a renamed file, and leaves an added one in place.
				err := back()
				if err == nil || !strings.Contains(err.Error(), "cannot bring back foo.sas: FOO.sas") ||
					!strings.Contains(err.Error(), "'wlw mv'") || strings.Contains(err.Error(), "revert") {
					t.Fatalf("%s answered %v, want it refused because of FOO.sas", how, err)
				}
				holds("FOO.sas", bobs)
				if got := statusOf(t, b); got != before {
					t.Fatalf("a refused %s left status %q, want %q", how, got, before)
				}
				// Under another name the file is out of the way.
				if err := b.Move("FOO.sas", "baz.sas"); err != nil {
					t.Fatal(err)
				}
				if err := back(); err != nil {
					t.Fatal(err)
				}
				holds("foo.sas", want)
				holds("baz.sas", bobs)
				if got, want := statusOf(t, b), fmt.Sprintf(takers[taker].status, "baz.sas"); got != want {
					t.Fatalf("status %q, want %q", got, want)
				}
			})
		}
	}
}

// Where letter case is not told apart, a file written under another
// spelling of a removed file's name, or of its directory's, is in the
// removed file's place, also when it was never added. 'wlw revert' and
// 'wlw resolve --theirs' of the removed file wrote over it. They are refused
// until it is moved away.
func TestARemovedFileDoesNotComeBackOverAnUntrackedFile(t *testing.T) {
	for _, tc := range []struct{ removed, written, top, kept string }{
		{"foo.sas", "FOO.sas", "FOO.sas", "? kept"},
		{"adam/adsl.sas", "ADAM/adsl.sas", "ADAM", "? kept/adsl.sas"},
	} {
		t.Run(tc.written, func(t *testing.T) {
			s, srv := twoUsers(t)
			a := newWorkspace(t, s, srv, "alice", "S/CSR")
			if !foldsCase(a.Dir) {
				t.Skip("this file system tells letter case apart")
			}
			write(t, a, tc.removed, "data one; run;\n", 0o644)
			if _, err := a.Add([]string{tc.removed}); err != nil {
				t.Fatal(err)
			}
			if _, err := a.Commit("add", nil, true); err != nil {
				t.Fatal(err)
			}
			b := newWorkspace(t, s, srv, "bob", "S/CSR")
			if err := b.Remove([]string{tc.removed}, false); err != nil {
				t.Fatal(err)
			}
			write(t, b, tc.written, "bob's own work\n", 0o644)
			refused := func(what string, err error) {
				t.Helper()
				if err == nil || !strings.Contains(err.Error(), tc.written+" is in its place") {
					t.Fatalf("%s answered %v, want it refused because of %s", what, err, tc.written)
				}
				if got, _ := os.ReadFile(b.Abs(tc.written)); string(got) != "bob's own work\n" {
					t.Fatalf("after a refused %s %s holds %q", what, tc.written, got)
				}
			}
			_, err := b.Revert([]string{tc.removed})
			refused("revert", err)
			if _, err := a.Lock([]string{tc.removed}, ""); err != nil {
				t.Fatal(err)
			}
			write(t, a, tc.removed, "data two; run;\n", 0o644)
			if _, err := a.Commit("change", nil, true); err != nil {
				t.Fatal(err)
			}
			if _, err := b.Update(0); err != nil {
				t.Fatal(err)
			}
			refused("resolve --theirs", b.Resolve(tc.removed, "theirs"))
			if err := os.Rename(b.Abs(tc.top), b.Abs("kept")); err != nil {
				t.Fatal(err)
			}
			if err := b.Resolve(tc.removed, "theirs"); err != nil {
				t.Fatal(err)
			}
			if got, _ := os.ReadFile(b.Abs(tc.removed)); string(got) != "data two; run;\n" {
				t.Fatalf("%s holds %q", tc.removed, got)
			}
			if got := statusOf(t, b); got != tc.kept {
				t.Fatalf("status %q, want %q", got, tc.kept)
			}
		})
	}
}

// 'wlw resolve --mine' on a file removed here keeps the removal, so there is
// no file of yours to keep. A file at the name was written after the removal,
// or is another file that has the name in another spelling where letter case
// is not told apart. It was made read-only, as a kept file without its lock
// is.
func TestResolveMineLeavesAFileAtARemovedNameAlone(t *testing.T) {
	s, srv := twoUsers(t)
	a := newWorkspace(t, s, srv, "alice", "S/CSR")
	write(t, a, "foo.sas", "data foo; run;\n", 0o644)
	if _, err := a.Add([]string{"foo.sas"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Commit("add", nil, true); err != nil {
		t.Fatal(err)
	}
	b := newWorkspace(t, s, srv, "bob", "S/CSR")
	if err := b.Remove([]string{"foo.sas"}, false); err != nil {
		t.Fatal(err)
	}
	write(t, b, "foo.sas", "written again\n", 0o644)
	if _, err := a.Lock([]string{"foo.sas"}, ""); err != nil {
		t.Fatal(err)
	}
	write(t, a, "foo.sas", "data foo; set x; run;\n", 0o644)
	if _, err := a.Commit("change", nil, true); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Update(0); err != nil {
		t.Fatal(err)
	}
	if err := b.Resolve("foo.sas", "mine"); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, b); got != "D foo.sas" {
		t.Fatalf("status %q", got)
	}
	if st, err := os.Stat(b.Abs("foo.sas")); err != nil || st.Mode().Perm()&0o200 == 0 {
		t.Fatalf("the file written at the removed name is read-only, or gone (%v)", err)
	}
}
