package api

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ryanbarlow97/willow/core"
	"github.com/ryanbarlow97/willow/store"
)

// made is a file of n bytes that is made as it is read, so that a test of
// what the server holds does not hold the file itself.
type made struct {
	left int64
	x    uint64
}

func (m *made) Read(p []byte) (int, error) {
	if m.left == 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > m.left {
		p = p[:m.left]
	}
	for i := range p {
		m.x ^= m.x << 13
		m.x ^= m.x >> 7
		m.x ^= m.x << 17
		p[i] = byte(m.x)
	}
	m.left -= int64(len(p))
	return len(p), nil
}

// sink is a response that keeps the hash and the size of its body only.
type sink struct {
	header http.Header
	code   int
	sum    hash.Hash
	n      int64
}

func (s *sink) Header() http.Header         { return s.header }
func (s *sink) WriteHeader(code int)        { s.code = code }
func (s *sink) Write(p []byte) (int, error) { s.n += int64(len(p)); return s.sum.Write(p) }

// allocated runs f and returns how many bytes it allocated.
func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// TestFilesAreNotHeldInMemory: a server stores an upload as it arrives and
// sends a download as it reads it. Held whole, a few large files moving at
// once would take the memory of the machine.
func TestFilesAreNotHeldInMemory(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	u, _ := s.CreateUser(nil, "alice", "Alice", "alice@example.org", "a-password", store.RoleProgrammer)
	tok, _ := s.IssueToken(u, "test", store.TokenTTLWeb)
	h := (&Server{Store: s}).Handler()

	const size = 48 << 20
	sum := sha256.New()
	io.Copy(sum, &made{left: size, x: 1})
	name := hex.EncodeToString(sum.Sum(nil))
	put := func(name string, body io.Reader) *httptest.ResponseRecorder {
		req := httptest.NewRequest("PUT", "/blobs/"+name, body)
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	var w *httptest.ResponseRecorder
	if got := allocated(func() { w = put(name, &made{left: size, x: 1}) }); got > size/4 {
		t.Errorf("an upload of %d MiB allocated %d MiB", size>>20, got>>20)
	}
	if w.Code != http.StatusNoContent {
		t.Fatalf("upload answered %d: %s", w.Code, w.Body)
	}
	// A commit makes the file readable to the one who asks for it.
	if _, err := s.Commit(u, store.CommitRequest{Message: "a large specification", Changes: []store.ChangeRequest{
		{Path: "S/spec.bin", Op: "add", Blob: name}}}); err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"/blobs/" + name, "/file?path=S/spec.bin"} {
		out := &sink{header: http.Header{}, sum: sha256.New()}
		req := httptest.NewRequest("GET", route, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		if got := allocated(func() { h.ServeHTTP(out, req) }); got > size/4 {
			t.Errorf("GET %s of %d MiB allocated %d MiB", route, size>>20, got>>20)
		}
		if out.n != size || hex.EncodeToString(out.sum.Sum(nil)) != name || out.header.Get("Content-Length") != "50331648" {
			t.Fatalf("GET %s: %d bytes, Content-Length %q, status %d", route, out.n, out.header.Get("Content-Length"), out.code)
		}
	}

	// A damaged object is an error, and is not sent with the headers of a
	// file, which would have a client keep the answer for a year.
	other := core.HashBytes([]byte("not what is sent"))
	if _, err := s.Commit(u, store.CommitRequest{Message: "a second file", Changes: []store.ChangeRequest{
		{Path: "S/adsl.sas", Op: "add", Blob: mustPut(t, s, u, "data adsl; run;\n")}}}); err != nil {
		t.Fatal(err)
	}
	small := core.HashBytes([]byte("data adsl; run;\n"))
	var objects []string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
		if d.Name() == small {
			objects = append(objects, p)
		}
		return nil
	})
	if len(objects) != 1 {
		t.Fatalf("found %d files for the object", len(objects))
	}
	if err := os.WriteFile(objects[0], []byte("not an object"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"/blobs/" + small, "/file?path=S/adsl.sas"} {
		req := httptest.NewRequest("GET", route, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusInternalServerError || w.Header().Get("Cache-Control") != "" || w.Header().Get("X-Willow-Blob") != "" || w.Header().Get("X-Willow-Rev") != "" {
			t.Errorf("GET %s of a damaged object answered %d with headers %v", route, w.Code, w.Header())
		}
	}

	// Content sent under a name it does not hash to is refused as before,
	// and what was written of it is cleared away.
	if w := put(other, strings.NewReader("data adsl; run;\n")); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "hash mismatch") {
		t.Fatalf("content under another name answered %d: %s", w.Code, w.Body)
	}
	if s.Blobs.Has(other) {
		t.Fatal("content was stored under a name it does not hash to")
	}
	filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
		if strings.HasPrefix(d.Name(), ".tmp-") {
			t.Errorf("left behind: %s", p)
		}
		return nil
	})
}

func mustPut(t *testing.T, s *store.Store, u *store.User, content string) string {
	t.Helper()
	h, err := s.PutContent(u, []byte(content))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// TestUploadStopsAtTheLimit: a file may be as large as the limit and no
// larger, and nothing is kept of one that is refused.
func TestUploadStopsAtTheLimit(t *testing.T) {
	blobLimit = 1 << 20
	t.Cleanup(func() { blobLimit = MaxBlobSize })
	dir := t.TempDir()
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	u, _ := s.CreateUser(nil, "alice", "Alice", "alice@example.org", "a-password", store.RoleProgrammer)
	tok, _ := s.IssueToken(u, "test", store.TokenTTLWeb)
	h := (&Server{Store: s}).Handler()
	put := func(size int64) (string, *httptest.ResponseRecorder) {
		sum := sha256.New()
		io.Copy(sum, &made{left: size, x: 1})
		name := hex.EncodeToString(sum.Sum(nil))
		req := httptest.NewRequest("PUT", "/blobs/"+name, &made{left: size, x: 1})
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return name, w
	}
	if name, w := put(1 << 20); w.Code != http.StatusNoContent || !s.Blobs.Has(name) {
		t.Fatalf("a file of exactly the limit answered %d: %s", w.Code, w.Body)
	}
	name, w := put(1<<20 + 1)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "file exceeds") {
		t.Fatalf("a file one byte over the limit answered %d: %s", w.Code, w.Body)
	}
	if s.Blobs.Has(name) {
		t.Fatal("a file over the limit was stored")
	}
	filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
		if strings.HasPrefix(d.Name(), ".tmp-") {
			t.Errorf("left behind: %s", p)
		}
		return nil
	})
}
