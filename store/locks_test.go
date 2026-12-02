package store

import (
	"strings"
	"testing"

	"github.com/ryanbarlow97/willow/core"
)

// TestLockReservesOnlyANameThatCanBeAdded: a lock on a path with no file
// reserves it for a new one. A name that no commit could add, because it
// differs only in letter case from an existing file or sits below one, is
// refused: on a Windows desktop it is the existing file, which someone else
// may hold the lock on.
func TestLockReservesOnlyANameThatCanBeAdded(t *testing.T) {
	f := setup(t)
	f.mustWrite(f.alice, "S/adam/adsl.sas", "data adsl; run;\n")
	f.lock(f.bob, "S/adam/adsl.sas")

	// The last is a name in decomposed Unicode, which a commit refuses to add.
	for _, p := range []string{"S/ADAM/adsl.sas", "S/adam/ADSL.SAS", "S/adam/adsl.sas/inside.sas", "S/adam/re\u0301sume\u0301.sas"} {
		for _, req := range []LockRequest{
			{Paths: []string{p}, Bases: map[string]string{p: ""}},
			{Paths: []string{p}, Head: true},
		} {
			_, err := f.s.AcquireLocks(f.alice, req)
			if code(err) != "bad_request" || !strings.HasPrefix(err.Error(), "cannot lock "+p+": ") {
				t.Errorf("lock %s (head %v): %v", p, req.Head, err)
			}
		}
	}
	if ls, _ := f.s.Locks("S"); len(ls) != 1 {
		t.Fatalf("locks after the refusals: %+v", ls)
	}

	// A name reserved in one spelling is reserved in all of them.
	f.lock(f.bob, "S/adam/New.sas")
	if _, err := f.s.AcquireLocks(f.alice, LockRequest{Paths: []string{"S/adam/new.sas"}, Head: true}); code(err) != "locked" {
		t.Errorf("alice reserved another spelling of the name bob reserved: %v", err)
	}
	if _, err := f.write(f.alice, "S/adam/NEW.sas", "x\n"); code(err) != "locked" {
		t.Errorf("alice added another spelling of the name bob reserved: %v", err)
	}

	// Also for someone who holds a lock on their own spelling of it, as
	// both could before a lock reserved every spelling.
	if _, err := f.s.db.Exec("INSERT INTO locks(path, user_id, acquired_at) SELECT 'S/adam/NEW.sas', id, '2026-01-01T00:00:00.000Z' FROM users WHERE username = 'alice'"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.write(f.alice, "S/adam/NEW.sas", "x\n"); code(err) != "locked" {
		t.Errorf("alice added over bob's reservation with a lock on another spelling: %v", err)
	}

	// A free name is still reserved, and the file can then be added.
	f.lock(f.alice, "S/adam/adae.sas")
	if _, err := f.write(f.bob, "S/adam/adae.sas", "x\n"); code(err) != "locked" {
		t.Fatalf("bob added a path alice reserved: %v", err)
	}
	f.mustWrite(f.alice, "S/adam/adae.sas", "data adae; run;\n")
}

// TestRestrictedAreaIsCheckedWhereTheChangeIsMade: the store itself, in the
// transaction that makes the change, refuses someone outside a restricted
// area who would change or learn of what is in it: unlinking its QC program,
// naming its files as dependencies or as the program of an output, or
// asking to release a lock there.
func TestRestrictedAreaIsCheckedWhereTheChangeIsMade(t *testing.T) {
	f := setup(t)
	const prod, qc = "S/t_ae.sas", "S/QC/t_ae_qc.sas"
	f.mustWrite(f.alice, prod, "proc report; run;\n")
	res := f.mustWrite(f.alice, qc, "proc compare; run;\n")
	if _, err := f.s.SetProgramLinks(f.alice, prod, ptr(qc), nil); err != nil {
		t.Fatal(err)
	}
	if of, err := f.s.QCOf(qc); err != nil || of != prod {
		t.Fatalf("the program %s is the QC of: %q, %v", qc, of, err)
	}
	if of, err := f.s.QCOf(prod); err != nil || of != "" {
		t.Fatalf("%s is the QC of %q, %v", prod, of, err)
	}
	if err := f.s.CreateArea(f.admin, Area{Path: "S/QC", Kind: "effort", Title: "QC"}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetAreaAccess(f.admin, "S/QC", true, []string{"carol"}); err != nil {
		t.Fatal(err)
	}
	f.lock(f.carol, qc)

	if _, err := f.s.SetProgramLinks(f.bob, prod, ptr(""), nil); code(err) != "forbidden" || strings.Contains(err.Error(), qc) {
		t.Errorf("bob unlinked a QC program he cannot see: %v", err)
	}
	if p, _ := f.s.Program(prod); p.QCPath != qc {
		t.Errorf("the QC link is now %q", p.QCPath)
	}
	if _, err := f.s.SetProgramLinks(f.bob, prod, nil, []string{qc}); code(err) != "not_found" {
		t.Errorf("bob named a file he cannot see as a dependency: %v", err)
	}
	e, _ := f.s.Stat(qc, 0)
	hidden := Pin{Path: qc, Rev: res.Changeset.Rev, Blob: e.Blob}
	if _, err := f.s.RecordOutput(f.bob, RecordOutputRequest{Path: "S/out/t.rtf", Hash: core.HashBytes([]byte("rtf")), Program: hidden}); code(err) != "not_found" {
		t.Errorf("bob recorded an output of a program he cannot see: %v", err)
	}
	if _, err := f.s.RecordOutput(f.bob, RecordOutputRequest{Path: "S/out/t.rtf", Hash: core.HashBytes([]byte("rtf")),
		Program: Pin{Path: "S//QC/t_ae_qc.sas", Rev: hidden.Rev, Blob: hidden.Blob}}); code(err) != "not_found" {
		t.Errorf("bob recorded an output of a program he cannot see, spelled another way: %v", err)
	}
	for _, req := range []LockRequest{{Paths: []string{qc}}, {Paths: []string{qc}, Force: true, Reason: "mine now"}} {
		if err := f.s.ReleaseLocks(f.bob, req); code(err) != "not_found" {
			t.Errorf("bob was told about a lock he cannot see (force %v): %v", req.Force, err)
		}
	}
	// Forcing is refused for someone else's lock, not for a file that has none.
	f.lock(f.alice, prod)
	if err := f.s.ReleaseLocks(f.bob, LockRequest{Paths: []string{prod}, Force: true, Reason: "mine now"}); code(err) != "forbidden" {
		t.Errorf("bob broke alice's lock: %v", err)
	}
	f.unlock(f.alice, prod)
	if err := f.s.ReleaseLocks(f.vic, LockRequest{Paths: []string{prod}, Force: true, Reason: "x"}); code(err) != "bad_request" {
		t.Errorf("a forced release of a file that is not locked: %v", err)
	}
	// A dependency he cannot see is not confirmed to him by accepting it
	// again, and a production program he cannot see is not named to him.
	if _, err := f.s.SetProgramLinks(f.carol, prod, nil, []string{qc}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetProgramLinks(f.bob, prod, nil, []string{qc}); code(err) != "not_found" {
		t.Errorf("bob named the dependency that is already set: %v", err)
	}
	if _, err := f.s.SetProgramLinks(f.carol, prod, nil, []string{}); err != nil {
		t.Fatal(err)
	}
	f.mustWrite(f.carol, "S/QC/t_dm.sas", "proc freq; run;\n")
	f.mustWrite(f.alice, "S/t_dm_qc.sas", "proc compare; run;\n")
	f.mustWrite(f.alice, "S/t_vs.sas", "proc means; run;\n")
	if _, err := f.s.SetProgramLinks(f.carol, "S/QC/t_dm.sas", ptr("S/t_dm_qc.sas"), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetProgramLinks(f.bob, "S/t_vs.sas", ptr("S/t_dm_qc.sas"), nil); err == nil || strings.Contains(err.Error(), "S/QC") {
		t.Errorf("bob linked a QC program in use, or was told by what: %v", err)
	}

	// carol, who works there, can do all of it.
	if err := f.s.ReleaseLocks(f.carol, LockRequest{Paths: []string{qc}}); err != nil {
		t.Error(err)
	}
	if _, err := f.s.SetProgramLinks(f.carol, prod, ptr(""), nil); err != nil {
		t.Error(err)
	}
}
