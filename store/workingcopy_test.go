package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ryanbarlow97/willow/core"
)

func boolp(b bool) *bool { return &b }

// The executable flag is versioned like svn:executable: set on add, changed
// on its own, hashed into the changeset, and shown in the diff.
func TestExecutableFlag(t *testing.T) {
	f := setup(t)
	const p = "S/run_all.sh"
	blob := f.put(f.alice, "#!/bin/sh\nsas adsl.sas\n")
	if _, err := f.s.Commit(f.alice, CommitRequest{Message: "add run-all", Changes: []ChangeRequest{
		{Path: p, Op: "add", Blob: blob, Exec: boolp(true)}}}); err != nil {
		t.Fatal(err)
	}
	if e, _ := f.s.Stat(p, 0); !e.Exec {
		t.Fatal("added file is not executable")
	}
	if _, es, _ := f.s.Tree("S", 0); len(es) != 1 || !es[0].Exec {
		t.Fatalf("tree lost the flag: %+v", es)
	}
	f.lock(f.alice, p)
	modify := func(exec *bool) (*CommitResult, error) {
		return f.s.Commit(f.alice, CommitRequest{Message: "mode", Changes: []ChangeRequest{
			{Path: p, Op: "modify", Blob: blob, BaseRev: f.head(), BaseBlob: blob, Exec: exec}}})
	}
	// Leaving the flag out keeps it, so an older client changes nothing.
	if _, err := modify(nil); err == nil || !strings.Contains(err.Error(), "unchanged") {
		t.Fatalf("a modify without the flag cleared it or committed nothing: %v", err)
	}
	res, err := modify(boolp(false))
	if err != nil {
		t.Fatal(err)
	}
	if c := res.Changeset.Changes; len(c) != 1 || c[0].Action != "M" || c[0].Exec || c[0].Blob != blob {
		t.Fatalf("mode-only change recorded as %+v", c)
	}
	ds, err := f.s.ChangesetDiff(res.Changeset.Rev, nil)
	if err != nil || len(ds) != 1 || strings.Join(ds[0].Notes, ";") != "the file is no longer executable" {
		t.Fatalf("diff notes %+v, %v", ds, err)
	}
	if d, _ := f.s.DiffRevs(p, 1, 0); strings.Join(d.Notes, ";") != "the file is no longer executable" {
		t.Fatalf("revision diff notes %v", d.Notes)
	}
	f.verifyClean()

	f.s.db.Exec("UPDATE file_changes SET exec = 1 WHERE rev = 2")
	f.s.db.Exec("UPDATE changesets SET v = 1 WHERE rev = 1")
	rep, err := f.s.Verify(nil)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(rep.Problems, "\n")
	for _, want := range []string{"r2 content does not match", "r1 is a version 1 changeset"} {
		if !strings.Contains(all, want) {
			t.Errorf("verify did not report %q; got:\n%s", want, all)
		}
	}
}

func (f *fixture) move(u *User, from, to, content string) (*CommitResult, error) {
	e, err := f.s.Stat(from, 0)
	if err != nil {
		return nil, err
	}
	return f.s.Commit(u, CommitRequest{Message: "rename " + from, Changes: []ChangeRequest{
		{Path: to, Op: "move", From: from, Blob: f.put(u, content), BaseRev: f.head(), BaseBlob: e.Blob}}})
}

