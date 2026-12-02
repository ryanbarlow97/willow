package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ryanbarlow97/willow/core"
)

const pw = "correct horse battery"

type fixture struct {
	t                             *testing.T
	s                             *Store
	admin, alice, bob, carol, vic *User
}

// webTTL is the life of the sessions these tests issue.
const webTTL = 12 * time.Hour

func (f *fixture) actions(target string) []string {
	evs, _ := f.s.Audit(AuditQuery{Target: target, Limit: 100})
	var out []string
	for i := len(evs) - 1; i >= 0; i-- {
		out = append(out, evs[i].Action)
	}
	return out
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func setup(t *testing.T) *fixture {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	f := &fixture{t: t, s: s}
	mk := func(name, role string) *User {
		u, err := s.CreateUser(nil, name, strings.ToUpper(name[:1])+name[1:]+" Example", name+"@example.org", pw, role)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	f.admin, f.alice, f.bob, f.carol, f.vic = mk("admin", RoleAdmin), mk("alice", RoleProgrammer), mk("bob", RoleProgrammer), mk("carol", RoleProgrammer), mk("vic", RoleViewer)
	return f
}

func (f *fixture) put(u *User, content string) string {
	h, err := f.s.PutContent(u, []byte(content))
	if err != nil {
		f.t.Fatal(err)
	}
	return h
}

func (f *fixture) head() int64 { h, _ := f.s.Head(); return h }

// write commits content to path as u, choosing add or modify from server state.
func (f *fixture) write(u *User, path, content string) (*CommitResult, error) {
	ch := ChangeRequest{Path: path, Blob: f.put(u, content), BaseRev: f.head(), Op: "add"}
	if e, err := f.s.Stat(path, 0); err == nil {
		ch.Op, ch.BaseBlob = "modify", e.Blob
	}
	return f.s.Commit(u, CommitRequest{Message: "edit " + path, Changes: []ChangeRequest{ch}})
}

func (f *fixture) mustWrite(u *User, path, content string) *CommitResult {
	f.t.Helper()
	res, err := f.write(u, path, content)
	if err != nil {
		f.t.Fatalf("write %s as %s: %v", path, u.Username, err)
	}
	return res
}

func (f *fixture) lock(u *User, paths ...string) {
	f.t.Helper()
	if _, err := f.s.AcquireLocks(u, LockRequest{Paths: paths, Head: true}); err != nil {
		f.t.Fatalf("lock %v as %s: %v", paths, u.Username, err)
	}
}

func (f *fixture) unlock(u *User, paths ...string) {
	f.t.Helper()
	if err := f.s.ReleaseLocks(u, LockRequest{Paths: paths}); err != nil {
		f.t.Fatal(err)
	}
}

// approve signs review id as u with the scope u is currently shown.
func (f *fixture) approve(u *User, id int64, comment string) (*Review, error) {
	_, h, err := f.s.ApprovalScope(id)
	if err != nil {
		return nil, err
	}
	return f.s.ApproveQC(u, id, cred(u), comment, h)
}

func cred(u *User) SigningCredentials { return SigningCredentials{Username: u.Username, Password: pw} }

func code(err error) string {
	var we *core.Error
	if errors.As(err, &we) {
		return we.Code
	}
	return ""
}

func (f *fixture) verifyClean() {
	f.t.Helper()
	rep, err := f.s.Verify(nil)
	if err != nil {
		f.t.Fatal(err)
	}
	if len(rep.Problems) > 0 {
		f.t.Fatalf("verify problems: %v", rep.Problems)
	}
}

func TestCommitLockingAndConcurrency(t *testing.T) {
	f := setup(t)
	const p = "CPD1/ST01/CSR/adam/adsl.sas"
	res := f.mustWrite(f.alice, p, "data adsl; run;\n")
	if res.Changeset.Rev != 1 || res.Changeset.Changes[0].Action != "A" {
		t.Fatalf("unexpected first changeset %+v", res.Changeset)
	}
	// modifying requires the lock
	if _, err := f.write(f.alice, p, "v2\n"); code(err) != "locked" {
		t.Fatalf("expected lock requirement, got %v", err)
	}
	f.lock(f.alice, p)
	f.mustWrite(f.alice, p, "v2\n")
	// bob cannot lock or change it while alice holds the lock
	if _, err := f.s.AcquireLocks(f.bob, LockRequest{Paths: []string{p}, Head: true}); code(err) != "locked" {
		t.Fatalf("expected lock conflict, got %v", err)
	}
	// a stale copy cannot be locked or committed
	f.unlock(f.alice, p)
	stale := core.HashBytes([]byte("data adsl; run;\n"))
	if _, err := f.s.AcquireLocks(f.bob, LockRequest{Paths: []string{p}, Bases: map[string]string{p: stale}}); code(err) != "out_of_date" {
		t.Fatalf("expected out_of_date lock, got %v", err)
	}
	f.lock(f.bob, p)
	_, err := f.s.Commit(f.bob, CommitRequest{Message: "stale", Changes: []ChangeRequest{{Path: p, Op: "modify", Blob: f.put(f.bob, "v3\n"), BaseRev: 1, BaseBlob: stale}}})
	if code(err) != "out_of_date" {
		t.Fatalf("expected out_of_date commit, got %v", err)
	}
	// future base and missing message are rejected
	if _, err := f.s.Commit(f.bob, CommitRequest{Message: "x", Changes: []ChangeRequest{{Path: p, Op: "modify", Blob: f.put(f.bob, "v3\n"), BaseRev: 99}}}); code(err) != "bad_request" {
		t.Fatalf("expected future base rejection, got %v", err)
	}
	if _, err := f.s.Commit(f.bob, CommitRequest{Message: " ", Changes: []ChangeRequest{{Path: p}}}); code(err) != "bad_request" {
		t.Fatalf("expected empty message rejection, got %v", err)
	}
	// viewers are read only
	if _, err := f.s.Commit(f.vic, CommitRequest{Message: "x", Changes: []ChangeRequest{{Path: "CPD1/x.sas", Op: "add", Blob: f.put(f.alice, "x")}}}); code(err) != "forbidden" {
		t.Fatalf("expected viewer rejection, got %v", err)
	}
	f.verifyClean()
}

func TestPortableNamespace(t *testing.T) {
	f := setup(t)
	f.mustWrite(f.alice, "S/adam/adsl.sas", "x\n")
	for _, bad := range []string{"S/adam/ADSL.sas", "S/ADAM/other.sas", "S/adam/adsl.sas/x.sas", "S/adam"} {
		if _, err := f.write(f.alice, bad, "y\n"); err == nil {
			t.Errorf("commit of colliding path %s accepted", bad)
		}
	}
	f.mustWrite(f.alice, "S/adam/adae.sas", "ok\n")
}

func TestQCLifecycleDoubleProgramming(t *testing.T) {
	f := setup(t)
	const prod, qc, macro = "S/adam/adsl.sas", "S/qc/qc_adsl.sas", "S/macros/derive.sas"
	f.mustWrite(f.alice, prod, "%include derive;\ndata adsl; run;\n")
	f.mustWrite(f.alice, macro, "%macro derive; %mend;\n")
	f.mustWrite(f.bob, qc, "proc compare; run;\n")
	if _, err := f.s.SetProgramLinks(f.alice, prod, ptr(qc), []string{macro}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.RequestQC(f.alice, prod, "alice", cred(f.alice), "", ""); code(err) != "forbidden" {
		t.Fatalf("self QC allowed: %v", err)
	}
	if _, err := f.s.RequestQC(f.alice, prod, "bob", SigningCredentials{"alice", "wrong"}, "", ""); code(err) != "unauthorized" {
		t.Fatalf("bad password accepted: %v", err)
	}
	if _, err := f.s.RequestQC(f.alice, prod, "bob", SigningCredentials{"bob", pw}, "", ""); code(err) != "unauthorized" {
		t.Fatalf("signing as another user accepted: %v", err)
	}
	rv, err := f.s.RequestQC(f.alice, prod, "bob", cred(f.alice), "", "")
	if err != nil {
		t.Fatal(err)
	}
	// the QC programmer iterating on the QC program does not disturb the open review
	f.lock(f.bob, qc)
	f.mustWrite(f.bob, qc, "proc compare base=adsl compare=qc_adsl; run;\n")
	if p, _ := f.s.Program(prod); p.State != StateInQC {
		t.Fatalf("QC program edit changed state to %s", p.State)
	}
	if _, err := f.approve(f.alice, rv.ID, ""); code(err) != "forbidden" {
		t.Fatalf("non-reviewer approval allowed: %v", err)
	}
	rv, err = f.approve(f.bob, rv.ID, "matches")
	if err != nil {
		t.Fatal(err)
	}
	if rv.Scope.QC == nil || rv.Scope.QC.Rev != f.head() || len(rv.Scope.Deps) != 1 {
		t.Fatalf("approval scope not pinned: %+v", rv.Scope)
	}
	if p, _ := f.s.Program(prod); p.State != StateValidated {
		t.Fatalf("expected validated, got %s", p.State)
	}
	f.verifyClean()

	// a change to a declared dependency revokes validation
	f.lock(f.alice, macro)
	res := f.mustWrite(f.alice, macro, "%macro derive; /* v2 */ %mend;\n")
	if len(res.Invalidated) != 1 || res.Invalidated[0] != prod {
		t.Fatalf("dependency change did not invalidate: %+v", res.Invalidated)
	}
	// bob now edits production; bob may not QC, and his QC program is no longer independent
	f.lock(f.bob, prod)
	f.mustWrite(f.bob, prod, "%include derive;\ndata adsl; set dm; run;\n")
	if _, err := f.s.RequestQC(f.alice, prod, "bob", cred(f.alice), "", ""); code(err) != "forbidden" {
		t.Fatalf("author allowed as reviewer: %v", err)
	}
	rv2, err := f.s.RequestQC(f.bob, prod, "carol", cred(f.bob), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.approve(f.carol, rv2.ID, ""); code(err) != "forbidden" {
		t.Fatalf("non-independent double programming approved: %v", err)
	}
	// delta QC shows the program since its last validation plus the changed macro
	d, err := f.s.ReviewDiff(rv2.ID)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, x := range d {
		paths = append(paths, x.Path)
	}
	if strings.Join(paths, ",") != prod+","+macro {
		t.Fatalf("delta diff covered %v", paths)
	}
	f.verifyClean()
}

func TestVerifyDetectsTampering(t *testing.T) {
	f := setup(t)
	const prod = "S/t_ae.sas"
	f.mustWrite(f.alice, prod, "proc report; run;\n")
	rv, _ := f.s.RequestQC(f.alice, prod, "bob", cred(f.alice), "", "")
	if _, err := f.approve(f.bob, rv.ID, ""); err != nil {
		t.Fatal(err)
	}
	f.verifyClean()
	anchor, _ := f.s.Verify(nil)

	f.s.db.Exec("UPDATE changesets SET message = 'rewritten' WHERE rev = 1")
	f.s.db.Exec("DELETE FROM signatures WHERE meaning = ?", MeaningApproved)
	f.s.db.Exec("UPDATE audit SET target = 'x' WHERE seq = 3")
	rep, err := f.s.Verify([]Anchor{anchor.Head})
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(rep.Problems, "\n")
	for _, want := range []string{"r1 content does not match", "missing from the signature table", "audit event 3", "without a matching approval signature"} {
		if !strings.Contains(all, want) {
			t.Errorf("verify did not report %q; got:\n%s", want, all)
		}
	}
}

func TestProvenanceStatus(t *testing.T) {
	f := setup(t)
	const adsl, tae = "S/adam/adsl.sas", "S/tlf/t_ae.sas"
	f.mustWrite(f.alice, adsl, "data adsl; run;\n")
	f.mustWrite(f.alice, tae, "proc report; run;\n")
	pin := func(p string) Pin { e, _ := f.s.Stat(p, 0); return Pin{e.Path, f.head(), e.Blob} }
	adslOut := core.HashBytes([]byte("adsl dataset v1"))
	if _, err := f.s.RecordOutput(f.alice, RecordOutputRequest{Path: "S/data/adsl.xpt", Hash: adslOut, Program: pin(adsl)}); err != nil {
		t.Fatal(err)
	}
	o, err := f.s.RecordOutput(f.alice, RecordOutputRequest{Path: "S/out/t_ae.rtf", Hash: core.HashBytes([]byte("rtf")), Program: pin(tae),
		Inputs: []OutputInput{{Name: "adsl", Hash: adslOut}}})
	if err != nil {
		t.Fatal(err)
	}
	if o.Status != OutputUnvalidated {
		t.Fatalf("expected unvalidated, got %s", o.Status)
	}
	// the run that made the dataset the table read
	if up, err := f.s.OutputBefore(adslOut, o.ID); err != nil || up == nil || up.Path != "S/data/adsl.xpt" {
		t.Fatalf("the run that made the input: %+v, %v", up, err)
	}
	if up, err := f.s.OutputBefore(core.HashBytes([]byte("rtf")), o.ID); err != nil || up != nil {
		t.Fatalf("an output made nothing before itself: %+v, %v", up, err)
	}
	// a run attributed to content that was never committed is refused
	bad := pin(tae)
	bad.Blob = core.HashBytes([]byte("dirty"))
	if _, err := f.s.RecordOutput(f.alice, RecordOutputRequest{Path: "S/out/x.rtf", Hash: adslOut, Program: bad}); err == nil {
		t.Fatal("dirty run accepted")
	}
	// regenerating ADSL makes the table stale
	if _, err := f.s.RecordOutput(f.alice, RecordOutputRequest{Path: "S/data/adsl.xpt", Hash: core.HashBytes([]byte("adsl v2")), Program: pin(adsl)}); err != nil {
		t.Fatal(err)
	}
	o, _ = f.s.Output(o.ID)
	if o.Status != OutputStale || !strings.Contains(o.StatusReason, "made again after this run") {
		t.Fatalf("expected stale via upstream, got %s (%s)", o.Status, o.StatusReason)
	}
}

func TestBlame(t *testing.T) {
	f := setup(t)
	const p = "S/a.R"
	f.mustWrite(f.alice, p, "a\nb\nc\n")
	f.lock(f.alice, p)
	f.mustWrite(f.alice, p, "a\nB\nc\nd\n")
	f.unlock(f.alice, p)
	f.lock(f.bob, p)
	f.mustWrite(f.bob, p, "a\nB\nc\nd\ne\n")
	bl, err := f.s.Blame(p, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []int64{1, 2, 1, 2, 3}
	for i, l := range bl {
		if l.Rev != want[i] {
			t.Fatalf("line %d attributed to r%d, want r%d", i+1, l.Rev, want[i])
		}
	}
	if bl[4].Author != "bob" {
		t.Fatalf("author %s", bl[4].Author)
	}
}

func TestRestrictedAreas(t *testing.T) {
	f := setup(t)
	f.mustWrite(f.alice, "CPD1/ST01/UNBLINDED/t_eff.sas", "x\n")
	if err := f.s.CreateArea(f.admin, Area{Path: "CPD1/ST01/UNBLINDED", Kind: "effort", Title: "Unblinded"}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetAreaAccess(f.admin, "CPD1/ST01/UNBLINDED", true, []string{"alice"}); err != nil {
		t.Fatal(err)
	}
	a, _ := f.s.Access(f.alice)
	b, _ := f.s.Access(f.bob)
	if !a.Can("CPD1/ST01/UNBLINDED/t_eff.sas") || b.Can("CPD1/ST01/UNBLINDED/t_eff.sas") || !b.Can("CPD1/ST01/CSR/x.sas") {
		t.Fatal("restricted area access wrong")
	}
	e, _ := f.s.Stat("CPD1/ST01/UNBLINDED/t_eff.sas", 0)
	if f.s.CanReadBlob(b, e.Blob) {
		t.Fatal("non-member can read restricted content by hash")
	}
}

func ptr(s string) *string { return &s }

// Round-2 review regressions.

func TestSystemCanAdministerOffline(t *testing.T) { // Fable F1
	f := setup(t)
	if err := f.s.CreateArea(System, Area{Path: "S", Kind: "study", Title: "S", Restricted: true}); err != nil {
		t.Fatal(err)
	}
	if as, _ := f.s.Areas(); len(as) != 1 || !as[0].Restricted { // Sol S33
		t.Fatalf("restricted flag not stored: %+v", as)
	}
	if err := f.s.SetAreaAccess(System, "S", true, []string{"alice"}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetUserActive(System, "vic", false); err != nil {
		t.Fatal(err)
	}
}

func TestIntraCommitCollisions(t *testing.T) { // Sol S5, Fable F9, Neon S7
	f := setup(t)
	mk := func(paths ...string) error {
		var chs []ChangeRequest
		for _, p := range paths {
			chs = append(chs, ChangeRequest{Path: p, Op: "add", Blob: f.put(f.alice, p)})
		}
		_, err := f.s.Commit(f.alice, CommitRequest{Message: "x", Changes: chs})
		return err
	}
	for _, pair := range [][]string{{"S/t1.sas", "S/T1.sas"}, {"S/notes", "S/notes/a.txt"}, {"S/adam/a.sas", "S/ADAM/b.sas"}} {
		if err := mk(pair...); err == nil {
			t.Errorf("one commit accepted colliding adds %v", pair)
		}
	}
	if err := mk("S/a.sas", "S/b.sas"); err != nil {
		t.Fatal(err)
	}
}

func TestKnowingAHashIsNotEnough(t *testing.T) { // Sol S20, Fable F10
	f := setup(t)
	f.mustWrite(f.alice, "DMC/secret.sas", "unblinded\n")
	f.s.CreateArea(f.admin, Area{Path: "DMC", Kind: "effort", Title: "DMC"})
	f.s.SetAreaAccess(f.admin, "DMC", true, []string{"alice"})
	e, _ := f.s.Stat("DMC/secret.sas", 0)
	_, err := f.s.Commit(f.bob, CommitRequest{Message: "steal", Changes: []ChangeRequest{{Path: "S/copy.sas", Op: "add", Blob: e.Blob}}})
	if err == nil {
		t.Fatal("bob attached restricted content by hash")
	}
	if m := f.s.MissingBlobs(f.bob, []string{e.Blob}); len(m) != 1 {
		t.Fatal("missing-object answer revealed that restricted content exists")
	}
	if err := f.s.PutBlob(f.vic, core.HashBytes([]byte("x")), []byte("x")); code(err) != "forbidden" {
		t.Fatalf("viewer uploaded content: %v", err)
	}
}

func TestDependencyBaselineAndRequesterAuthorship(t *testing.T) { // Sol S8, Fable F3, Neon S2, Sol S28
	f := setup(t)
	f.mustWrite(f.alice, "S/m.sas", "%macro m; %mend;\n") // alice's macro, r1
	f.mustWrite(f.bob, "S/t1.sas", "%m;\n")               // bob's program, r2
	rv, _ := f.s.RequestQC(f.bob, "S/t1.sas", "carol", cred(f.bob), "", "")
	if _, err := f.approve(f.carol, rv.ID, ""); err != nil {
		t.Fatal(err)
	}
	// declaring alice's existing macro brings its whole history into scope
	if _, err := f.s.SetProgramLinks(f.bob, "S/t1.sas", nil, []string{"S/m.sas"}); err != nil {
		t.Fatal(err)
	}
	f.lock(f.bob, "S/t1.sas")
	f.mustWrite(f.bob, "S/t1.sas", "%m;\n/* v2 */\n")
	if _, err := f.s.RequestQC(f.bob, "S/t1.sas", "alice", cred(f.bob), "", ""); code(err) != "forbidden" {
		t.Fatalf("macro author accepted as independent reviewer: %v", err)
	}
	// carol authored nothing in scope, so she cannot sign as author
	if _, err := f.s.RequestQC(f.carol, "S/t1.sas", "alice", cred(f.carol), "", ""); code(err) != "forbidden" {
		t.Fatalf("non-author signed the author declaration: %v", err)
	}
	// a viewer cannot be assigned as reviewer
	if _, err := f.s.RequestQC(f.bob, "S/t1.sas", "vic", cred(f.bob), "", ""); err == nil {
		t.Fatal("viewer assigned as reviewer")
	}
}

func TestApprovalSignsWhatTheReviewerSaw(t *testing.T) { // Sol S17
	f := setup(t)
	f.mustWrite(f.alice, "S/p.sas", "x\n")
	f.mustWrite(f.bob, "S/qc_p.sas", "qc v1\n")
	f.s.SetProgramLinks(f.alice, "S/p.sas", ptr("S/qc_p.sas"), nil)
	rv, _ := f.s.RequestQC(f.alice, "S/p.sas", "bob", cred(f.alice), "", "")
	_, seen, _ := f.s.ApprovalScope(rv.ID)
	f.lock(f.bob, "S/qc_p.sas")
	f.mustWrite(f.bob, "S/qc_p.sas", "qc v2\n")
	if _, err := f.s.ApproveQC(f.bob, rv.ID, cred(f.bob), "", seen); code(err) != "invalid_state" {
		t.Fatalf("approval signed a QC version the reviewer had not seen: %v", err)
	}
	if _, err := f.approve(f.bob, rv.ID, ""); err != nil {
		t.Fatal(err)
	}
	f.verifyClean()
}

func TestClearingDependenciesAndNoOpLinks(t *testing.T) { // Sol S27, Fable F8, Neon S17
	f := setup(t)
	f.mustWrite(f.alice, "S/m.sas", "m\n")
	f.mustWrite(f.alice, "S/p.sas", "p\n")
	f.s.SetProgramLinks(f.alice, "S/p.sas", nil, []string{"S/m.sas"})
	rv, _ := f.s.RequestQC(f.alice, "S/p.sas", "bob", cred(f.alice), "", "")
	f.approve(f.bob, rv.ID, "")
	if _, err := f.s.SetProgramLinks(f.alice, "S/p.sas", nil, []string{"S/m.sas"}); err != nil {
		t.Fatal(err)
	}
	if p, _ := f.s.Program("S/p.sas"); p.State != StateValidated {
		t.Fatal("an unchanged link revoked validation")
	}
	p, err := f.s.SetProgramLinks(f.alice, "S/p.sas", nil, []string{})
	if err != nil || len(p.Deps) != 0 || p.State != StateDevelopment {
		t.Fatalf("clearing dependencies: %+v %v", p, err)
	}
}

func TestVerifyChecksFullValidatedScope(t *testing.T) { // Sol S24, Fable F4, Neon S3
	f := setup(t)
	f.mustWrite(f.alice, "S/m.sas", "m\n")
	f.mustWrite(f.alice, "S/p.sas", "p\n")
	f.s.SetProgramLinks(f.alice, "S/p.sas", nil, []string{"S/m.sas"})
	rv, _ := f.s.RequestQC(f.alice, "S/p.sas", "bob", cred(f.alice), "", "")
	f.approve(f.bob, rv.ID, "")
	f.lock(f.alice, "S/m.sas")
	f.mustWrite(f.alice, "S/m.sas", "m2\n") // invalidates p
	f.s.db.Exec("UPDATE programs SET state = 'validated' WHERE path = 'S/p.sas'")
	rep, _ := f.s.Verify(nil)
	if !strings.Contains(strings.Join(rep.Problems, "\n"), "not what review") {
		t.Fatalf("state flip after a dependency change not detected: %v", rep.Problems)
	}
}

func TestOutputRecordsAreAudited(t *testing.T) { // Sol S25
	f := setup(t)
	f.mustWrite(f.alice, "S/p.sas", "p\n")
	e, _ := f.s.Stat("S/p.sas", 0)
	f.s.RecordOutput(f.alice, RecordOutputRequest{Path: "S/o.xpt", Hash: core.HashBytes([]byte("o")), Program: Pin{e.Path, e.Rev, e.Blob},
		Inputs: []OutputInput{{Name: "dm", Hash: core.HashBytes([]byte("dm"))}}})
	f.verifyClean()
	f.s.db.Exec(`UPDATE outputs SET inputs = '[]'`)
	rep, _ := f.s.Verify(nil)
	if !strings.Contains(strings.Join(rep.Problems, "\n"), "does not match the audit trail") {
		t.Fatalf("altered output record not detected: %v", rep.Problems)
	}
}

func TestAuditVisibility(t *testing.T) { // Sol S19, Fable F2, Neon S15
	f := setup(t)
	f.mustWrite(f.alice, "S/DMC/t.sas", "x\n")
	f.s.CreateArea(f.admin, Area{Path: "S/DMC", Kind: "effort", Title: "DMC"})
	f.s.SetAreaAccess(f.admin, "S/DMC", true, []string{"alice"})
	f.lock(f.alice, "S/DMC/t.sas")
	evs, _ := f.s.Audit(AuditQuery{Target: "S"})
	b, _ := f.s.Access(f.bob)
	for _, e := range VisibleAudit(b, evs) {
		if strings.Contains(e.Target, "DMC") || e.Action == "commit" || e.Action == "area.access" {
			t.Fatalf("bob sees %s %s", e.Action, e.Target)
		}
	}
	if b.Can("s/dmc/t.sas") { // Neon S21: case-insensitive
		t.Fatal("letter case bypasses a restricted area")
	}
}

func TestLoginThrottle(t *testing.T) { // Fable F16
	f := setup(t)
	for i := 0; i < MaxFailures; i++ {
		f.s.Authenticate("alice", "wrong", "192.0.2.1")
	}
	if _, err := f.s.Authenticate("alice", pw, "192.0.2.1"); err == nil {
		t.Fatal("login allowed after repeated failures")
	}
}

// Round-3 review regressions.

func TestRevalidationAfterQCOnlyChange(t *testing.T) { // Sol S38, Fable F19, Neon S33
	f := setup(t)
	f.mustWrite(f.alice, "S/p.sas", "p\n")
	f.mustWrite(f.bob, "S/qc_p.sas", "qc v1\n")
	f.s.SetProgramLinks(f.alice, "S/p.sas", ptr("S/qc_p.sas"), nil)
	rv, _ := f.s.RequestQC(f.alice, "S/p.sas", "bob", cred(f.alice), "", "")
	if _, err := f.approve(f.bob, rv.ID, ""); err != nil {
		t.Fatal(err)
	}
	f.lock(f.bob, "S/qc_p.sas")
	f.mustWrite(f.bob, "S/qc_p.sas", "qc v2\n") // revokes validation, no production change
	rv2, err := f.s.RequestQC(f.alice, "S/p.sas", "bob", cred(f.alice), "", "")
	if err != nil {
		t.Fatalf("the program's author cannot request revalidation: %v", err)
	}
	if _, err := f.approve(f.bob, rv2.ID, ""); err != nil {
		t.Fatal(err)
	}
	// A colleague edits a shared macro: the program's own author can still request QC.
	f.mustWrite(f.carol, "S/m.sas", "m\n")
	f.s.SetProgramLinks(f.alice, "S/p.sas", nil, []string{"S/m.sas"})
	f.lock(f.carol, "S/m.sas")
	f.mustWrite(f.carol, "S/m.sas", "m2\n")
	if _, err := f.s.RequestQC(f.alice, "S/p.sas", "bob", cred(f.alice), "", ""); err != nil {
		t.Fatalf("program author blocked after a colleague's macro edit: %v", err)
	}
}

// A blinded QC program: the requester cannot see it, yet keeps full use of
// their own review; nobody without access ever sees the QC pin or diff.
func TestBlindedQCProgram(t *testing.T) { // Sol S18/S44, Fable F20/F28, Neon S21
	f := setup(t)
	f.mustWrite(f.alice, "S/p.sas", "p\n")
	f.mustWrite(f.bob, "S/QC/qc_p.sas", "secret qc\n")
	f.s.SetProgramLinks(f.alice, "S/p.sas", ptr("S/QC/qc_p.sas"), nil)
	f.s.CreateArea(f.admin, Area{Path: "S/QC", Kind: "effort", Title: "QC"})
	f.s.SetAreaAccess(f.admin, "S/QC", true, []string{"bob"})
	rv, err := f.s.RequestQC(f.alice, "S/p.sas", "bob", cred(f.alice), "", "")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := f.s.Access(f.alice)
	if !a.CanAll(ReviewVisiblePaths(rv)...) {
		t.Fatal("the requester cannot see their own review")
	}
	ds, _ := f.s.ReviewDiff(rv.ID)
	for _, d := range ds {
		if d.Path == "S/QC/qc_p.sas" && a.Can(d.Path) {
			t.Fatal("QC diff would be shown to the blinded requester")
		}
	}
	if _, err := f.approve(f.bob, rv.ID, ""); err != nil {
		t.Fatal(err)
	}
	done, _ := f.s.Review(rv.ID)
	RedactReview(a, done)
	if done.Scope.QC != nil || !done.QCRestricted {
		t.Fatal("approved review shows a QC pin the viewer cannot access")
	}
}

func TestAuditDetailWithSpacesInPaths(t *testing.T) { // Sol S19, Neon S38, Fable F25
	f := setup(t)
	f.mustWrite(f.alice, "Study 301/p.sas", "p\n")
	f.mustWrite(f.alice, "Study 301/DMC/m.sas", "m\n")
	f.s.CreateArea(f.admin, Area{Path: "Study 301/DMC", Kind: "effort", Title: "DMC"})
	f.s.SetAreaAccess(f.admin, "Study 301/DMC", true, []string{"alice"})
	f.s.SetProgramLinks(f.alice, "Study 301/p.sas", nil, []string{"Study 301/DMC/m.sas"})
	b, _ := f.s.Access(f.bob)
	evs, _ := f.s.Audit(AuditQuery{Target: "Study 301/p.sas"})
	for _, e := range VisibleAudit(b, evs) {
		if strings.Contains(string(e.Detail), "DMC") {
			t.Fatalf("restricted path with spaces leaked: %s", e.Detail)
		}
	}
}

func TestOpenExistingRefusesNonRepositories(t *testing.T) { // Sol S32
	dir := t.TempDir()
	if _, err := OpenExisting(dir); err == nil {
		t.Fatal("opened a directory with no repository")
	}
	os.WriteFile(filepath.Join(dir, "willow.db"), []byte("SQLite format 3\x00 not willow"), 0o644)
	if _, err := OpenExisting(dir); err == nil {
		t.Fatal("opened a file that is not a Willow repository")
	}
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

func TestStatusReasonAndAuditDetailRedaction(t *testing.T) { // Sol S39, S19, Fable F25
	f := setup(t)
	f.mustWrite(f.alice, "S/p.sas", "p\n")
	f.mustWrite(f.alice, "S/DMC/m.sas", "m\n")
	f.s.SetProgramLinks(f.alice, "S/p.sas", nil, []string{"S/DMC/m.sas"})
	f.s.CreateArea(f.admin, Area{Path: "S/DMC", Kind: "effort", Title: "DMC"})
	f.s.SetAreaAccess(f.admin, "S/DMC", true, []string{"alice"})
	e, _ := f.s.Stat("S/p.sas", 0)
	d, _ := f.s.Stat("S/DMC/m.sas", 0)
	o, err := f.s.RecordOutput(f.alice, RecordOutputRequest{Path: "S/o.xpt", Hash: core.HashBytes([]byte("o")),
		Program: Pin{e.Path, e.Rev, e.Blob}, Deps: []Pin{{d.Path, d.Rev, d.Blob}}})
	if err != nil {
		t.Fatal(err)
	}
	f.lock(f.alice, "S/DMC/m.sas")
	f.mustWrite(f.alice, "S/DMC/m.sas", "m2\n")
	o, _ = f.s.Output(o.ID)
	b, _ := f.s.Access(f.bob)
	o.RedactReason(b)
	if strings.Contains(o.StatusReason, "DMC") {
		t.Fatalf("stale reason names a restricted file: %s", o.StatusReason)
	}
	evs, _ := f.s.Audit(AuditQuery{Target: "S/p.sas"})
	for _, ev := range VisibleAudit(b, evs) {
		if strings.Contains(string(ev.Detail), "DMC") {
			t.Fatalf("audit detail names a restricted path: %s %s", ev.Action, ev.Detail)
		}
	}
}

func TestOutputLogNeedsWholeRecord(t *testing.T) { // Sol S20
	f := setup(t)
	f.mustWrite(f.alice, "S/DMC/p.sas", "p\n")
	f.s.CreateArea(f.admin, Area{Path: "S/DMC", Kind: "effort", Title: "DMC"})
	f.s.SetAreaAccess(f.admin, "S/DMC", true, []string{"alice"})
	e, _ := f.s.Stat("S/DMC/p.sas", 0)
	logBlob := f.put(f.alice, "log mentioning unblinded results")
	if _, err := f.s.RecordOutput(f.alice, RecordOutputRequest{Path: "S/open/o.xpt", Hash: core.HashBytes([]byte("o")),
		Program: Pin{e.Path, e.Rev, e.Blob}, LogBlob: logBlob}); err != nil {
		t.Fatal(err)
	}
	b, _ := f.s.Access(f.bob)
	if f.s.CanReadBlob(b, logBlob) {
		t.Fatal("log readable through an output whose program is restricted")
	}
}

// Round-5 review regressions.

func TestApproveRechecksAccessAtSigning(t *testing.T) { // Sol S51, Neon S46, Fable F35
	f := setup(t)
	f.mustWrite(f.alice, "S/p.sas", "p\n")
	f.mustWrite(f.bob, "S/QC/qc_p.sas", "qc\n")
	f.s.SetProgramLinks(f.alice, "S/p.sas", ptr("S/QC/qc_p.sas"), nil)
	f.s.CreateArea(f.admin, Area{Path: "S/QC", Kind: "effort", Title: "QC"})
	f.s.SetAreaAccess(f.admin, "S/QC", true, []string{"bob"})
	rv, err := f.s.RequestQC(f.alice, "S/p.sas", "bob", cred(f.alice), "", "")
	if err != nil {
		t.Fatal(err)
	}
	_, seen, _ := f.s.ApprovalScope(rv.ID)
	f.s.SetAreaAccess(f.admin, "S/QC", true, []string{"carol"}) // bob loses access
	if _, err := f.s.ApproveQC(f.bob, rv.ID, cred(f.bob), "", seen); code(err) != "forbidden" {
		t.Fatalf("signed a scope the reviewer can no longer access: %v", err)
	}
}

func TestRedactReviewMasksTextAboutRestrictedFiles(t *testing.T) { // Sol S52
	f := setup(t)
	f.mustWrite(f.alice, "S/p.sas", "p\n")
	f.mustWrite(f.bob, "S/QC/qc_p.sas", "qc\n")
	f.s.SetProgramLinks(f.alice, "S/p.sas", ptr("S/QC/qc_p.sas"), nil)
	f.s.CreateArea(f.admin, Area{Path: "S/QC", Kind: "effort", Title: "QC"})
	f.s.SetAreaAccess(f.admin, "S/QC", true, []string{"bob"})
	rv, _ := f.s.RequestQC(f.alice, "S/p.sas", "bob", cred(f.alice), "", "")
	f.s.Comment(f.bob, rv.ID, 0, `Compared against s\qc\QC_P.SAS line 4`)
	f.s.Comment(f.bob, rv.ID, 0, "Looks right")
	got, _ := f.s.Review(rv.ID)
	a, _ := f.s.Access(f.alice)
	RedactReview(a, got)
	if strings.Contains(strings.ToLower(got.Comments[0].Body), "qc_p") || got.Comments[1].Body != "Looks right" {
		t.Fatalf("comments not redacted correctly: %+v", got.Comments)
	}
}

func TestMentionsRestrictedRespectsPathBoundaries(t *testing.T) { // Sol S19, Fable F36
	f := setup(t)
	f.mustWrite(f.alice, "S/QC/x.sas", "x\n")
	f.s.CreateArea(f.admin, Area{Path: "S/QC", Kind: "effort", Title: "QC"})
	f.s.SetAreaAccess(f.admin, "S/QC", true, []string{"bob"})
	a, _ := f.s.Access(f.alice)
	for text, want := range map[string]bool{
		"S/QC/x.sas": true, "see S\\QC\\x.sas": true, "(s/qc)": true, "S/QC2/m.sas": false, "XS/QC/m.sas": false, "S/QCX": false,
	} {
		if got := a.MentionsRestricted(text); got != want {
			t.Errorf("MentionsRestricted(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestOpenExistingRefusesIncompleteRepository(t *testing.T) { // Sol S32, Fable F40
	name := "data#1?"
	if runtime.GOOS == "windows" {
		name = "data#1" // Windows allows no ? in a file name
	}
	dir := filepath.Join(t.TempDir(), name)
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.db.Exec("DROP TABLE area_members")
	s.Close()
	if _, err := os.Stat(filepath.Join(dir, "willow.db")); err != nil {
		t.Fatalf("database not written inside a directory named with # and ?: %v", err)
	}
	if _, err := OpenExisting(dir); err == nil || !strings.Contains(err.Error(), "area_members") {
		t.Fatalf("incomplete repository accepted: %v", err)
	}
}

// UI review round 1 (Sol U1): a revision that also touched a restricted
// area shows its other files but not its message.
func TestRedactChangesetHidesMixedMessages(t *testing.T) {
	f := setup(t)
	f.mustWrite(f.alice, "CPD1/ST01/UNBLINDED/t_eff.sas", "x\n")
	f.mustWrite(f.alice, "CPD1/ST01/CSR/a.sas", "a\n")
	if err := f.s.CreateArea(f.admin, Area{Path: "CPD1/ST01/UNBLINDED", Kind: "effort", Title: "Unblinded"}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetAreaAccess(f.admin, "CPD1/ST01/UNBLINDED", true, []string{"alice"}); err != nil {
		t.Fatal(err)
	}
	ch := func(p, c string) ChangeRequest {
		e, _ := f.s.Stat(p, 0)
		return ChangeRequest{Path: p, Blob: f.put(f.alice, c), BaseRev: f.head(), Op: "modify", BaseBlob: e.Blob}
	}
	f.lock(f.alice, "CPD1/ST01/UNBLINDED/t_eff.sas", "CPD1/ST01/CSR/a.sas")
	res, err := f.s.Commit(f.alice, CommitRequest{Message: "treatment arm B is active", Changes: []ChangeRequest{
		ch("CPD1/ST01/UNBLINDED/t_eff.sas", "y\n"), ch("CPD1/ST01/CSR/a.sas", "b\n")}})
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := f.s.Changeset(res.Changeset.Rev)
	b, _ := f.s.Access(f.bob)
	if !b.RedactChangeset(cs) || len(cs.Changes) != 1 || cs.Message != HiddenMessage {
		t.Fatalf("bob sees %q %+v", cs.Message, cs.Changes)
	}
	// Round 2 (all reviewers): a log scoped to the visible folder trims the
	// restricted change off, and must still hide the message.
	logged, _ := f.s.Log("CPD1/ST01/CSR", 1, 0, nil)
	if !b.RedactChangeset(&logged[0]) || logged[0].Message != HiddenMessage {
		t.Fatalf("scoped log shows bob %q", logged[0].Message)
	}
	h, _ := f.s.History("CPD1/ST01/CSR/a.sas", 0, nil)
	if err := f.s.RedactHistory(b, h); err != nil || h[len(h)-1].Message != HiddenMessage || h[0].Message == HiddenMessage {
		t.Fatalf("history shows bob %+v", h)
	}
	cs, _ = f.s.Changeset(res.Changeset.Rev)
	a, _ := f.s.Access(f.alice)
	if !a.RedactChangeset(cs) || len(cs.Changes) != 2 || cs.Message != "treatment arm B is active" {
		t.Fatalf("alice sees %q %+v", cs.Message, cs.Changes)
	}
}

func TestVisibleReviewsFiltersBeforeLimit(t *testing.T) { // Fable UI r3 W7
	f := setup(t)
	f.mustWrite(f.alice, "S/p.sas", "p\n")
	open, err := f.s.RequestQC(f.alice, "S/p.sas", "bob", cred(f.alice), "", "")
	if err != nil {
		t.Fatal(err)
	}
	f.s.CreateArea(f.admin, Area{Path: "S/H", Kind: "effort", Title: "Hidden"})
	f.s.SetAreaAccess(f.admin, "S/H", true, []string{"alice", "bob"})
	for _, p := range []string{"S/H/a.sas", "S/H/b.sas", "S/H/c.sas"} {
		f.mustWrite(f.alice, p, "h\n")
		if _, err := f.s.RequestQC(f.alice, p, "bob", cred(f.alice), "", ""); err != nil {
			t.Fatal(err)
		}
	}
	a, _ := f.s.Access(f.carol)
	got, more, err := f.s.VisibleReviews(a, ReviewFilter{}, 1)
	if err != nil || len(got) != 1 || got[0].ID != open.ID || more {
		t.Fatalf("got %+v more=%v err=%v; want only review %d", got, more, err, open.ID)
	}
	if got, _, _ := f.s.VisibleReviews(a, ReviewFilter{Before: open.ID}, 1); len(got) != 0 {
		t.Fatalf("before=%d returned %+v", open.ID, got)
	}
}

// TestVerifyHoldsTablesAgainstTheAuditChain: a review, a comment or a user
// changed directly in the database, with no hashed record of its own, differs
// from what the audit chain recorded when it was made, and verify says so.
func TestVerifyHoldsTablesAgainstTheAuditChain(t *testing.T) {
	f := setup(t)
	const prod, other = "S/t_ae.sas", "S/t_dm.sas"
	f.mustWrite(f.alice, prod, "proc report; run;\n")
	f.mustWrite(f.alice, other, "proc freq; run;\n")
	rejected, err := f.s.RequestQC(f.alice, prod, "bob", cred(f.alice), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.Comment(f.bob, rejected.ID, 1, "the title is wrong"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Comment(f.alice, rejected.ID, 0, "which one?"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.RejectQC(f.bob, rejected.ID, "title 14.3.1 does not match the SAP"); err != nil {
		t.Fatal(err)
	}
	// One review of each other end: approved, withdrawn, and superseded by a commit.
	approved, _ := f.s.RequestQC(f.alice, prod, "bob", cred(f.alice), "", "")
	if _, err := f.approve(f.bob, approved.ID, "fine now"); err != nil {
		t.Fatal(err)
	}
	withdrawn, _ := f.s.RequestQC(f.alice, other, "bob", cred(f.alice), "", "")
	if _, err := f.s.WithdrawQC(f.alice, withdrawn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.RequestQC(f.alice, other, "bob", cred(f.alice), "", ""); err != nil {
		t.Fatal(err)
	}
	f.lock(f.alice, other)
	f.mustWrite(f.alice, other, "proc freq; tables sex; run;\n")
	// and one approved with nothing said
	silent, _ := f.s.RequestQC(f.alice, other, "bob", cred(f.alice), "", "")
	if _, err := f.approve(f.bob, silent.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetUserRole(f.admin, "carol", RoleViewer); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetUserActive(f.admin, "vic", false); err != nil {
		t.Fatal(err)
	}
	f.verifyClean()

	problems := func() string {
		t.Helper()
		rep, err := f.s.Verify(nil)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(rep.Problems, "\n")
	}
	for _, c := range []struct{ tamper, want, undo string }{
		{"UPDATE review_comments SET body = 'looks fine' WHERE body = 'the title is wrong'",
			"is not the comment the audit trail recorded",
			"UPDATE review_comments SET body = 'the title is wrong' WHERE body = 'looks fine'"},
		{"UPDATE users SET role = 'admin' WHERE username = 'bob'",
			"user bob has the role admin, but the audit trail last recorded programmer",
			"UPDATE users SET role = 'programmer' WHERE username = 'bob'"},
		{"UPDATE users SET role = 'programmer' WHERE username = 'carol'",
			"user carol has the role programmer, but the audit trail last recorded viewer",
			"UPDATE users SET role = 'viewer' WHERE username = 'carol'"},
		{"UPDATE users SET active = 1 WHERE username = 'vic'",
			"user vic is active=true",
			"UPDATE users SET active = 0 WHERE username = 'vic'"},
		{"UPDATE reviews SET state = 'withdrawn' WHERE state = 'changes_requested'",
			"is withdrawn, but the audit trail last recorded it as changes_requested",
			"UPDATE reviews SET state = 'changes_requested' WHERE id = 1"},
		{"UPDATE reviews SET reviewer_id = (SELECT id FROM users WHERE username = 'carol') WHERE id = 1",
			"review #1 is of S/t_ae.sas, requested by alice of carol",
			"UPDATE reviews SET reviewer_id = (SELECT id FROM users WHERE username = 'bob') WHERE id = 1"},
		{"UPDATE reviews SET requester_id = (SELECT id FROM users WHERE username = 'carol') WHERE id = 1",
			"review #1 is of S/t_ae.sas, requested by carol of bob",
			"UPDATE reviews SET requester_id = (SELECT id FROM users WHERE username = 'alice') WHERE id = 1"},
		{"UPDATE reviews SET scope_hash = (SELECT scope_hash FROM reviews WHERE id = 3) WHERE id = 1",
			"review #1 does not have the scope the audit trail recorded",
			"UPDATE reviews SET scope_hash = (SELECT hash FROM (SELECT scope_hash AS hash FROM signatures WHERE review_id = 1 ORDER BY id LIMIT 1)) WHERE id = 1"},
		{"UPDATE review_comments SET line = 7 WHERE body = 'the title is wrong'",
			"comment 1 on review #1 is not the comment the audit trail recorded",
			"UPDATE review_comments SET line = 1 WHERE body = 'the title is wrong'"},
		{"UPDATE review_comments SET user_id = (SELECT id FROM users WHERE username = 'carol') WHERE body = 'which one?'",
			"comment 2 on review #1 is not the comment the audit trail recorded",
			"UPDATE review_comments SET user_id = (SELECT id FROM users WHERE username = 'alice') WHERE body = 'which one?'"},
		{"INSERT INTO review_comments(id, review_id, user_id, body, created_at) SELECT 99, 5, id, 'approved without reading', '2026-01-01T00:00:00.000Z' FROM users WHERE username = 'bob'",
			"comment 99 on review #5 is not recorded in the audit trail",
			"DELETE FROM review_comments WHERE id = 99"},
	} {
		if _, err := f.s.db.Exec(c.tamper); err != nil {
			t.Fatal(err)
		}
		if got := problems(); !strings.Contains(got, c.want) {
			t.Errorf("after %q verify did not report %q; got:\n%s", c.tamper, c.want, got)
		}
		if _, err := f.s.db.Exec(c.undo); err != nil {
			t.Fatal(err)
		}
		f.verifyClean()
	}

	// The conclusion of a review is a comment too.
	f.s.db.Exec("UPDATE review_comments SET body = 'no findings' WHERE body = 'title 14.3.1 does not match the SAP'")
	if got := problems(); !strings.Contains(got, "is not the comment the audit trail recorded") {
		t.Errorf("verify did not report the edited findings; got:\n%s", got)
	}
	f.s.db.Exec("UPDATE review_comments SET body = 'title 14.3.1 does not match the SAP' WHERE body = 'no findings'")
	f.verifyClean()

	// Willow 0.1.0 recorded that a comment was made, not which or what it
	// said. Such a comment is accounted for, and missed when it has gone.
	if _, err := f.s.db.Exec("INSERT INTO review_comments(id, review_id, user_id, line, body, created_at) VALUES (50, ?, ?, 3, 'and the footnote', ?)",
		silent.ID, f.bob.ID, core.Now()); err != nil {
		t.Fatal(err)
	}
	if err := appendAudit(f.s.db, f.bob, "review.comment", "review/5", map[string]any{"line": 3}); err != nil {
		t.Fatal(err)
	}
	f.verifyClean()
	// Nor did it record whether an approval said anything; the signature
	// did. This one said nothing, so a comment beside it is one too many.
	if err := appendAudit(f.s.db, f.bob, "review.approve", other, map[string]any{"review": silent.ID, "rev": 6}); err != nil {
		t.Fatal(err)
	}
	f.verifyClean()
	f.s.db.Exec("INSERT INTO review_comments(id, review_id, user_id, body, created_at) VALUES (51, ?, ?, 'approved without reading', ?)", silent.ID, f.bob.ID, core.Now())
	if got := problems(); !strings.Contains(got, "comment 51 on review #5 is not recorded in the audit trail") {
		t.Errorf("verify did not report a comment beside a silent approval; got:\n%s", got)
	}
	f.s.db.Exec("DELETE FROM review_comments WHERE id = 51")
	f.verifyClean()
	f.s.db.Exec("DELETE FROM review_comments WHERE id = 50")
	if got := problems(); !strings.Contains(got, "audit trail records 1 comments on review #5 from before it named them, and the comment table holds 0") {
		t.Errorf("verify did not miss a comment of an earlier Willow; got:\n%s", got)
	}

	// An approval that said something owes its comment.
	if err := appendAudit(f.s.db, f.bob, "review.approve", prod, map[string]any{"review": approved.ID, "rev": 2}); err != nil {
		t.Fatal(err)
	}
	if got := problems(); !strings.Contains(got, "audit trail records 1 comments on review #2 from before it named them, and the comment table holds 0") {
		t.Errorf("verify did not miss the conclusion of an approval of an earlier Willow; got:\n%s", got)
	}

	// A rejected review removed with everything said in it.
	f.s.db.Exec("DELETE FROM review_comments WHERE review_id = ?", rejected.ID)
	f.s.db.Exec("DELETE FROM signatures WHERE review_id = ?", rejected.ID)
	f.s.db.Exec("DELETE FROM reviews WHERE id = ?", rejected.ID)
	got := problems()
	for _, want := range []string{"audit trail records review #1 of S/t_ae.sas, which is missing", "which is missing from the comment table"} {
		if !strings.Contains(got, want) {
			t.Errorf("verify did not report %q; got:\n%s", want, got)
		}
	}
}

// TestVerifyNoticesRevisionsCutOff: the changeset chain is consistent
// without its newest revisions, so a repository rolled back to before a
// change, with the program it invalidated marked validated again, passed.
// The audit chain recorded every revision.
func TestVerifyNoticesRevisionsCutOff(t *testing.T) {
	f := setup(t)
	const prod = "S/t_ae.sas"
	f.mustWrite(f.alice, prod, "proc report; run;\n")
	rv, _ := f.s.RequestQC(f.alice, prod, "bob", cred(f.alice), "", "")
	if _, err := f.approve(f.bob, rv.ID, ""); err != nil {
		t.Fatal(err)
	}
	f.lock(f.alice, prod)
	f.mustWrite(f.alice, prod, "proc report; title 'changed'; run;\n")
	f.verifyClean()

	f.s.db.Exec("DELETE FROM file_changes WHERE rev = 2")
	f.s.db.Exec("DELETE FROM changesets WHERE rev = 2")
	f.s.db.Exec("UPDATE programs SET state = 'validated', state_rev = 1 WHERE path = ?", prod)
	rep, err := f.s.Verify(nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rep.Problems, "\n"); !strings.Contains(got, "audit trail records r2, which is missing from the changeset chain") {
		t.Errorf("verify passed a repository with its newest revision cut off:\n%s", got)
	}
}

// TestVerifyHoldsUpNoWriter: verification reads a snapshot. A commit made
// while it runs goes through at once, and is not in what it reads.
func TestVerifyHoldsUpNoWriter(t *testing.T) {
	f := setup(t)
	f.mustWrite(f.alice, "S/a.sas", "one\n")
	err := f.s.snapshot(func(snap *sql.Tx) error {
		var before int64
		if err := snap.QueryRow("SELECT COUNT(*) FROM changesets").Scan(&before); err != nil {
			return err
		}
		// Under the write lock that verification used to hold, this
		// commit would wait for it for ever.
		f.mustWrite(f.alice, "S/b.sas", "two\n")
		var after int64
		if err := snap.QueryRow("SELECT COUNT(*) FROM changesets").Scan(&after); err != nil {
			return err
		}
		if before != 1 || after != 1 {
			t.Errorf("the snapshot saw %d revisions, then %d; want 1 both times", before, after)
		}
		if _, err := snap.Exec("DELETE FROM changesets"); err == nil {
			t.Error("the snapshot could write")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if f.head() != 2 {
		t.Fatalf("head is r%d, want r2", f.head())
	}
	f.verifyClean()
}

// TestUploadsDoNotStarveCommits: a commit checks, inside its transaction,
// that the committer may use the content it names. While many uploads wait
// for the database, that check must not wait for a connection they hold;
// before it read through its own transaction, commits stalled until the
// uploads timed out, and the uploads failed.
func TestUploadsDoNotStarveCommits(t *testing.T) {
	f := setup(t)
	var wg sync.WaitGroup
	errs := make(chan error, 1000)
	for w := 0; w < 16; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				if _, err := f.s.PutContent(f.bob, []byte(fmt.Sprintf("upload %d of worker %d\n", i, w))); err != nil {
					errs <- fmt.Errorf("upload: %w", err)
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			if _, err := f.write(f.alice, fmt.Sprintf("S/p%02d.sas", i), fmt.Sprintf("program %d\n", i)); err != nil {
				errs <- fmt.Errorf("commit: %w", err)
			}
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if f.head() != 15 {
		t.Fatalf("head is r%d, want r15", f.head())
	}
}

// TestListingIsExactAboutLetterCase: a directory renamed from Dir to dir is
// two names in history. Reading either at a revision must give the files it
// had then under that name, not those of the other.
func TestListingIsExactAboutLetterCase(t *testing.T) {
	f := setup(t)
	f.mustWrite(f.alice, "S/Dir/a.sas", "a\n")
	f.mustWrite(f.alice, "S/x_y/b.sas", "b\n")
	f.mustWrite(f.alice, "S/xzy/c.sas", "c\n") // "_" matched any character
	f.lock(f.alice, "S/Dir/a.sas")
	before := f.head()
	e, _ := f.s.Stat("S/Dir/a.sas", 0)
	if _, err := f.s.Commit(f.alice, CommitRequest{Message: "rename", Changes: []ChangeRequest{
		{Path: "S/dir/a.sas", Op: "move", From: "S/Dir/a.sas", Blob: e.Blob, BaseBlob: e.Blob, BaseRev: before}}}); err != nil {
		t.Fatal(err)
	}
	paths := func(prefix string, rev int64) string {
		t.Helper()
		_, es, err := f.s.Tree(prefix, rev)
		if err != nil {
			t.Fatal(err)
		}
		var ps []string
		for _, e := range es {
			ps = append(ps, e.Path)
		}
		return strings.Join(ps, " ")
	}
	for _, c := range []struct {
		prefix string
		rev    int64
		want   string
	}{
		{"S/dir", before, ""},
		{"S/Dir", before, "S/Dir/a.sas"},
		{"S/dir", 0, "S/dir/a.sas"},
		{"S/Dir", 0, ""},
		{"S/x_y", 0, "S/x_y/b.sas"},
		{"S", 0, "S/dir/a.sas S/x_y/b.sas S/xzy/c.sas"},
		{"", before, "S/Dir/a.sas S/x_y/b.sas S/xzy/c.sas"},
	} {
		if got := paths(c.prefix, c.rev); got != c.want {
			t.Errorf("Tree(%q, r%d) = %q, want %q", c.prefix, c.rev, got, c.want)
		}
	}
	if l, err := f.s.List("S", 0); err != nil || strings.Join(l.Dirs, " ") != "dir x_y xzy" {
		t.Errorf("List(S) = %+v, %v", l, err)
	}
	if _, err := f.s.List("S/Dir", 0); code(err) != "not_found" {
		t.Errorf("List of the old name at head: %v", err)
	}
	if ls, err := f.s.Locks("S/dir"); err != nil || len(ls) != 1 {
		t.Errorf("locks under the new name: %+v, %v", ls, err)
	}
	if ls, _ := f.s.Locks("S/DIR"); len(ls) != 0 {
		t.Errorf("locks under another spelling: %+v", ls)
	}
}
