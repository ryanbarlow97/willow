package store

import (
	"strings"
	"testing"
)

// projects registers study S (with deliverables S/CSR and S/DMC) as admin.
func (f *fixture) projects() {
	f.t.Helper()
	for _, a := range []Area{{Path: "S", Kind: "study", Title: "S"}, {Path: "S/CSR", Kind: "effort", Title: "CSR"}, {Path: "S/DMC", Kind: "effort", Title: "DMC"}} {
		if err := f.s.CreateArea(f.admin, a); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *fixture) member(path string, u *User, role string) {
	f.t.Helper()
	if err := f.s.SetAreaMember(f.admin, path, u.Username, role); err != nil {
		f.t.Fatalf("make %s %s of %s: %v", u.Username, role, path, err)
	}
}

func (f *fixture) level(u *User, path string) Level {
	f.t.Helper()
	a, err := f.s.Access(u)
	if err != nil {
		f.t.Fatal(err)
	}
	return a.Level(path)
}

func TestProjectRoleResolution(t *testing.T) {
	f := setup(t)
	f.projects()
	const csr, dmc, other = "S/CSR/t.sas", "S/DMC/t.sas", "X/t.sas"
	// With nothing set, programmers contribute and viewers read, as before.
	if f.level(f.bob, csr) != LevelContribute || f.level(f.vic, csr) != LevelRead || f.level(f.admin, csr) != LevelAdmin {
		t.Fatal("defaults changed")
	}
	// Everyone else can only read the study: non-members are readers in
	// every deliverable inside it, even one that says contributor.
	if err := f.s.SetAreaEveryone(f.admin, "S", EveryoneRead); err != nil {
		t.Fatal(err)
	}
	if f.level(f.bob, csr) != LevelRead || f.level(f.bob, other) != LevelContribute {
		t.Fatal("everyone=reader not applied to non-members")
	}
	// Membership of the study applies inside it; a deliverable's own
	// membership replaces it, up or down.
	f.member("S", f.alice, ProjectContributor)
	f.member("S", f.carol, ProjectAdmin)
	f.member("S/CSR", f.carol, ProjectReader)
	if f.level(f.alice, csr) != LevelContribute || f.level(f.carol, "S/x.sas") != LevelAdmin || f.level(f.carol, csr) != LevelRead {
		t.Fatalf("membership resolution wrong: alice %d carol %d/%d", f.level(f.alice, csr), f.level(f.carol, "S/x.sas"), f.level(f.carol, csr))
	}
	// A restricted deliverable is a wall: study membership does not open it.
	if err := f.s.SetAreaEveryone(f.admin, "S/DMC", EveryoneNone); err != nil {
		t.Fatal(err)
	}
	if f.level(f.carol, dmc) != LevelNone || f.level(f.bob, dmc) != LevelNone {
		t.Fatal("restricted area open to non-members")
	}
	f.member("S/DMC", f.bob, ProjectContributor)
	if f.level(f.bob, dmc) != LevelContribute {
		t.Fatal("restricted area member lost access")
	}
	// A read-only account is a reader at most, and cannot be given more.
	if err := f.s.SetAreaMember(f.admin, "S/CSR", "vic", ProjectContributor); code(err) != "bad_request" {
		t.Fatalf("viewer made contributor: %v", err)
	}
	f.member("S/CSR", f.vic, ProjectReader)
	if f.level(f.vic, csr) != LevelRead {
		t.Fatal("viewer reader membership wrong")
	}
	// Case does not matter, as in the rest of Willow's namespace.
	if f.level(f.carol, "s/csr/T.SAS") != LevelRead || f.level(f.carol, "s/dmc/t.sas") != LevelNone {
		t.Fatal("role resolution depends on case")
	}
}

func TestProjectRolesAreEnforced(t *testing.T) {
	f := setup(t)
	f.projects()
	const prog, qc = "S/CSR/adsl.sas", "S/CSR/qc_adsl.sas"
	f.mustWrite(f.alice, prog, "data adsl; run;\n")
	f.mustWrite(f.bob, qc, "proc compare; run;\n")
	if err := f.s.SetAreaEveryone(f.admin, "S/CSR", EveryoneRead); err != nil {
		t.Fatal(err)
	}
	f.member("S/CSR", f.alice, ProjectContributor)

	// bob, now a reader, can no longer change anything in the deliverable.
	if _, err := f.write(f.bob, qc, "changed\n"); code(err) != "forbidden" {
		t.Fatalf("reader committed: %v", err)
	}
	if _, err := f.s.AcquireLocks(f.bob, LockRequest{Paths: []string{qc}, Head: true}); code(err) != "forbidden" {
		t.Fatalf("reader locked: %v", err)
	}
	if _, err := f.s.SetProgramLinks(f.bob, prog, ptr(qc), nil); code(err) != "forbidden" {
		t.Fatalf("reader set links: %v", err)
	}
	// Linking a QC program changes it, so needs the contributor role there.
	f.mustWrite(f.alice, "T/qc_other.sas", "proc compare; run;\n")
	f.mustWrite(f.alice, "T/prod.sas", "data x; run;\n")
	f.s.CreateArea(f.admin, Area{Path: "T", Kind: "study", Title: "T"})
	f.s.SetAreaEveryone(f.admin, "T", EveryoneRead)
	if _, err := f.s.SetProgramLinks(f.alice, prog, ptr("T/qc_other.sas"), nil); code(err) != "forbidden" {
		t.Fatalf("linked a QC program in a project the caller only reads: %v", err)
	}
	// An unchanged link is no change to the QC program: alice may resubmit
	// it with other dependencies though she only reads T.
	if _, err := f.s.SetProgramLinks(f.admin, prog, ptr("T/qc_other.sas"), nil); err != nil {
		t.Fatal(err)
	}
	f.s.db.Exec("UPDATE programs SET updated_at = 'fixed' WHERE path = 'T/qc_other.sas'")
	before, _ := f.s.Program("T/qc_other.sas")
	if _, err := f.s.SetProgramLinks(f.alice, prog, ptr("T/qc_other.sas"), []string{"T/prod.sas"}); err != nil {
		t.Fatalf("unchanged link refused: %v", err)
	}
	if after, _ := f.s.Program("T/qc_other.sas"); after.UpdatedAt != before.UpdatedAt {
		t.Fatal("unchanged link wrote to the QC program in a project the caller only reads")
	}
	if _, err := f.s.SetProgramLinks(f.admin, prog, ptr(""), []string{}); err != nil {
		t.Fatal(err)
	}
	// ...and is not offered, nor accepted, as a QC reviewer.
	if rs, _ := f.s.EligibleReviewers(f.alice, prog); len(rs) != 1 || rs[0].Username != "admin" {
		t.Fatalf("eligible reviewers: %+v", rs)
	}
	if _, err := f.s.RequestQC(f.alice, prog, "bob", cred(f.alice), "", ""); code(err) != "forbidden" {
		t.Fatalf("reader accepted as reviewer: %v", err)
	}
	f.member("S/CSR", f.carol, ProjectContributor)
	rv, err := f.s.RequestQC(f.alice, prog, "carol", cred(f.alice), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.Comment(f.bob, rv.ID, 0, "looks fine"); code(err) != "forbidden" {
		t.Fatalf("reader commented: %v", err)
	}
	// A reviewer demoted to reader cannot sign.
	f.member("S/CSR", f.carol, ProjectReader)
	if _, err := f.approve(f.carol, rv.ID, ""); code(err) != "forbidden" {
		t.Fatalf("reader approved: %v", err)
	}
	if _, err := f.s.RejectQC(f.carol, rv.ID, "no"); code(err) != "forbidden" {
		t.Fatalf("reader requested changes: %v", err)
	}
	// Withdrawing someone else's request takes a project admin.
	if _, err := f.s.WithdrawQC(f.bob, rv.ID); code(err) != "forbidden" {
		t.Fatalf("stranger withdrew: %v", err)
	}
	f.member("S", f.bob, ProjectAdmin) // admin of the study, so of the deliverable unless it says otherwise
	f.s.SetAreaMember(f.admin, "S/CSR", "bob", "")
	if _, err := f.s.WithdrawQC(f.bob, rv.ID); err != nil {
		t.Fatalf("project admin cannot withdraw: %v", err)
	}
	// Breaking a lock takes a project admin too.
	f.lock(f.alice, prog)
	if err := f.s.ReleaseLocks(f.carol, LockRequest{Paths: []string{prog}, Force: true, Reason: "away"}); code(err) != "forbidden" {
		t.Fatalf("reader broke a lock: %v", err)
	}
	if err := f.s.ReleaseLocks(f.bob, LockRequest{Paths: []string{prog}, Force: true, Reason: "away"}); err != nil {
		t.Fatalf("project admin cannot break a lock: %v", err)
	}
	// Outputs are recorded by contributors of the project they are in.
	if _, err := f.s.RecordOutput(f.carol, RecordOutputRequest{Path: "S/CSR/out/adsl.xpt", Hash: f.put(f.alice, "x"), Program: Pin{Path: prog}}); code(err) != "forbidden" {
		t.Fatalf("reader recorded an output: %v", err)
	}
	f.verifyClean()
}

func TestProjectAdminsManageTheirProjectOnly(t *testing.T) {
	f := setup(t)
	f.projects()
	if err := f.s.CreateArea(f.admin, Area{Path: "T", Kind: "study", Title: "T"}); err != nil {
		t.Fatal(err)
	}
	f.member("S", f.alice, ProjectAdmin)
	// alice manages S and everything in it...
	if err := f.s.SetAreaMember(f.alice, "S/CSR", "bob", ProjectReader); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetAreaEveryone(f.alice, "S", EveryoneRead); err != nil {
		t.Fatal(err)
	}
	if err := f.s.CreateArea(f.alice, Area{Path: "S/IA1", Kind: "effort", Title: "Interim"}); err != nil {
		t.Fatalf("project admin cannot register an area inside the project: %v", err)
	}
	// ...but not T, nor a new top-level area, nor anything as a non-admin.
	if err := f.s.SetAreaMember(f.alice, "T", "bob", ProjectReader); code(err) != "forbidden" {
		t.Fatalf("project admin managed another project: %v", err)
	}
	if err := f.s.CreateArea(f.alice, Area{Path: "U", Kind: "study", Title: "U"}); code(err) != "forbidden" {
		t.Fatalf("project admin registered a top-level area: %v", err)
	}
	if err := f.s.SetAreaMember(f.bob, "S/CSR", "bob", ProjectAdmin); code(err) != "forbidden" {
		t.Fatalf("reader promoted themselves: %v", err)
	}
	// A restricted area inside the project is not theirs unless they are in it.
	if err := f.s.SetAreaEveryone(f.admin, "S/DMC", EveryoneNone); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetAreaMember(f.alice, "S/DMC", "alice", ProjectAdmin); code(err) != "not_found" {
		t.Fatalf("project admin opened a restricted area inside it: %v", err)
	}
	// Restricting their own area keeps them in it.
	if err := f.s.SetAreaEveryone(f.alice, "S/IA1", EveryoneNone); err != nil {
		t.Fatal(err)
	}
	if f.level(f.alice, "S/IA1/x.sas") != LevelAdmin || f.level(f.bob, "S/IA1/x.sas") != LevelNone {
		t.Fatal("restricting an area locked its admin out, or let others in")
	}
	// A case variant of an area is that area: it cannot be registered again
	// to keep an admin grant after removal from the original.
	if err := f.s.CreateArea(f.alice, Area{Path: "s/csr", Kind: "effort", Title: "copy"}); err != nil {
		t.Fatal(err)
	}
	if ms, _ := f.s.AreaMembers("s/csr"); len(ms) != 0 {
		t.Fatalf("case variant registered as its own area: %+v", ms)
	}
	// Registering where the caller cannot see answers the same whether or
	// not a hidden area is there.
	if err := f.s.CreateArea(f.bob, Area{Path: "S/DMC", Kind: "effort", Title: "x"}); code(err) != "not_found" {
		t.Fatalf("hidden registered area: %v", err)
	}
	if err := f.s.CreateArea(f.bob, Area{Path: "S/DMC/sub", Kind: "effort", Title: "x"}); code(err) != "not_found" {
		t.Fatalf("path under a hidden area: %v", err)
	}
	if err := f.s.CreateArea(f.bob, Area{Path: "s/dmc", Kind: "effort", Title: "x"}); code(err) != "not_found" || strings.Contains(err.Error(), "S/DMC") {
		t.Fatalf("hidden area's spelling revealed: %v", err)
	}
	// Lifting the restriction restores what everyone else had.
	if err := f.s.SetAreaEveryone(f.alice, "S/IA1", EveryoneContribute); err != nil {
		t.Fatal(err)
	}
	as, _ := f.s.Areas()
	for _, a := range as {
		if a.Path == "S/IA1" && (a.Restricted || a.Everyone != EveryoneContribute) {
			t.Fatalf("restriction not lifted: %+v", a)
		}
	}
	ms, err := f.s.AreaMembers("S/IA1")
	if err != nil || len(ms) != 1 || ms[0].Username != "alice" || ms[0].Role != ProjectAdmin {
		t.Fatalf("members: %+v %v", ms, err)
	}
	f.verifyClean()
}

func TestSetUserRole(t *testing.T) {
	f := setup(t)
	if err := f.s.SetUserRole(f.alice, "bob", RoleAdmin); code(err) != "forbidden" {
		t.Fatalf("programmer changed a site role: %v", err)
	}
	if err := f.s.SetUserRole(f.admin, "admin", RoleProgrammer); code(err) != "invalid_state" {
		t.Fatalf("last site administrator demoted: %v", err)
	}
	f.projects()
	f.member("S", f.bob, ProjectAdmin)
	if err := f.s.SetUserRole(f.admin, "bob", RoleViewer); err != nil {
		t.Fatal(err)
	}
	if f.level(f.bob, "S/x.sas") != LevelRead {
		t.Fatal("read-only account kept a higher project role")
	}
	// The membership is kept, and applies again with a programmer account.
	if err := f.s.SetUserRole(f.admin, "bob", RoleProgrammer); err != nil {
		t.Fatal(err)
	}
	if f.level(f.bob, "S/x.sas") != LevelAdmin {
		t.Fatal("project role lost over a site role round trip")
	}
	if err := f.s.SetUserRole(f.admin, "alice", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	// alice's account object still says admin; the change is judged by
	// what her account is now.
	stale := *f.alice
	stale.Role, stale.IsAdmin = RoleAdmin, true
	if err := f.s.SetUserRole(f.admin, "admin", RoleProgrammer); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetUserRole(f.admin, "alice", RoleProgrammer); code(err) != "forbidden" {
		t.Fatalf("demoted administrator changed a site role: %v", err)
	}
	if err := f.s.SetAreaEveryone(&stale, "S", EveryoneNone); err != nil {
		t.Fatal(err) // still an admin: nothing changed yet
	}
	if err := f.s.SetUserRole(&stale, "bob", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetUserRole(f.alice, "alice", RoleProgrammer); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetAreaMember(&stale, "S", "carol", ProjectAdmin); code(err) != "not_found" {
		t.Fatalf("demoted administrator managed a restricted project: %v", err)
	}
	f.verifyClean()
}

// A repository made before project roles keeps working as it did: areas let
// every programmer contribute, and members of restricted areas contribute.
func TestUpgradeAddsProjectRoles(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	alice, _ := s.CreateUser(nil, "alice", "Alice Example", "alice@example.org", pw, RoleProgrammer)
	for _, q := range []string{
		"ALTER TABLE area_members DROP COLUMN role",
		"ALTER TABLE areas DROP COLUMN everyone",
		"INSERT INTO areas(path, kind, title, restricted, created_at) VALUES ('S', 'study', 'S', 0, ''), ('S/DMC', 'effort', 'DMC', 1, '')",
		"INSERT INTO area_members(path, user_id) VALUES ('S/DMC', 1)",
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	s.Close()
	s, err = OpenExisting(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a, _ := s.Access(alice)
	if a.Level("S/x.sas") != LevelContribute || a.Level("S/DMC/x.sas") != LevelContribute {
		t.Fatalf("upgrade changed access: %d %d", a.Level("S/x.sas"), a.Level("S/DMC/x.sas"))
	}
	if ms, _ := s.AreaMembers("S/DMC"); len(ms) != 1 || ms[0].Role != ProjectContributor {
		t.Fatalf("members after upgrade: %+v", ms)
	}
}