// A rename is recorded as svn move records it, and history, blame, the log,
// the diff, the lock and QC authorship all follow it.
func TestMoveKeepsHistory(t *testing.T) {
	f := setup(t)
	const old, nu = "S/adam/adsl.sas", "S/adam/adsl_main.sas"
	f.mustWrite(f.alice, old, "data adsl;\n  set dm;\nrun;\n")
	f.lock(f.alice, old)
	f.mustWrite(f.alice, old, "data adsl;\n  set dm;\n  trt01p = arm;\nrun;\n")
	f.unlock(f.alice, old)

	if _, err := f.move(f.carol, old, nu, "x\n"); code(err) != "locked" {
		t.Fatalf("rename without the lock: %v", err)
	}
	if _, err := f.s.AcquireLocks(f.carol, LockRequest{Paths: []string{old}, Head: true, Comment: "renaming"}); err != nil {
		t.Fatal(err)
	}
	res, err := f.move(f.carol, old, nu, "data adsl;\n  set dm;\n  trt01p = arm;\n  trt01a = actarm;\nrun;\n")
	if err != nil {
		t.Fatal(err)
	}
	cs := res.Changeset
	// sorted by path: adsl.sas before adsl_main.sas
	if len(cs.Changes) != 2 || cs.Changes[1].Path != nu || cs.Changes[1].From != old || cs.Changes[1].FromRev != 2 ||
		cs.Changes[0].Path != old || cs.Changes[0].Action != "D" {
		t.Fatalf("rename recorded as %+v", cs.Changes)
	}
	if _, err := f.s.Stat(old, 0); code(err) != "not_found" {
		t.Fatalf("old path still exists: %v", err)
	}

	hist, err := f.s.History(nu, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	var revs []string
	for _, v := range hist {
		revs = append(revs, v.Path+"@"+v.Action)
	}
	if strings.Join(revs, " ") != old+"@A "+old+"@M "+nu+"@A" {
		t.Fatalf("history %v", revs)
	}
	bl, err := f.s.Blame(nu, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	var tags []int64
	for _, l := range bl {
		tags = append(tags, l.Rev)
	}
	if len(tags) != 5 || tags[0] != 1 || tags[1] != 1 || tags[2] != 2 || tags[3] != 3 || tags[4] != 1 || bl[0].Author != "alice" {
		t.Fatalf("blame did not follow the rename: %v", tags)
	}
	log, err := f.s.Log(nu, 10, 0, nil)
	if err != nil || len(log) != 3 || log[0].Changes[0].Path != nu || log[2].Changes[0].Path != old {
		t.Fatalf("log %+v, %v", log, err)
	}
	if len(log[0].Changes) != 1 {
		t.Fatalf("the rename's log entry should show only the renamed file: %+v", log[0].Changes)
	}
	ds, err := f.s.ChangesetDiff(cs.Rev, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 1 || ds[0].From != old || ds[0].Added != 1 || ds[0].Removed != 0 || !strings.Contains(ds[0].Unified, old+"@r2") {
		t.Fatalf("rename diff %+v", ds)
	}
	// without its comment, which was written for readers of the old path
	if ls, _ := f.s.Locks("S"); len(ls) != 1 || ls[0].Path != nu || ls[0].Owner != "carol" || ls[0].Comment != "" {
		t.Fatalf("the lock did not move with the file: %+v", ls)
	}
	// alice wrote the program before carol renamed it: she is an author.
	if _, err := f.s.RequestQC(f.carol, nu, "alice", cred(f.carol), "", ""); code(err) != "forbidden" {
		t.Fatalf("the program's original author may QC it after a rename: %v", err)
	}
	if _, err := f.s.RequestQC(f.carol, nu, "bob", cred(f.carol), "", ""); err != nil {
		t.Fatal(err)
	}
	f.verifyClean()
}

// A rename may change only letter case (it is a rename on Windows too), but
// names that Windows or macOS would open as one file may not coexist,
// whatever their case or Unicode form, and new names must be NFC.
func TestNamesFoldCaseAndUnicode(t *testing.T) {
	f := setup(t)
	f.mustWrite(f.alice, "S/a.sas", "a\n")
	f.lock(f.alice, "S/a.sas")
	if _, err := f.move(f.alice, "S/a.sas", "S/A.sas", "a\n"); err != nil {
		t.Fatalf("case-only rename: %v", err)
	}
	f.mustWrite(f.alice, "S/É.sas", "x\n")
	if _, err := f.write(f.alice, "S/é.sas", "y\n"); code(err) != "bad_request" {
		t.Fatalf("names differing in non-ASCII letter case coexist: %v", err)
	}
	if _, err := f.write(f.alice, "S/été.sas", "y\n"); code(err) != "bad_request" || !strings.Contains(err.Error(), "form C") {
		t.Fatalf("a decomposed (NFD) name was accepted: %v", err)
	}
	f.mustWrite(f.alice, "S/été.sas", "z\n")
	if _, err := f.s.Commit(f.alice, CommitRequest{Message: "two", Changes: []ChangeRequest{
		{Path: "S/x/Ü.sas", Op: "add", Blob: f.put(f.alice, "1\n"), BaseRev: f.head()},
		{Path: "S/x/ü.sas", Op: "add", Blob: f.put(f.alice, "2\n"), BaseRev: f.head()},
	}}); code(err) != "bad_request" {
		t.Fatalf("two adds differing in letter case: %v", err)
	}
	f.verifyClean()
}

// Someone who cannot see where a file was renamed from sees it start at the
// rename: no old path, no history, no blame or diff from before.
func TestMoveFromRestrictedArea(t *testing.T) {
	f := setup(t)
	const old, nu = "CPD1/ST01/UNBLINDED/t_eff.sas", "CPD1/ST01/CSR/t_eff.sas"
	f.mustWrite(f.alice, old, "proc means;\nrun;\n")
	if err := f.s.CreateArea(f.admin, Area{Path: "CPD1/ST01/UNBLINDED", Kind: "effort", Title: "Unblinded"}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetAreaAccess(f.admin, "CPD1/ST01/UNBLINDED", true, []string{"alice"}); err != nil {
		t.Fatal(err)
	}
	f.lock(f.alice, old)
	if _, err := f.move(f.bob, old, "CPD1/ST01/CSR/x.sas", "x\n"); code(err) != "not_found" {
		t.Fatalf("a non-member renamed a restricted file: %v", err)
	}
	res, err := f.move(f.alice, old, nu, "proc means;\nrun;\n")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := f.s.Access(f.bob)
	hist, _ := f.s.History(nu, 0, b)
	if err := f.s.RedactHistory(b, hist); err != nil {
		t.Fatal(err)
	}
	if len(hist) != 1 || hist[0].From != "" {
		t.Fatalf("history shows the restricted past: %+v", hist)
	}
	log, _ := f.s.Log(nu, 10, 0, b)
	if len(log) != 1 || !b.RedactChangeset(&log[0]) || log[0].Changes[0].From != "" {
		t.Fatalf("log shows the restricted past: %+v", log)
	}
	bl, _ := f.s.Blame(nu, 0, b)
	if len(bl) != 2 || bl[0].Rev != res.Changeset.Rev {
		t.Fatalf("blame follows into the restricted area: %+v", bl)
	}
	if bl, _ := f.s.Blame(nu, 0, nil); bl[0].Rev != 1 {
		t.Fatalf("full blame should reach r1, got r%d", bl[0].Rev)
	}
	ds, _ := f.s.ChangesetDiff(res.Changeset.Rev, b)
	for _, d := range ds {
		if d.Path == nu && (d.From != "" || d.Added != 2) {
			t.Fatalf("diff against the restricted file: %+v", d)
		}
	}
}

// The policy at the repository root is checked when committed and enforced
// on every commit after it.
func TestLineEndingPolicy(t *testing.T) {
	f := setup(t)
	if _, err := f.write(f.alice, core.AttributesFile, "* text=maybe\n"); code(err) != "bad_request" {
		t.Fatalf("a policy with an unknown attribute was stored: %v", err)
	}
	f.mustWrite(f.alice, core.AttributesFile, "* text=auto\n*.bat eol=crlf\n*.xpt binary\n")
	if _, err := f.write(f.alice, "S/a.sas", "data a;\r\nrun;\r\n"); code(err) != "bad_request" || !strings.Contains(err.Error(), "CRLF") {
		t.Fatalf("CRLF text stored against the policy: %v", err)
	}
	f.mustWrite(f.alice, "S/a.sas", "data a;\nrun;\n")
	f.mustWrite(f.alice, "S/d.xpt", "HEADER\r\n")
	f.mustWrite(f.alice, "S/blob.dat", "\x00\x01\r\n")
	a, err := f.s.Attributes(0)
	if err != nil {
		t.Fatal(err)
	}
	// as in git, a later eol keeps text=auto from an earlier line
	if text, eol := a.Lookup("S/run.bat"); text != core.TextAuto || eol != "crlf" {
		t.Fatalf("lookup %d %q", text, eol)
	}
}

// A repository from before executable flags and renames keeps verifying, and
// its names take part in the new collision checks.
func TestUpgradeToVersion2Changesets(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	alice, _ := s.CreateUser(nil, "alice", "Alice Example", "alice@example.org", pw, RoleProgrammer)
	h, err := s.PutContent(alice, []byte("x\n"))
	if err != nil {
		t.Fatal(err)
	}
	cs := &Changeset{Rev: 1, ParentID: GenesisHash, Author: "alice", Message: "old", CreatedAt: "2026-01-01T00:00:00.000Z", Version: 1,
		Changes: []FileChange{{Path: "S/É.sas", Action: "A", Blob: h, Size: 2}}}
	// The SHA-256 of the version 1 encoding of this changeset, computed
	// outside Willow, so a change to that encoding cannot pass unnoticed.
	const pinned = "f020b32653dd966d6d1bf900123e8206e3fd4fa7e5337457c70af949d641aedd"
	if cs.ID = changesetID(cs); cs.ID != pinned {
		t.Fatalf("the version 1 changeset id changed: %s", cs.ID)
	}
	for _, q := range []string{
		"ALTER TABLE file_changes DROP COLUMN exec",
		"ALTER TABLE file_changes DROP COLUMN from_path",
		"ALTER TABLE file_changes DROP COLUMN from_rev",
		"ALTER TABLE changesets DROP COLUMN v",
		// nor was the folded form of a name kept
		"DROP INDEX file_changes_fold",
		"ALTER TABLE file_changes DROP COLUMN fold",
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO changesets(rev, id, parent_id, author_id, author, message, created_at) VALUES (1,?,?,?,?,?,?)`,
		cs.ID, cs.ParentID, alice.ID, cs.Author, cs.Message, cs.CreatedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO file_changes(rev, path, action, blob, size) VALUES (1, 'S/É.sas', 'A', ?, 2)`, h); err != nil {
		t.Fatal(err)
	}
	// As that commit recorded itself in the audit trail.
	if err := appendAudit(s.db, alice, "commit", "r1", map[string]any{
		"id": cs.ID, "message": cs.Message, "changes": []string{"A S/É.sas"}, "released_locks": false,
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = OpenExisting(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	f := &fixture{t: t, s: s, alice: alice}
	f.verifyClean()
	if c, _ := s.Changeset(1); c.Version != 1 {
		t.Fatalf("an old changeset reads as version %d", c.Version)
	}
	if _, err := f.write(alice, "S/é.sas", "y\n"); code(err) != "bad_request" {
		t.Fatalf("an old name was not folded for collisions: %v", err)
	}
	f.mustWrite(alice, "S/b.sas", "b\n")
	if c, _ := s.Changeset(2); c.Version != changesetHashVersion {
		t.Fatalf("a new changeset is version %d", c.Version)
	}
	f.verifyClean()
}

// A file renamed into a restricted area is, to someone who cannot see it
// there, deleted: the revision's diff still shows them that.
func TestMoveIntoRestrictedArea(t *testing.T) {
	f := setup(t)
	const old, nu = "CPD1/ST01/CSR/t_eff.sas", "CPD1/ST01/UNBLINDED/t_eff.sas"
	f.mustWrite(f.alice, old, "proc means;\nrun;\n")
	f.mustWrite(f.alice, "CPD1/ST01/UNBLINDED/x.sas", "x\n")
	if err := f.s.CreateArea(f.admin, Area{Path: "CPD1/ST01/UNBLINDED", Kind: "effort", Title: "Unblinded"}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetAreaAccess(f.admin, "CPD1/ST01/UNBLINDED", true, []string{"alice"}); err != nil {
		t.Fatal(err)
	}
	f.lock(f.alice, old)
	res, err := f.move(f.alice, old, nu, "proc means;\nrun;\n")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := f.s.Access(f.bob)
	ds, err := f.s.ChangesetDiff(res.Changeset.Rev, b)
	if err != nil {
		t.Fatal(err)
	}
	var seen bool
	for _, d := range ds {
		if d.Path == old && d.Action == "D" && d.Removed == 2 {
			seen = true
		}
	}
	if !seen {
		t.Fatalf("the delete is hidden from a reader of the old path: %+v", ds)
	}
}

// A rename cannot carry content past the line-ending policy, or install a
// policy file the server cannot read.
func TestMoveIsCheckedAgainstPolicy(t *testing.T) {
	f := setup(t)
	f.mustWrite(f.alice, core.AttributesFile, "*.sas text\n*.dat -text\n")
	f.mustWrite(f.alice, "S/raw.dat", "a\r\nb\r\n")
	f.mustWrite(f.alice, "S/notes.dat", "* text=maybe\n")
	f.lock(f.alice, "S/raw.dat", "S/notes.dat", core.AttributesFile)
	if _, err := f.move(f.alice, "S/raw.dat", "S/raw.sas", "a\r\nb\r\n"); code(err) != "bad_request" || !strings.Contains(err.Error(), "CRLF") {
		t.Fatalf("a rename stored CRLF under a text path: %v", err)
	}
	if _, err := f.move(f.alice, "S/raw.dat", "S/raw2.dat", "a\r\nb\r\n"); err != nil {
		t.Fatalf("a rename the policy does not touch: %v", err)
	}
	e, _ := f.s.Stat(core.AttributesFile, 0)
	if _, err := f.s.Commit(f.alice, CommitRequest{Message: "swap policy", Changes: []ChangeRequest{
		{Path: core.AttributesFile, Op: "delete", BaseRev: f.head(), BaseBlob: e.Blob}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.move(f.alice, "S/notes.dat", core.AttributesFile, "* text=maybe\n"); code(err) != "bad_request" {
		t.Fatalf("a rename installed an unreadable policy: %v", err)
	}
}

// A program renamed onto a path where another program was validated and
// deleted does not inherit that program's baseline: its own authors still
// cannot QC it.
func TestMoveOntoRetiredProgramPath(t *testing.T) {
	f := setup(t)
	const x, y = "S/adam/adsl.sas", "S/adam/adsl_new.sas"
	f.mustWrite(f.alice, y, "new program\n") // before the other program's validation
	f.mustWrite(f.carol, x, "old program\n")
	rv, err := f.s.RequestQC(f.carol, x, "bob", cred(f.carol), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.approve(f.bob, rv.ID, ""); err != nil {
		t.Fatal(err)
	}
	f.lock(f.carol, x)
	if _, err := f.s.Commit(f.carol, CommitRequest{Message: "drop", ReleaseLocks: true, Changes: []ChangeRequest{
		{Path: x, Op: "delete", BaseRev: f.head(), BaseBlob: f.put(f.carol, "old program\n")}}}); err != nil {
		t.Fatal(err)
	}
	f.lock(f.carol, y)
	if _, err := f.move(f.carol, y, x, "new program\n"); err != nil {
		t.Fatal(err)
	}
	if p, _ := f.s.Program(x); p.ValidatedRev != 0 || p.State != StateDevelopment {
		t.Fatalf("the renamed program inherited a baseline: %+v", p)
	}
	if _, err := f.s.RequestQC(f.carol, x, "alice", cred(f.carol), "", ""); code(err) != "forbidden" {
		t.Fatalf("the program's author may QC it: %v", err)
	}
}

// A file renamed away and back has one history, each revision once.
func TestMoveThereAndBack(t *testing.T) {
	f := setup(t)
	f.mustWrite(f.alice, "S/a.sas", "1\n")
	f.lock(f.alice, "S/a.sas")
	if _, err := f.move(f.alice, "S/a.sas", "S/b.sas", "1\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.move(f.alice, "S/b.sas", "S/a.sas", "1\n2\n"); err != nil {
		t.Fatal(err)
	}
	hist, _ := f.s.History("S/a.sas", 0, nil)
	var got []string
	for _, v := range hist {
		got = append(got, v.Path+"@"+v.Action)
	}
	if strings.Join(got, " ") != "S/a.sas@A S/b.sas@A S/a.sas@A" {
		t.Fatalf("history %v", got)
	}
	log, _ := f.s.Log("S/a.sas", 10, 0, nil)
	if len(log) != 3 || log[1].Changes[0].From != "S/a.sas" || log[1].Changes[0].Path != "S/b.sas" {
		t.Fatalf("log %+v", log)
	}
	if bl, _ := f.s.Blame("S/a.sas", 0, nil); len(bl) != 2 || bl[0].Rev != 1 || bl[1].Rev != 3 {
		t.Fatalf("blame %+v", bl)
	}
}

// The retired program's approved dependency pins and QC partner are not the
// renamed-in program's either.
func TestMoveOntoRetiredProgramPathDropsItsLinks(t *testing.T) {
	f := setup(t)
	const x, y, macro, qc = "S/adam/adsl.sas", "S/adam/adsl_new.sas", "S/macros/m.sas", "S/qc/qc_adsl.sas"
	f.mustWrite(f.alice, macro, "%macro m; %mend;\n") // alice wrote the macro
	f.mustWrite(f.bob, y, "new program\n")
	f.mustWrite(f.carol, x, "old program\n")
	f.mustWrite(f.bob, qc, "proc compare; run;\n")
	if _, err := f.s.SetProgramLinks(f.carol, x, ptr(qc), []string{macro}); err != nil {
		t.Fatal(err)
	}
	rv, err := f.s.RequestQC(f.carol, x, "bob", cred(f.carol), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.approve(f.bob, rv.ID, ""); err != nil { // pins the macro at its only revision
		t.Fatal(err)
	}
	f.lock(f.carol, x, y)
	e, _ := f.s.Stat(x, 0)
	if _, err := f.s.Commit(f.carol, CommitRequest{Message: "drop", Changes: []ChangeRequest{
		{Path: x, Op: "delete", BaseRev: f.head(), BaseBlob: e.Blob}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.move(f.carol, y, x, "new program\n"); err != nil {
		t.Fatal(err)
	}
	if p, _ := f.s.Program(qc); p.Role != "production" {
		t.Fatalf("the old program's QC partner is still in the %s role", p.Role)
	}
	// The macro is declared again: its author has never been cleared for
	// this program, whatever the retired program's approval pinned.
	if _, err := f.s.SetProgramLinks(f.carol, x, nil, []string{macro}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.RequestQC(f.carol, x, "alice", cred(f.carol), "", ""); code(err) != "forbidden" {
		t.Fatalf("the macro's author may QC a program never validated with it: %v", err)
	}
}

// drop deletes path as u, who holds its lock.
func (f *fixture) drop(u *User, path string) {
	f.t.Helper()
	e, err := f.s.Stat(path, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.s.Commit(u, CommitRequest{Message: "drop " + path, Changes: []ChangeRequest{
		{Path: path, Op: "delete", BaseRev: f.head(), BaseBlob: e.Blob}}}); err != nil {
		f.t.Fatalf("delete %s as %s: %v", path, u.Username, err)
	}
}

// A file added where a validated program was deleted is a new program, as
// one renamed there is: in development, without the old program's QC
// program, dependencies or approval.
func TestReAddedProgramIsANewProgram(t *testing.T) {
	f := setup(t)
	const x, macro, qc = "S/adam/adsl.sas", "S/macros/m.sas", "S/qc/qc_adsl.sas"
	f.mustWrite(f.alice, macro, "%macro m; %mend;\n") // alice wrote the macro
	f.mustWrite(f.carol, x, "old program\n")
	f.mustWrite(f.bob, qc, "proc compare; run;\n")
	if _, err := f.s.SetProgramLinks(f.carol, x, ptr(qc), []string{macro}); err != nil {
		t.Fatal(err)
	}
	rv, err := f.s.RequestQC(f.carol, x, "bob", cred(f.carol), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.approve(f.bob, rv.ID, ""); err != nil { // pins the macro at its only revision
		t.Fatal(err)
	}
	f.lock(f.bob, x)
	f.drop(f.bob, x)
	f.unlock(f.bob, x)
	f.mustWrite(f.bob, x, "new program\n")

	p, err := f.s.Program(x)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != StateDevelopment || p.StateRev != f.head() || p.ValidatedRev != 0 || p.QCPath != "" || len(p.Deps) != 0 {
		t.Fatalf("the new program has the old one's record: %+v", p)
	}
	rows, err := f.s.Tracker(x)
	if err != nil || len(rows) != 1 {
		t.Fatalf("tracker: %d rows, %v", len(rows), err)
	}
	if r := rows[0]; r.LastReview != "" || r.LastReviewBy != "" || r.LastReviewer != "" || r.ValidatedAt != "" {
		t.Fatalf("the tracker shows the old program's review for the new one: %+v", r)
	}
	if q, _ := f.s.Program(qc); q.Role != "production" {
		t.Fatalf("the old program's QC partner is still in the %s role", q.Role)
	}
	// Whoever wrote the deleted program stays an author at this path, as
	// for a path that was never validated: deleting a program and adding
	// it again does not make its author independent of it.
	if _, err := f.s.RequestQC(f.bob, x, "carol", cred(f.bob), "", ""); code(err) != "forbidden" {
		t.Fatalf("the deleted program's author may QC what was added in its place: %v", err)
	}
	// The macro is declared again: its author has never been cleared for
	// this program, whatever the deleted program's approval pinned.
	if _, err := f.s.SetProgramLinks(f.bob, x, nil, []string{macro}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.RequestQC(f.bob, x, "alice", cred(f.bob), "", ""); code(err) != "forbidden" {
		t.Fatalf("the macro's author may QC a program never validated with it: %v", err)
	}
}

// The history and the log of a deleted file follow it back through a rename,
// as they do while it exists: its last life ends with the deletion.
func TestHistoryOfADeletedFileFollowsItsRename(t *testing.T) {
	f := setup(t)
	const old, nu = "S/adam/adsl.sas", "S/adam/adsl_main.sas"
	f.mustWrite(f.alice, old, "data adsl;\nrun;\n")
	f.lock(f.alice, old)
	if _, err := f.move(f.alice, old, nu, "data adsl;\n  set dm;\nrun;\n"); err != nil {
		t.Fatal(err)
	}
	f.drop(f.alice, nu)

	var got []string
	hist, err := f.s.History(nu, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range hist {
		got = append(got, fmt.Sprintf("r%d %s %s", v.Rev, v.Action, v.Path))
	}
	if want := "r1 A " + old + ", r2 A " + nu + ", r3 D " + nu; strings.Join(got, ", ") != want {
		t.Fatalf("history %v\nwant    %s", got, want)
	}
	got = nil
	cs, err := f.s.Log(nu, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		got = append(got, fmt.Sprintf("r%d", c.Rev))
	}
	if strings.Join(got, " ") != "r3 r2 r1" {
		t.Fatalf("log %v, want r3 r2 r1", got)
	}

	// A directory that stands where the file was is listed as a directory.
	f.mustWrite(f.alice, nu+"/notes.txt", "kept\n")
	cs, err = f.s.Log(nu, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 3 || cs[0].Rev != 4 || cs[2].Rev != 2 {
		t.Fatalf("log of the directory: %d changesets, want r4 r3 r2", len(cs))
	}
}

// A file that was binary and is text now is attributed from its first text
// version; blame refuses only a version that is binary itself.
func TestBlameStartsWhereAFileBecameText(t *testing.T) {
	f := setup(t)
	const p = "S/adam/spec.txt"
	f.mustWrite(f.alice, p, "one\n")
	f.lock(f.alice, p)
	f.mustWrite(f.alice, p, "PK\x03\x04\x00\x00")
	f.mustWrite(f.alice, p, "one\ntwo\n")
	f.unlock(f.alice, p)
	f.lock(f.bob, p)
	f.mustWrite(f.bob, p, "one\ntwo\nthree\n")

	for range 2 { // the second time from the cache
		bl, err := f.s.Blame(p, 0, nil)
		if err != nil {
			t.Fatalf("blame of a file that was binary once: %v", err)
		}
		if len(bl) != 3 || bl[0].Rev != 3 || bl[1].Rev != 3 || bl[2].Rev != 4 || bl[2].Author != "bob" {
			t.Fatalf("blame %+v", bl)
		}
	}
	if _, err := f.s.Blame(p, 2, nil); code(err) != "bad_request" {
		t.Fatalf("blame of the binary version: %v", err)
	}
}
