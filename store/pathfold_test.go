package store

import (
	"strings"
	"testing"
)

// Windows and macOS compare names with full Unicode case folding, and macOS
// also ignores normalisation (é as one code point or as e plus an accent).
// SQLite's lower() folds ASCII only, so the collision check must not rely on it.
func TestNonASCIICaseCollision(t *testing.T) {
	f := setup(t)
	f.mustWrite(f.alice, "S/CSR/Ärzte.sas", "x\n")
	if _, err := f.write(f.alice, "S/CSR/ärzte.sas", "y\n"); err == nil || !strings.Contains(err.Error(), "letter case") {
		t.Fatalf("adding ärzte.sas beside Ärzte.sas: %v", err)
	}
	f.mustWrite(f.alice, "S/CSR/café.sas", "x\n")
	if _, err := f.write(f.alice, "S/CSR/café.sas", "y\n"); err == nil {
		t.Fatal("adding a decomposed café.sas beside a composed one succeeded")
	}
}

// Access checks fold paths as the collision check does, so a restricted area
// cannot be reached, or its files' names learnt from a collision error,
// through a differently encoded spelling of its path.
func TestRestrictedAreaFoldsUnicode(t *testing.T) {
	f := setup(t)
	f.mustWrite(f.alice, "S/Ärzte/t.sas", "x\n")
	f.s.CreateArea(f.admin, Area{Path: "S/Ärzte", Kind: "effort", Title: "Ärzte"})
	f.s.SetAreaAccess(f.admin, "S/Ärzte", true, []string{"alice"})
	// Another spelling names the area already registered, not a second one.
	if err := f.s.CreateArea(f.admin, Area{Path: "S/A\u0308RZTE", Kind: "effort", Title: "Ärzte"}); err != nil {
		t.Fatal(err)
	}
	if as, _ := f.s.Areas(); len(as) != 1 {
		t.Fatalf("areas after registering another spelling: %+v", as)
	}
	b, _ := f.s.Access(f.bob)
	if b.Can("S/A\u0308RZTE/t.sas") {
		t.Fatal("a decomposed, upper-case spelling bypasses a restricted area")
	}
	if !b.MentionsRestricted("see s/a\u0308rzte/t.sas") {
		t.Fatal("a decomposed spelling of a restricted path is not recognised")
	}
}
