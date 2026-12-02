// Package blob is Willow's content addressed object store. Objects are
// immutable, named by the SHA-256 of their uncompressed bytes, and stored
// zlib compressed in a two level fan-out directory. Because an object can never
// change once written, any tier (server, cache, client) may cache it forever.
package blob

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/ryanbarlow97/willow/core"
)

type Store struct {
	root     string
	readOnly bool
}

// ErrReadOnly refuses to store an object in a store opened with
// OpenReadOnly.
var ErrReadOnly = errors.New("blob: the object store is open only to be read")

func Open(root string) (*Store, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	return &Store{root: root}, nil
}

// OpenReadOnly opens the object store in root, which must be there, to read
// and verify its objects: it stores none.
func OpenReadOnly(root string) (*Store, error) {
	if st, err := os.Stat(root); err != nil {
		return nil, err
	} else if !st.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", root)
	}
	return &Store{root: root, readOnly: true}, nil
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
	if s.readOnly {
		return "", ErrReadOnly
	}
	h := core.HashBytes(data)
	if s.Has(h) && s.Verify(h) == nil {
		// Another writer may still be flushing this object's directories.
		if err := s.syncChain(filepath.Dir(s.path(h))); err != nil {
			return "", err
		}
		return h, nil
	}
	if _, err := s.PutFrom(h, bytes.NewReader(data)); err != nil {
		return "", err
	}
	return h, nil
}

// PutFrom stores what r yields as the object want and returns its size. It
// holds none of it in memory: the bytes pass through the hash and the
// compressor into a temporary file, which becomes the object only if they
// hash to want. It is as durable as Put.
func (s *Store) PutFrom(want string, r io.Reader) (int64, error) {
	if s.readOnly {
		return 0, ErrReadOnly
	}
	if !core.IsHash(want) {
		return 0, core.BadRequest("invalid object id %q", want)
	}
	// Copied piece by piece, whatever r is: a reader that can write itself
	// out would hand over all it holds at once.
	r = struct{ io.Reader }{r}
	dst := s.path(want)
	dir := filepath.Dir(dst)
	// Made beside the fan-out directories, which content that turns out
	// not to be the object then never adds to.
	tmp, err := os.CreateTemp(s.root, ".tmp-*")
	if err != nil {
		return 0, err
	}
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	zw, err := zlib.NewWriterLevel(tmp, zlib.BestSpeed)
	if err != nil {
		return 0, err
	}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(sum, zw), r)
	if err != nil {
		return 0, err
	}
	if err := zw.Close(); err != nil {
		return 0, err
	}
	// What arrived is checked before the store is looked at, so content
	// that is not the object learns nothing about the object.
	if got := hex.EncodeToString(sum.Sum(nil)); got != want {
		return 0, core.BadRequest("content hash mismatch: expected %s, got %s", want, got)
	}
	// An object that is already there is kept only if it is still intact:
	// uploading the right bytes again repairs a damaged one.
	damaged := false
	if s.Has(want) {
		if s.Verify(want) == nil {
			// Another writer may still be flushing this object's directories.
			return n, s.syncChain(dir)
		}
		damaged = true
	}
	if err := tmp.Sync(); err != nil {
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, err
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		// A concurrent writer may have stored the same object first
		// (renaming over an existing file fails on Windows). A damaged
		// object that could not be replaced is still damaged.
		if !damaged && s.Has(want) {
			os.Remove(tmp.Name())
			ok = true
			return n, nil
		}
		return 0, err
	}
	ok = true
	if err := s.syncChain(dir); err != nil {
		return 0, err
	}
	return n, nil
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
	f, err := s.open(h)
	if err != nil {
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

func (s *Store) open(h string) (*os.File, error) {
	if !core.IsHash(h) {
		return nil, core.BadRequest("invalid object id %q", h)
	}
	f, err := os.Open(s.path(h))
	if os.IsNotExist(err) {
		return nil, core.NotFound("object %s not found", h)
	}
	return f, err
}

// check reads an object through once, without holding it, and returns its
// size if it still hashes to its name.
func check(f *os.File, h string) (int64, error) {
	zr, err := zlib.NewReader(f)
	if err != nil {
		return 0, fmt.Errorf("object %s corrupt: %w", h, err)
	}
	defer zr.Close()
	sum := sha256.New()
	n, err := io.Copy(sum, zr)
	if err != nil {
		return 0, fmt.Errorf("object %s corrupt: %w", h, err)
	}
	if hex.EncodeToString(sum.Sum(nil)) != h {
		return 0, fmt.Errorf("object %s content does not match its hash", h)
	}
	return n, nil
}

// Verify re-reads an object and checks it still hashes to its name.
func (s *Store) Verify(h string) error {
	f, err := s.open(h)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = check(f, h)
	return err
}

// Open returns an object's content as a stream, and its size, for content
// that need not be held in memory. Like Get it hands out nothing of a damaged
// object: the object is read through and checked before Open returns.
func (s *Store) Open(h string) (io.ReadCloser, int64, error) {
	f, err := s.open(h)
	if err != nil {
		return nil, 0, err
	}
	n, err := check(f, h)
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	var zr io.ReadCloser
	if err == nil {
		zr, err = zlib.NewReader(f)
	}
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return &object{zr, f}, n, nil
}

// object is an open object: the inflating reader and the file under it.
type object struct {
	io.ReadCloser
	f *os.File
}

func (o *object) Close() error {
	return errors.Join(o.ReadCloser.Close(), o.f.Close())
}
