package blob

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ryanbarlow97/willow/core"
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

// TestStreamsCheckWhatTheyCarry: PutFrom and Open move an object without
// holding it, and keep the promises of Put and Get. Content that does not
// hash to the name it was sent under is not stored and leaves nothing
// behind, a damaged object is replaced, and nothing of a damaged object is
// handed out.
func TestStreamsCheckWhatTheyCarry(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	want := "data adsl; set sdtm.dm; run;\n"
	h := core.HashBytes([]byte(want))
	files := func() (n int) {
		filepath.WalkDir(s.root, func(_ string, d os.DirEntry, _ error) error {
			if !d.IsDir() {
				n++
			}
			return nil
		})
		return n
	}

	if _, err := s.PutFrom(h, strings.NewReader("another program\n")); err == nil || !strings.Contains(err.Error(), "hash mismatch") {
		t.Fatalf("PutFrom of other content: %v", err)
	}
	if left, _ := os.ReadDir(s.root); s.Has(h) || len(left) != 0 {
		t.Fatalf("refused content left %d entries behind", len(left))
	}
	if n, err := s.PutFrom(h, strings.NewReader(want)); err != nil || n != int64(len(want)) {
		t.Fatalf("PutFrom = %d, %v", n, err)
	}
	if n, err := s.PutFrom(h, strings.NewReader(want)); err != nil || n != int64(len(want)) || files() != 1 {
		t.Fatalf("PutFrom of an object that is there = %d, %v, leaving %d files", n, err, files())
	}
	read := func() (string, int64, error) {
		obj, n, err := s.Open(h)
		if err != nil {
			return "", 0, err
		}
		defer obj.Close()
		b, err := io.ReadAll(obj)
		return string(b), n, err
	}
	if got, n, err := read(); err != nil || got != want || n != int64(len(want)) {
		t.Fatalf("Open = %q, %d, %v", got, n, err)
	}

	other, err := s.Put([]byte("another program\n"))
	if err != nil {
		t.Fatal(err)
	}
	swapped, err := os.ReadFile(s.path(other))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path(h), swapped, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _, err := read(); err == nil || !strings.Contains(err.Error(), "does not match its hash") {
		t.Fatalf("Open of a swapped object = %q, %v; want a hash mismatch", got, err)
	}
	if err := s.Verify(h); err == nil {
		t.Fatal("Verify passed a swapped object")
	}
	if _, err := s.PutFrom(h, strings.NewReader(want)); err != nil {
		t.Fatal(err)
	}
	if got, _, err := read(); err != nil || got != want {
		t.Fatalf("after the repair Open = %q, %v", got, err)
	}
	if _, _, err := s.Open(core.HashBytes([]byte("never stored"))); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("Open of an object that is not there: %v", err)
	}
}
