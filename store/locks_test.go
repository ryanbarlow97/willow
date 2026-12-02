package store

import (
	"strings"
	"testing"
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
