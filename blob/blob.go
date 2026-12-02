// Package blob is Willow's content addressed object store. Objects are
// immutable, named by the SHA-256 of their uncompressed bytes, and stored
// zlib compressed in a two level fan-out directory. Because an object can never
// change once written, any tier (server, cache, client) may cache it forever.
package blob

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/ryanbarlow97/willow/core"
)

type Store struct{ root string }

func Open(root string) (*Store, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	return &Store{root: root}, nil
}

func (s *Store) path(h string) string { return filepath.Join(s.root, h[:2], h[2:4], h) }

func (s *Store) Has(h string) bool {
	if !core.IsHash(h) {
		return false
	}
	_, err := os.Stat(s.path(h))
	return err == nil
}

// Put stores data and returns its hash. The object file and its directory
// entry are flushed to stable storage before Put returns, so a database commit
// that references the hash can never outlive the content after a crash.
func (s *Store) Put(data []byte) (string, error) {
	h := core.HashBytes(data)
	dst := s.path(h)
	dir := filepath.Dir(dst)
	// An object that is already there is kept only if it is still intact:
	// uploading the right bytes again repairs a damaged one.
	damaged := false
	if s.Has(h) {
		if _, err := s.Get(h); err == nil {
			// Another writer may still be flushing this object's directories.
			if err := s.syncChain(dir); err != nil {
				return "", err
			}
			return h, nil
		}
		damaged = true
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	zw, err := zlib.NewWriterLevel(&buf, zlib.BestSpeed)
	if err != nil {
		return "", err
	}
	if _, err := zw.Write(data); err != nil {
		return "", err
	}
	if err := zw.Close(); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		// A concurrent writer may have stored the same object first
		// (renaming over an existing file fails on Windows). A damaged
		// object that could not be replaced is still damaged.
		if !damaged && s.Has(h) {
			os.Remove(tmp.Name())
			ok = true
			return h, nil
		}
		return "", err
	}
	ok = true
	if err := s.syncChain(dir); err != nil {
		return "", err
	}
	return h, nil
}

// syncChain flushes an object's directory entry and the fan-out directories
// that may have just been created, so the path survives a crash.
func (s *Store) syncChain(dir string) error {
	for _, d := range []string{dir, filepath.Dir(dir), s.root} {
		if err := syncDir(d); err != nil {
			return fmt.Errorf("flushing %s: %w", d, err)
		}
	}
	return nil
}

// syncDir flushes a directory entry. Windows cannot open directories for
// syncing; NTFS journals directory updates itself.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// PutVerified stores data only if it hashes to want.
func (s *Store) PutVerified(want string, data []byte) error {
	if got := core.HashBytes(data); got != want {
		return core.BadRequest("content hash mismatch: expected %s, got %s", want, got)
	}
	_, err := s.Put(data)
	return err
}

// Get returns an object's content, and fails if it no longer hashes to its
// name: a damaged object is never handed out as the content it replaced.
func (s *Store) Get(h string) ([]byte, error) {
	if !core.IsHash(h) {
		return nil, core.BadRequest("invalid object id %q", h)
	}
	f, err := os.Open(s.path(h))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, core.NotFound("object %s not found", h)
		}
		return nil, err
	}
	defer f.Close()
	zr, err := zlib.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("object %s corrupt: %w", h, err)
	}
	defer zr.Close()
	data, err := io.ReadAll(zr)
	if err != nil {
		return nil, fmt.Errorf("object %s corrupt: %w", h, err)
	}
	if core.HashBytes(data) != h {
		return nil, fmt.Errorf("object %s content does not match its hash", h)
	}
	return data, nil
}

// Verify re-reads an object and checks it still hashes to its name.
func (s *Store) Verify(h string) error {
	_, err := s.Get(h)
	return err
}
