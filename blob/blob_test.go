package blob

import (
	"os"
	"strings"
	"testing"
)

// TestDamagedObjectIsRefusedAndRepaired: an object file that no longer holds
// the content it is named for is an error to read, never another file's
// content, and storing the right bytes again replaces it.
func TestDamagedObjectIsRefusedAndRepaired(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	want := []byte("data adsl; set sdtm.dm; run;\n")
	h, err := s.Put(want)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Put([]byte("another program\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(h); err != nil || string(got) != string(want) {
		t.Fatalf("Get = %q, %v", got, err)
	}

	// Replace the object with another valid object, as a restore from the
	// wrong backup or a disk fault would.
	swapped, err := os.ReadFile(s.path(other))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path(h), swapped, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(h); err == nil || !strings.Contains(err.Error(), "does not match its hash") {
		t.Fatalf("Get of a swapped object = %q, %v; want a hash mismatch", got, err)
	}
	if err := s.Verify(h); err == nil {
		t.Fatal("Verify passed a swapped object")
	}

	if _, err := s.Put(want); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(h); err != nil || string(got) != string(want) {
		t.Fatalf("after storing it again, Get = %q, %v", got, err)
	}

	// Truncated, so that it is not even a zlib stream.
	if err := os.WriteFile(s.path(h), swapped[:3], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(h); err == nil {
		t.Fatal("Get read a truncated object")
	}
	if err := s.PutVerified(h, want); err != nil {
		t.Fatal(err)
	}
	if err := s.Verify(h); err != nil {
		t.Fatal(err)
	}
}
