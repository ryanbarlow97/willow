package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	pathpkg "path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/ryanbarlow97/willow/core"
	"github.com/ryanbarlow97/willow/diff"
	"github.com/ryanbarlow97/willow/store"
)

const metaDir = ".willow"

// WSConfig is .willow/config.json.
type WSConfig struct {
	Server  string   `json:"server"`
	Root    string   `json:"root"`    // repository directory this workspace maps
	Include []string `json:"include"` // sparse: sub-directories (relative to root) to materialise; empty = all
	Rev     int64    `json:"rev"`     // revision of the last update
	// ExecBits records whether the workspace's file system keeps an
	// executable bit (see execBits); nil until first found.
	ExecBits *bool `json:"exec_bits,omitempty"`
}

// ManifestEntry records the server version a local file is based on.
type ManifestEntry struct {
	Blob    string `json:"blob"`
	Rev     int64  `json:"rev"` // the client's view of this file is known current as of this revision
	Size    int64  `json:"size"`
	MtimeNs int64  `json:"mtime_ns"`
	Exec    bool   `json:"exec,omitempty"` // the executable flag of the base version
}

type manifestFile struct {
	// WrittenNs is the clock of the file system that holds the workspace
	// when the save began (Workspace.fsNow), if FSClock is set. Older
	// versions of wlw wrote this machine's clock here, without FSClock.
	WrittenNs int64                    `json:"written_ns"`
	FSClock   bool                     `json:"fs_clock"`
	Files     map[string]ManifestEntry `json:"files"`
}

type Pending struct {
	Add    []string `json:"add"`
	Remove []string `json:"remove"`
	// Moves maps a renamed file's new path to the tracked path it was
	// renamed from (wlw mv). The manifest entry is kept under the new path.
	Moves map[string]string `json:"moves,omitempty"`
	// Exec holds executable flags set with wlw chmod where the file system
	// has no executable bit (Windows, some network shares); elsewhere the
	// file's own mode is the flag, as in git.
	Exec map[string]bool `json:"exec,omitempty"`
}

// Conflict is a file that changed both locally and on the server. The local
// bytes are never touched; the server version is kept under .willow/conflicts.
type Conflict struct {
	Path       string `json:"path"`
	Kind       string `json:"kind"` // modify: both changed; delete: deleted on server, changed locally; add: an untracked local file collides with a new server file
	ServerBlob string `json:"server_blob,omitempty"`
	ServerExec bool   `json:"server_exec,omitempty"` // the server version's executable flag
	ServerRev  int64  `json:"server_rev"`
	Copy       string `json:"copy,omitempty"` // server version, relative to the workspace
}

type Workspace struct {
	Dir       string
	Cfg       WSConfig
	Files     map[string]ManifestEntry
	Pending   Pending
	Conflicts map[string]Conflict
	writtenNs int64 // when the manifest was saved, on the file system's clock
	Remote    *Remote
	Cache     *Cache
	Username  string
	lock      *os.File // working copy lock, see wclock.go
	readOnly  bool     // no exclusive lock could be had: the state may be read, never saved
	// attrs is the repository's line-ending policy as of the last update,
	// kept in .willow/attributes (attrsText); nil means none.
	attrs     *core.Attributes
	attrsText string
	modes     *fsModes // what probeModes found, once per command
}

// ErrNotWorkspace is returned by FindWorkspace outside any workspace. Other
// errors (a busy or damaged workspace) must not be mistaken for it.
var ErrNotWorkspace = errors.New("not inside a Willow workspace (use 'wlw checkout')")

// FindWorkspace locates the workspace containing dir.
func FindWorkspace(dir string) (*Workspace, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for d := abs; ; d = filepath.Dir(d) {
		_, err := os.Stat(filepath.Join(d, metaDir, "config.json"))
		if err == nil {
			return LoadWorkspace(d)
		}
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return nil, fmt.Errorf("reading the workspace in %s: %w", d, err)
		}
		if filepath.Dir(d) == d {
			return nil, ErrNotWorkspace
		}
	}
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, b)
}

// writeFileAtomic replaces a workspace metadata file, synced to disk.
func writeFileAtomic(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".meta-*")
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(f.Name())
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(f.Name())
		return err
	}
	f.Close()
	// os.Rename replaces atomically on Unix and Windows alike.
	if err := os.Rename(f.Name(), path); err != nil {
		os.Remove(f.Name())
		return err
	}
	return nil
}

func LoadWorkspace(dir string) (*Workspace, error) {
	w := &Workspace{Dir: dir, Files: map[string]ManifestEntry{}, Conflicts: map[string]Conflict{}, Cache: OpenCache()}
	// Lock before reading, so the state read is the state this command saves
	// over. The lock is held until Close or the process exits.
	if err := w.acquire(); err != nil {
		return nil, err
	}
	if err := w.load(); err != nil {
		w.Close()
		return nil, err
	}
	return w, nil
}

func (w *Workspace) load() error {
	if err := readJSON(w.meta("config.json"), &w.Cfg); err != nil {
		return fmt.Errorf("reading workspace config: %w", err)
	}
	// Fail closed: losing the manifest, pending changes or conflicts would let
	// an unsafe commit or update through.
	var mf manifestFile
	if err := readJSON(w.meta("manifest.json"), &mf); err != nil {
		return fmt.Errorf("workspace state is damaged (%v); check out again", err)
	}
	if mf.Files == nil || w.Cfg.Server == "" {
		return errors.New("workspace state is damaged (empty manifest or configuration); check out again")
	}
	w.Files, w.writtenNs = mf.Files, mf.WrittenNs
	if !mf.FSClock {
		// Saved by an older wlw against this machine's clock, which says
		// nothing about file mtimes: every entry is racy until the next save.
		w.writtenNs = math.MinInt64 + int64(racyWindow)
	}
	if err := readJSON(w.meta("pending.json"), &w.Pending); err != nil {
		return fmt.Errorf("workspace state is damaged (%v); check out again", err)
	}
	if err := readJSON(w.meta("conflicts.json"), &w.Conflicts); err != nil {
		return fmt.Errorf("workspace state is damaged (%v); check out again", err)
	}
	if w.Conflicts == nil {
		w.Conflicts = map[string]Conflict{}
	}
	// A workspace from before line-ending policies has no attributes file:
	// no policy until its next update.
	if b, err := os.ReadFile(w.meta("attributes")); err == nil {
		w.setAttributes(string(b))
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("workspace state is damaged (%v); check out again", err)
	}
	w.Remote, w.Username = Connect(w.Cfg.Server)
	return nil
}

// setAttributes adopts a line-ending policy. One that does not parse is not
// applied (the server refuses to store one, so only an old repository can
// have one).
func (w *Workspace) setAttributes(text string) {
	w.attrsText = text
	w.attrs, _ = core.ParseAttributes([]byte(text))
}

func (w *Workspace) meta(name string) string { return filepath.Join(w.Dir, metaDir, name) }

// fsNow reads the clock of the file system that holds the workspace, as the
// mtime of a file created there. Like git, which takes its index's timestamp
// from stat of the index file (read-cache.c), wlw compares file mtimes only
// with this clock, never with its own, so a file server whose clock differs
// from this machine's cannot make an edit look clean.
func (w *Workspace) fsNow() (time.Time, error) {
	f, err := os.CreateTemp(filepath.Join(w.Dir, metaDir), ".clock-*")
	if err != nil {
		return time.Time{}, err
	}
	st, err := f.Stat()
	f.Close()
	os.Remove(f.Name())
	if err != nil {
		return time.Time{}, err
	}
	return st.ModTime(), nil
}

// beforeScan, when set, runs in Save before the racy entries are hashed.
var beforeScan func()

// writable refuses to change a workspace held only under the shared
// (read-only) lock. Every command that changes files, the server or the
// workspace state calls it before its first side effect.
func (w *Workspace) writable() error {
	if w.readOnly {
		return fmt.Errorf("%s is read-only (its lock file %s cannot be opened for writing), so wlw can only read it", w.Dir, w.meta("lock"))
	}
	return nil
}

func (w *Workspace) Save() error {
	if err := w.writable(); err != nil {
		return err
	}
	os.MkdirAll(filepath.Join(w.Dir, metaDir), 0o755)
	// Take the new timestamp before the scan, so an edit made during a long
	// scan is still racy against it.
	start, err := w.fsNow()
	if err != nil {
		return err
	}
	if beforeScan != nil {
		beforeScan()
	}
	w.smudgeRacy()
	w.writtenNs = start.UnixNano()
	sort.Strings(w.Pending.Add)
	sort.Strings(w.Pending.Remove)
	if err := writeFileAtomic(w.meta("attributes"), []byte(w.attrsText)); err != nil {
		return err
	}
	// The configuration, with the workspace revision, is written last, so a
	// save that fails part way never claims a revision the files lack.
	for _, f := range []struct {
		name string
		v    any
	}{
		{"manifest.json", manifestFile{WrittenNs: w.writtenNs, FSClock: true, Files: w.Files}},
		{"pending.json", w.Pending},
		{"conflicts.json", w.Conflicts},
		{"config.json", w.Cfg},
	} {
		if err := writeJSON(w.meta(f.name), f.v); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------- paths

func (w *Workspace) RepoPath(local string) string { return core.JoinPath(w.Cfg.Root, local) }

func (w *Workspace) LocalPath(repo string) (string, bool) {
	if w.Cfg.Root == "" {
		return repo, true
	}
	if !core.UnderPrefix(repo, w.Cfg.Root) || repo == w.Cfg.Root {
		return "", false
	}
	return strings.TrimPrefix(repo, w.Cfg.Root+"/"), true
}

func (w *Workspace) Abs(local string) string { return filepath.Join(w.Dir, filepath.FromSlash(local)) }

// Rel converts a command line argument (relative to the current directory) to
// a workspace-relative path ("" is the workspace root).
func (w *Workspace) Rel(arg string) (string, error) {
	abs, err := filepath.Abs(arg)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(w.Dir, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is outside the workspace", arg)
	}
	if rel == "." {
		return "", nil
	}
	return core.NormPath(filepath.ToSlash(rel))
}

func (w *Workspace) included(local string) bool {
	if len(w.Cfg.Include) == 0 {
		return true
	}
	for _, inc := range w.Cfg.Include {
		if core.UnderPrefix(local, inc) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- ignore rules

// DefaultIgnore keeps data and rendered outputs out of version control: they
// are tracked by hash through provenance records instead.
var DefaultIgnore = []string{
	"*.sas7bdat", "*.sas7bcat", "*.sas7bvew", "*.sas7bndx", "*.xpt", "*.rds", "*.rda", "*.RData", "*.parquet", "*.feather",
	"*.log", "*.lst", "*.rtf", "*.docx~", ".Rhistory", ".Rproj.user", "__pycache__", ".ipynb_checkpoints", ".DS_Store", "Thumbs.db", "~$*",
}

func (w *Workspace) ignorePatterns() []string {
	pats := append([]string{}, DefaultIgnore...)
	if b, err := os.ReadFile(filepath.Join(w.Dir, ".willowignore")); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
				pats = append(pats, l)
			}
		}
	}
	return pats
}

// ignored matches ignoring letter case, as git does with core.ignorecase (its
// default on Windows and macOS): SAS on Windows often writes ADSL.SAS7BDAT or
// RUN.LOG, and a dataset committed by accident can never be purged, because
// Willow's history cannot be rewritten. Repository paths may not differ only
// in case anyway (see checkNewPath in the store).
func ignored(pats []string, local string) bool {
	for _, p := range pats {
		if core.MatchPattern(p, local) {
			return true
		}
	}
	return false
}

// walkName turns a name read from a directory into the form Willow keys it
// by. macOS file systems hand names back decomposed (NFD) whatever form they
// were created in, so they are composed again, as git's
// core.precomposeUnicode does; elsewhere a name is exactly what is on disk.
func walkName(local string) string {
	if runtime.GOOS == "darwin" {
		return core.NFC(local)
	}
	return local
}

// ---------------------------------------------------------------- file state

// localState reads a file's state relative to its manifest entry. With
// verify=false a matching size and mtime is trusted, unless the mtime is close
// to when the manifest was written (a "racy" timestamp, common on network
// shares), in which case the content is hashed anyway. Commit, update and
// revert always pass verify=true: they never trust timestamps.
//
// The hash is of the content as the repository would store it (see
// repoContent), and a change of the executable flag counts as a change.
func (w *Workspace) localState(local string, m ManifestEntry, verify bool) (exists, modified bool, hash string, err error) {
	st, err := w.lstat(local)
	if errors.Is(err, fs.ErrNotExist) {
		return false, false, "", nil
	}
	if errors.Is(err, errLinkedParent) {
		return true, true, "", nil // never read through a linked directory
	}
	if err != nil {
		return false, false, "", err
	}
	if !st.Mode().IsRegular() {
		// Replaced by a symbolic link or a directory: changed, and never read
		// through (commit refuses it, see regularFile).
		return true, true, "", nil
	}
	execChanged := w.localExec(local, st, m.Exec) != m.Exec
	mt := st.ModTime().UnixNano()
	if !verify && !w.racy(mt) && st.Size() == m.Size && mt == m.MtimeNs {
		return true, execChanged, m.Blob, nil
	}
	b, err := os.ReadFile(w.Abs(local))
	if err != nil {
		return true, false, "", err
	}
	_, hash = w.repoContent(local, b, m.Blob)
	return true, hash != m.Blob || execChanged, hash, nil
}

// Unchanged reports whether a tracked file still holds the content it was
// checked out with. It compares content as the repository stores it, so a
// file the line-ending policy checks out with CRLF is unchanged, and it
// always reads the file: a signature or an output record must not rest on a
// timestamp. The executable flag is not content.
func (w *Workspace) Unchanged(local string) (bool, error) {
	m, tracked := w.Files[local]
	if !tracked {
		return false, fmt.Errorf("%s is not tracked", local)
	}
	exists, _, hash, err := w.localState(local, m, true)
	if err != nil {
		return false, err
	}
	if !exists {
		return false, fmt.Errorf("%s is missing; 'wlw revert %s' restores it", local, local)
	}
	return hash == m.Blob, nil
}

// repoContent converts a working file's bytes to what the repository stores
// under the line-ending policy, and hashes that. A file still byte for byte
// identical to its base version is that version, so content committed
// before the policy (with CRLF) is not reported as changed until edited.
//
// A file renamed from a path the policy did not normalise to one it does is
// the exception: the server stores it normalised under its new name.
func (w *Workspace) repoContent(local string, data []byte, base string) ([]byte, string) {
	from, moved := w.Pending.Moves[local]
	if h := core.HashBytes(data); h == base && !(moved && !w.attrs.Normalised(w.RepoPath(from), data)) {
		return data, h
	}
	out := w.attrs.ToRepo(w.RepoPath(local), data)
	return out, core.HashBytes(out)
}

// fsModes is what a workspace's file system does with permissions.
type fsModes struct {
	perm os.FileMode // a new file's permissions: 0666 less the umask
	exec bool        // whether an executable bit sticks (git's core.fileMode)
}

// probeModes finds, once per command, the permissions a new file gets
// here, as SVN does: it creates a file in .willow and reads its mode back,
// which honours the umask (and a default ACL). It also checks that an
// executable bit can be set and cleared, as git does when it creates a
// repository; Windows and many network shares cannot. ok is false if no file
// could be created (a read-only workspace).
func (w *Workspace) probeModes() (m fsModes, ok bool) {
	if w.modes != nil {
		return *w.modes, true
	}
	m = fsModes{perm: 0o644}
	os.MkdirAll(filepath.Join(w.Dir, metaDir), 0o755)
	f, err := os.CreateTemp(filepath.Join(w.Dir, metaDir), ".perm-*")
	if err != nil {
		return m, false
	}
	name := f.Name()
	f.Close()
	os.Remove(name)
	// CreateTemp uses 0600; the probe needs the 0666 a checkout asks for.
	g, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return m, false
	}
	if st, err := g.Stat(); err == nil {
		m.perm = st.Mode().Perm()
	}
	g.Close()
	if runtime.GOOS != "windows" && os.Chmod(name, m.perm|0o100) == nil {
		st1, err1 := os.Stat(name)
		err2 := os.Chmod(name, m.perm&^0o111)
		st2, err3 := os.Stat(name)
		m.exec = err1 == nil && err2 == nil && err3 == nil && st1.Mode()&0o100 != 0 && st2.Mode()&0o100 == 0
	}
	os.Remove(name)
	w.modes = &m
	return m, true
}

// execBits reports whether this workspace's file system keeps an executable
// bit. Like git's core.fileMode it is found once and kept in the workspace
// configuration, so commands that only read (status, diff) create nothing.
// Where that is not yet known and cannot be found out, the bit is trusted
// everywhere but on Windows.
func (w *Workspace) execBits() bool {
	if w.Cfg.ExecBits == nil {
		m, ok := w.probeModes()
		if !ok {
			return runtime.GOOS != "windows"
		}
		w.Cfg.ExecBits = &m.exec
	}
	return *w.Cfg.ExecBits
}

// defaultPerm is the permissions a new file gets here: 0666 less the umask.
func (w *Workspace) defaultPerm() os.FileMode {
	m, _ := w.probeModes()
	return m.perm
}

// localExec reports a working file's executable flag: its owner executable
// bit where the file system keeps one, otherwise the flag set with wlw chmod,
// or else the base version's flag.
func (w *Workspace) localExec(local string, st fs.FileInfo, base bool) bool {
	if w.execBits() {
		return st.Mode()&0o100 != 0
	}
	if v, ok := w.Pending.Exec[local]; ok {
		return v
	}
	return base
}

// fileMode is the mode a checked-out file gets: the umask's default,
// read-only unless you hold the lock (svn:needs-lock), and executable where
// the read bits are if the version is (svn:executable).
func (w *Workspace) fileMode(writable, exec bool) os.FileMode {
	m := w.defaultPerm()
	if exec {
		m |= (m & 0o444) >> 2
	}
	if writable {
		m |= 0o200
	} else {
		m &^= 0o222
	}
	return m
}

// racyWindow allows for coarse file timestamps (2 seconds on FAT, and on some
// network shares).
const racyWindow = 2 * time.Second

// racy reports whether a file timestamp is too close to when the manifest was
// last written to prove the file has not changed since it was recorded. Both
// timestamps come from the same file system.
func (w *Workspace) racy(mtimeNs int64) bool {
	return mtimeNs >= w.writtenNs-int64(racyWindow)
}

// smudgeRacy solves git's "racy git" problem (see git's
// Documentation/technical/racy-git.adoc and ce_smudge_racily_clean_entry in
// read-cache.c). A file edited within the same timestamp tick as it was
// recorded keeps the recorded size and mtime, so once a later Save moves the
// racy window past it, 'wlw status' would trust the stale stat data and call
// it clean forever. Before each Save, every entry that was racy against the
// previous Save and still matches its recorded stat data is hashed; if the
// content differs, its size is smudged to -1 so that it never matches a stat
// again until it is recorded afresh.
func (w *Workspace) smudgeRacy() {
	if w.writtenNs == 0 {
		return // nothing was saved yet: no stat data to have gone stale
	}
	for local, m := range w.Files {
		if m.Size < 0 || !w.racy(m.MtimeNs) {
			continue
		}
		st, err := w.lstat(local)
		if err != nil || !st.Mode().IsRegular() || st.Size() != m.Size || st.ModTime().UnixNano() != m.MtimeNs {
			continue // the stat data already shows the change
		}
		b, err := os.ReadFile(w.Abs(local))
		if err == nil {
			_, h := w.repoContent(local, b, m.Blob) // as status compares it
			if h == m.Blob {
				continue
			}
		}
		m.Size = -1
		w.Files[local] = m
	}
}

func (w *Workspace) record(local, blob string, rev int64, exec bool) {
	delete(w.Pending.Exec, local)
	m := ManifestEntry{Blob: blob, Rev: rev, Size: -1, Exec: exec}
	if st, err := w.lstat(local); err == nil && st.Mode().IsRegular() {
		m.Size, m.MtimeNs = st.Size(), st.ModTime().UnixNano()
	}
	w.Files[local] = m
}

// regularFile refuses anything but a plain file. Git records a symbolic link
// as a link and SVN as svn:special; Willow does neither, because links do not
// work on the Windows desktops a team shares code with, and reading through a
// link would commit whatever it points at, even a file outside the workspace.
func (w *Workspace) regularFile(local string) error {
	st, err := w.lstat(local)
	if errors.Is(err, errLinkedParent) {
		return fmt.Errorf("%s is inside a symbolically linked directory; Willow tracks only regular files in real directories", local)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", local, err)
	}
	switch {
	case st.Mode()&os.ModeSymlink != 0:
		if _, tracked := w.Files[local]; tracked {
			return fmt.Errorf("%s has been replaced by a symbolic link; delete the link, then 'wlw revert %s' restores the file", local, local)
		}
		return fmt.Errorf("%s is a symbolic link; Willow tracks only regular files (copy the file itself, or ignore the link)", local)
	case !st.Mode().IsRegular():
		return fmt.Errorf("%s is not a regular file", local)
	}
	return nil
}

// errLinkedParent reports a path whose parent directory is a symbolic link.
var errLinkedParent = errors.New("a parent directory is a symbolic link")

// lstat is os.Lstat that also refuses to pass through a symbolically linked
// directory inside the workspace, which os.Lstat would follow.
func (w *Workspace) lstat(local string) (fs.FileInfo, error) {
	for i := strings.IndexByte(local, '/'); i >= 0; {
		st, err := os.Lstat(w.Abs(local[:i]))
		if err != nil {
			return nil, err
		}
		// Go reports a Windows directory junction as ModeIrregular without
		// ModeDir; a OneDrive or other cloud-file directory keeps ModeDir.
		if st.Mode()&os.ModeSymlink != 0 || (st.Mode()&os.ModeIrregular != 0 && !st.IsDir()) {
			return nil, errLinkedParent
		}
		j := strings.IndexByte(local[i+1:], '/')
		if j < 0 {
			break
		}
		i += 1 + j
	}
	return os.Lstat(w.Abs(local))
}

// confined resolves abs's parent directory through symlinks and checks it is
// still inside the workspace, so a planted symlink cannot redirect a write.
func (w *Workspace) confined(abs string) error {
	root, err := filepath.EvalSymlinks(w.Dir)
	if err != nil {
		return err
	}
	// Resolve the nearest existing ancestor, so a symlinked parent is caught
	// before any directory is created through it.
	dir := filepath.Dir(abs)
	for {
		if _, err := os.Lstat(dir); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("refusing to write %s: it resolves outside the workspace", abs)
	}
	if st, err := os.Lstat(abs); err == nil && st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to write %s: it is a symbolic link", abs)
	}
	return nil
}

// writeFile replaces a working file's content atomically, even if it is
// read-only: a private temporary file in the same directory is renamed over
// it, so a crash leaves either the old or the new content. data is the
// stored version: it is written with the line endings the policy gives this
// system, and with the mode fileMode gives it.
func (w *Workspace) writeFile(local string, data []byte, writable, exec bool) error {
	return w.writeRaw(local, w.attrs.ToWork(w.RepoPath(local), data, runtime.GOOS), w.fileMode(writable, exec))
}

// writeRaw is writeFile for bytes already in their working form, with the
// mode the file is to have.
func (w *Workspace) writeRaw(local string, data []byte, mode os.FileMode) error {
	abs := w.Abs(local)
	if err := w.confined(abs); err != nil {
		return err
	}
	// 0777, so directories get the umask's permissions, as files do.
	if err := os.MkdirAll(filepath.Dir(abs), 0o777); err != nil {
		return err
	}
	if err := w.confined(abs); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(abs), ".willow-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		os.Remove(tmp)
		return errors.Join(werr, cerr)
	}
	// Give the file its final permissions before it replaces the old one, so
	// a failure never leaves new bytes in place unrecorded (git also creates
	// a file with its final mode before moving it into place).
	if err := os.Chmod(tmp, mode); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, abs); err != nil {
		// Windows cannot rename over a read-only file: clear the flag and retry.
		os.Chmod(abs, 0o644)
		if err = os.Rename(tmp, abs); err != nil {
			os.Remove(tmp)
			return err
		}
	}
	return nil
}

// presenceBatch is the most paths sent in one /presence request.
const presenceBatch = 10000

func fileExists(abs string) bool { _, err := os.Lstat(abs); return err == nil }

// setWritable implements svn:needs-lock behaviour: a tracked file is only
// writable while you hold its lock, so SAS, RStudio or VS Code warn before you
// edit a program someone else owns. It checks the file is inside the
// workspace first, because chmod follows symbolic links.
func (w *Workspace) setWritable(local string, writable bool) error {
	abs := w.Abs(local)
	if err := w.confined(abs); err != nil {
		return err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return nil
	}
	// Only the write bits change: what the umask allows when writable, none
	// when read-only. The other bits stay as the umask and the executable
	// flag made them.
	mode := st.Mode().Perm()
	if writable {
		mode |= w.defaultPerm()&0o222 | 0o200
	} else {
		mode &^= 0o222
	}
	return os.Chmod(abs, mode)
}

// setExec sets or clears a working file's executable bits where its read
// bits are, as svn:executable does; where the file system has no executable
// bit it records the flag instead (see localExec).
func (w *Workspace) setExec(local string, exec bool) error {
	if !w.execBits() {
		if w.Pending.Exec == nil {
			w.Pending.Exec = map[string]bool{}
		}
		w.Pending.Exec[local] = exec
		return nil
	}
	abs := w.Abs(local)
	if err := w.confined(abs); err != nil {
		return err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return err
	}
	mode := st.Mode().Perm()
	if exec {
		mode |= (mode & 0o444) >> 2
	} else {
		mode &^= 0o111
	}
	return os.Chmod(abs, mode)
}

func (w *Workspace) myLocks() (map[string]bool, error) {
	var ls []store.Lock
	if err := w.Remote.Get("/locks", Q("path", w.Cfg.Root), &ls); err != nil {
		return nil, err
	}
	mine := map[string]bool{}
	for _, l := range ls {
		if l.Owner == w.Username {
			if local, ok := w.LocalPath(l.Path); ok {
				mine[local] = true
			}
		}
	}
	return mine, nil
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func remove(list []string, s string) []string {
	out := list[:0]
	for _, x := range list {
		if x != s {
			out = append(out, x)
		}
	}
	return out
}

// ---------------------------------------------------------------- status

type FileStatus struct {
	Path   string `json:"path"`
	Code   string `json:"code"`           // M modified, A added, D removed, R renamed, ! missing, ? untracked, C conflict
	From   string `json:"from,omitempty"` // for R: the path it was renamed from
	Locked bool   `json:"locked"`
}

// Status lists changed, missing, untracked and conflicted files.
func (w *Workspace) Status(verify bool) ([]FileStatus, error) {
	out := []FileStatus{}
	for local, m := range w.Files {
		if _, ok := w.Conflicts[local]; ok {
			continue
		}
		if contains(w.Pending.Remove, local) {
			out = append(out, FileStatus{Path: local, Code: "D"})
			continue
		}
		exists, mod, _, err := w.localState(local, m, verify)
		if err != nil {
			return nil, err
		}
		from, moved := w.Pending.Moves[local]
		switch {
		case !exists:
			out = append(out, FileStatus{Path: local, Code: "!", From: from})
		case moved:
			out = append(out, FileStatus{Path: local, Code: "R", From: from})
		case mod:
			out = append(out, FileStatus{Path: local, Code: "M"})
		}
	}
	for local := range w.Conflicts {
		out = append(out, FileStatus{Path: local, Code: "C"})
	}
	for _, local := range w.Pending.Add {
		if _, c := w.Conflicts[local]; !c {
			out = append(out, FileStatus{Path: local, Code: "A"})
		}
	}
	pats := w.ignorePatterns()
	err := filepath.WalkDir(w.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(w.Dir, p)
		local := walkName(filepath.ToSlash(rel))
		if local == "." {
			return nil
		}
		if d.IsDir() {
			if d.Name() == metaDir || ignored(pats, local) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".willow-") || ignored(pats, local) || !w.included(local) {
			return nil
		}
		if _, tracked := w.Files[local]; tracked || contains(w.Pending.Add, local) {
			return nil
		}
		if _, c := w.Conflicts[local]; !c {
			out = append(out, FileStatus{Path: local, Code: "?"})
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, err
}

// ---------------------------------------------------------------- update

type UpdateResult struct {
	Rev       int64    `json:"rev"`
	Updated   []string `json:"updated"`
	Added     []string `json:"added"`
	Removed   []string `json:"removed"`
	Conflicts []string `json:"conflicts"`
}

// Update brings the workspace to rev (0 = head). Local edits are never
// overwritten: if a file changed on both sides the server version is saved
// under .willow/conflicts and the file is marked conflicted. Files are only
// deleted when the server confirms they are absent at the new revision.
func (w *Workspace) Update(target int64) (res *UpdateResult, err error) {
	if err := w.writable(); err != nil {
		return nil, err
	}
	// Once files start changing on disk, record what was done even if a later
	// step fails (a full disk, a file held open on Windows, a dropped
	// connection), so the manifest never describes bytes that are gone. The
	// workspace revision only moves when the whole update succeeds.
	touched := false
	oldRev := w.Cfg.Rev
	defer func() {
		if err != nil && touched {
			w.Cfg.Rev = oldRev
			if serr := w.Save(); serr != nil {
				err = errors.Join(err, serr)
			}
		}
	}()
	var h struct {
		Rev int64 `json:"rev"`
	}
	if err := w.Remote.Get("/head", nil, &h); err != nil {
		return nil, err
	}
	if target < 0 || target > h.Rev {
		return nil, fmt.Errorf("revision r%d does not exist (head is r%d)", target, h.Rev)
	}
	if target == 0 {
		target = h.Rev // pin every include to the same revision
	}
	rev := target
	// The line-ending policy comes first: files are written with it.
	attrsText, err := w.fetchAttributes(target)
	if err != nil {
		return nil, err
	}
	prefixes := []string{w.Cfg.Root}
	if len(w.Cfg.Include) > 0 {
		prefixes = nil
		for _, inc := range w.Cfg.Include {
			prefixes = append(prefixes, w.RepoPath(inc))
		}
	}
	server := map[string]store.Entry{}
	for _, p := range prefixes {
		var tr struct {
			Rev     int64         `json:"rev"`
			Entries []store.Entry `json:"entries"`
		}
		if err := w.Remote.Get("/tree", Q("path", p, "rev", Rev(target)), &tr); err != nil {
			var we *core.Error
			if errors.As(err, &we) && we.Code == "not_found" && len(w.Cfg.Include) > 0 {
				continue // a sparse include that is absent or inaccessible
			}
			return nil, fmt.Errorf("listing //%s at r%d: %w", p, target, err)
		}
		for _, e := range tr.Entries {
			// History from before a path rule was added could still hold a
			// name this client must not write (WILLOW~1, say): refuse it
			// before touching anything.
			if _, err := core.MustFilePath(e.Path); err != nil {
				return nil, fmt.Errorf("the server lists a file this version of wlw will not write: %w", err)
			}
			if local, ok := w.LocalPath(e.Path); ok && w.included(local) {
				server[local] = e
			}
		}
	}
	// A file renamed here (wlw mv) is still at its old path on the server:
	// that entry is the file's, and nothing is written or deleted for it. If
	// the old path changed on the server, or the new one was taken, the
	// rename cannot simply be committed later, so nothing is touched. The
	// new path is taken under any spelling of it: the server has no two
	// names that differ only in letter case. Another spelling is free if
	// it is the rename's own source or a file removed here, which the
	// same commit takes away.
	var spelled map[string]string
	if len(w.Pending.Moves) > 0 {
		spelled = spellings(server)
	}
	for to, from := range w.Pending.Moves {
		e, ok := server[from]
		if !ok || e.Blob != w.Files[to].Blob || e.Exec != w.Files[to].Exec {
			return nil, fmt.Errorf("%s changed on the server after you renamed it to %s; rename it back with 'wlw mv %s %s', then update", from, to, to, from)
		}
		if name, taken := spelled[core.FoldPath(to)]; taken && (name == to || name != from && !contains(w.Pending.Remove, name)) {
			return nil, fmt.Errorf("%s was added on the server after you renamed %s to it; rename it back with 'wlw mv %s %s', then update", name, from, to, from)
		}
	}
	// Where letter case is not told apart, a file the server now lists
	// under another spelling of its name is this file, renamed. It is
	// renamed here before anything is compared, with what it holds, so
	// that everything below knows it by the server's name: an edited copy
	// follows the rename, and is not a deletion in conflict beside an
	// addition in conflict.
	respelt, err := w.followSpelling(server)
	touched = len(respelt) > 0
	if err != nil {
		return nil, err
	}
	for _, from := range w.Pending.Moves {
		delete(server, from)
	}
	// A tracked file missing from the listing is only deleted if the server
	// confirms it is absent at this revision; files that became inaccessible
	// (an area was restricted) are left alone.
	var gone []string
	for local := range w.Files {
		if _, moved := w.Pending.Moves[local]; moved {
			continue
		}
		if _, ok := server[local]; !ok && w.included(local) {
			gone = append(gone, w.RepoPath(local))
		}
	}
	absent := map[string]bool{}
	for len(gone) > 0 { // in batches the server accepts
		batch := gone
		if len(batch) > presenceBatch {
			batch = gone[:presenceBatch]
		}
		gone = gone[len(batch):]
		var pres map[string]string
		if err := w.Remote.Post("/presence", map[string]any{"paths": batch, "rev": target}, &pres); err != nil {
			return nil, err
		}
		for p, st := range pres {
			if st == "absent" {
				if local, ok := w.LocalPath(p); ok {
					absent[local] = true
				}
			}
		}
	}
	mine, err := w.myLocks()
	if err != nil {
		return nil, err
	}
	res = &UpdateResult{Rev: rev, Updated: []string{}, Added: []string{}, Removed: []string{}, Conflicts: []string{}}
	touched = true
	if err := w.changePolicy(attrsText); err != nil {
		return nil, err
	}
	for to := range w.Pending.Moves {
		m := w.Files[to]
		m.Rev = rev
		w.Files[to] = m
	}
	conflict := func(local, kind string, e *store.Entry) error {
		c := Conflict{Path: local, Kind: kind, ServerRev: rev}
		if e != nil {
			data, err := w.Remote.Blob(w.Cache, e.Blob)
			if err != nil {
				return err
			}
			c.ServerBlob, c.ServerExec = e.Blob, e.Exec
			c.Copy = filepath.ToSlash(filepath.Join(metaDir, "conflicts", filepath.FromSlash(local)+fmt.Sprintf(".r%d", rev)))
			abs := filepath.Join(w.Dir, filepath.FromSlash(c.Copy))
			if err := w.confined(abs); err != nil {
				return err
			}
			os.MkdirAll(filepath.Dir(abs), 0o755)
			if err := w.confined(abs); err != nil {
				return err
			}
			os.Chmod(abs, 0o644)
			if err := os.WriteFile(abs, data, 0o444); err != nil {
				return err
			}
		}
		w.Conflicts[local] = c
		res.Conflicts = append(res.Conflicts, local)
		return nil
	}

	// Pass 1: deletions first, so a path that changes from file to directory
	// (or changes letter case) is cleared before its replacement is written.
	for local, m := range w.Files {
		if !absent[local] {
			continue
		}
		if _, already := w.Conflicts[local]; already {
			continue
		}
		exists, modified, _, err := w.localState(local, m, true)
		if err != nil {
			return nil, err
		}
		pendingRemove := contains(w.Pending.Remove, local)
		if exists && modified && !pendingRemove {
			if err := conflict(local, "delete", nil); err != nil {
				return nil, err
			}
			continue
		}
		if exists && pendingRemove {
			// You removed this file here ('wlw rm' deletes it) and have
			// since written a file at its name. The server deleted the
			// file as well, so the removal is settled; what is there now
			// was written afterwards, and it stays, untracked.
			delete(w.Files, local)
			delete(w.Pending.Exec, local)
			w.Pending.Remove = remove(w.Pending.Remove, local)
			continue
		}
		// removeFile also clears directories left empty, even when the file
		// itself was already deleted locally.
		if err := w.removeFile(local); err != nil {
			return nil, err
		}
		delete(w.Files, local)
		delete(w.Pending.Exec, local)
		w.Pending.Remove = remove(w.Pending.Remove, local)
		res.Removed = append(res.Removed, local)
	}

	// Pass 2: additions and modifications.
	for local, e := range server {
		e := e
		if _, already := w.Conflicts[local]; already {
			continue
		}
		m, tracked := w.Files[local]
		if tracked && (m.Blob != e.Blob || m.Exec != e.Exec) && contains(w.Pending.Remove, local) {
			// You scheduled a delete, but the server has a newer version:
			// deleting it now would discard a change you have not seen.
			if err := conflict(local, "modify", &e); err != nil {
				return nil, err
			}
			continue
		}
		if tracked && m.Blob == e.Blob {
			if m.Exec != e.Exec {
				// Only the executable flag changed on the server: follow it,
				// unless you changed the flag here too.
				if st, err := w.lstat(local); err == nil && st.Mode().IsRegular() && w.localExec(local, st, m.Exec) == m.Exec {
					if err := w.setExec(local, e.Exec); err != nil {
						return nil, err
					}
					delete(w.Pending.Exec, local)
				}
				m.Exec = e.Exec
				res.Updated = append(res.Updated, local)
			} else if respelt[local] {
				res.Updated = append(res.Updated, local) // only renamed
			}
			m.Rev = rev
			w.Files[local] = m
			continue
		}
		state := func() (exists, modified bool, hash string, err error) {
			exists, modified, hash, err = w.localState(local, m, true)
			if exists && hash == e.Blob {
				modified = false // already identical to the server version
			} else if !tracked && exists {
				modified = true
			}
			return
		}
		exists, modified, hash, err := state()
		if err != nil {
			return nil, err
		}
		var data []byte
		if !(exists && modified) && (!exists || hash != e.Blob) {
			if data, err = w.Remote.Blob(w.Cache, e.Blob); err != nil {
				return nil, err
			}
			// The download took time. A file saved here meanwhile is a
			// local change like any other, so look at it again.
			if exists, modified, hash, err = state(); err != nil {
				return nil, err
			}
		}
		if exists && modified {
			if err := conflict(local, map[bool]string{true: "modify", false: "add"}[tracked], &e); err != nil {
				return nil, err
			}
			continue
		}
		// yourFlag is an executable flag you changed here: it stays, as a
		// local change against the new base.
		var yourFlag *bool
		if !exists || hash != e.Blob {
			if err := w.writeFile(local, data, mine[local], e.Exec); err != nil {
				return nil, err
			}
		} else if st, err := w.lstat(local); err == nil && st.Mode().IsRegular() {
			// The bytes are already the server's: only the flag is left.
			if cur := w.localExec(local, st, m.Exec); (tracked && cur != m.Exec) || contains(w.Pending.Add, local) {
				yourFlag = &cur
			} else if err := w.setExec(local, e.Exec); err != nil {
				return nil, err
			}
		}
		if tracked {
			res.Updated = append(res.Updated, local)
		} else {
			res.Added = append(res.Added, local)
		}
		w.Pending.Add = remove(w.Pending.Add, local)
		w.record(local, e.Blob, rev, e.Exec)
		if yourFlag != nil && !w.execBits() {
			w.setExec(local, *yourFlag)
		}
	}

	// Pass 3: a tracked file is writable exactly when you hold its lock.
	w.syncWritable(mine)
	w.Cfg.Rev = rev
	sort.Strings(res.Updated)
	sort.Strings(res.Added)
	sort.Strings(res.Removed)
	sort.Strings(res.Conflicts)
	touched = false // a failed final save is not retried
	return res, w.Save()
}

// changePolicy adopts a new line-ending policy. A file whose content is
// unchanged under the old policy is rewritten if the new one gives it other
// line endings, so a checkout the user never touched does not turn into
// local changes; files with local edits keep their bytes. The new policy is
// adopted only once every file is done, so a failure part way is retried
// from the old one.
func (w *Workspace) changePolicy(text string) error {
	if text == w.attrsText {
		return nil
	}
	old := w.attrs
	next, _ := core.ParseAttributes([]byte(text))
	for local, m := range w.Files {
		if _, c := w.Conflicts[local]; c || contains(w.Pending.Remove, local) {
			continue
		}
		rp := w.RepoPath(local)
		ot, oe := old.Lookup(rp)
		if nt, ne := next.Lookup(rp); ot == nt && oe == ne {
			continue
		}
		st, err := w.lstat(local)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errLinkedParent) || (err == nil && !st.Mode().IsRegular()) {
			continue // missing or replaced: nothing of ours to rewrite
		}
		if err != nil {
			return err // unreadable for now: keep the old policy and retry
		}
		// The file is read just before it is replaced, so an edit saved
		// meanwhile is kept. Its stored form comes from its own bytes: an
		// unedited file is its base version, as checked out or normalised.
		cur, err := os.ReadFile(w.Abs(local))
		if err != nil {
			return err
		}
		data := cur
		if core.HashBytes(data) != m.Blob {
			if data = old.ToRepo(rp, cur); core.HashBytes(data) != m.Blob {
				continue // edited
			}
		}
		want := next.ToWork(rp, data, runtime.GOOS)
		if string(cur) == string(want) {
			continue
		}
		// Only the bytes change: the file keeps the mode it has, with any
		// chmod of yours.
		if err := w.writeRaw(local, want, st.Mode().Perm()); err != nil {
			return err
		}
		if st, err := w.lstat(local); err == nil {
			m.Size, m.MtimeNs = st.Size(), st.ModTime().UnixNano()
			w.Files[local] = m
		}
	}
	w.setAttributes(text)
	return nil
}

// fetchAttributes reads the repository's line-ending policy as of rev (see
// core.AttributesFile); "" if there is none.
func (w *Workspace) fetchAttributes(rev int64) (string, error) {
	var e store.Entry
	if err := w.Remote.Get("/stat", Q("path", core.AttributesFile, "rev", Rev(rev)), &e); err != nil {
		var we *core.Error
		if errors.As(err, &we) && we.Code == "not_found" {
			return "", nil
		}
		return "", fmt.Errorf("reading the line-ending policy (%s): %w", core.AttributesFile, err)
	}
	data, err := w.Remote.Blob(w.Cache, e.Blob)
	return string(data), err
}

// followSpelling renames each tracked file the server lists under another
// spelling of its name, where the two spellings are one file here (letter
// case on Windows and macOS). A rename is recorded as soon as it is made,
// also when a later one fails, so that what the working copy knows by name
// is always spelled as it is on disk. It returns the new names of the files
// it renamed or set out to rename.
func (w *Workspace) followSpelling(server map[string]store.Entry) (renamed map[string]bool, err error) {
	renamed = map[string]bool{}
	var spelled map[string]string // the server's names, by what they fold to
	var dirs [][]string           // the directories renamed so far
	for _, key := range keys(w.Files) {
		local := key
		for _, dir := range dirs {
			local = under(dir, local)
		}
		if _, ok := server[local]; ok || !w.included(local) {
			continue
		}
		if _, moved := w.Pending.Moves[local]; moved {
			continue // not on the server under this name at all
		}
		if contains(w.Pending.Remove, key) {
			// Removed here, and so not renamed with its directory
			// either: a file at this name now is one written since,
			// which the usual rules below deal with.
			continue
		}
		if spelled == nil {
			spelled = spellings(server)
		}
		to, ok := spelled[core.FoldPath(local)]
		if _, tracked := w.Files[to]; !ok || tracked {
			continue
		}
		if one, err := w.oneFile(local, to); err != nil {
			return renamed, err
		} else if !one {
			continue
		}
		renamed[to] = true
		done, err := w.respell(local, to)
		for _, dir := range done {
			w.rekey(dir, renamed)
			local = under(dir, local)
		}
		dirs = append(dirs, done...)
		if err != nil {
			return renamed, err
		}
		if local != to {
			w.retrack(local, to)
		}
	}
	return renamed, nil
}

// spellings returns the server's names, by what they fold to.
func spellings(server map[string]store.Entry) map[string]string {
	spelled := make(map[string]string, len(server))
	for name := range server {
		spelled[core.FoldPath(name)] = name
	}
	return spelled
}

// oneFile reports whether local and to, two spellings of a name, are one
// file here under one entry. Where letter case is told apart they are two
// files, or two entries for one: hard links.
func (w *Workspace) oneFile(local, to string) (bool, error) {
	st, err := w.lstat(local)
	if err != nil || !st.Mode().IsRegular() {
		return false, nil
	}
	if other, err := w.lstat(to); err != nil || !os.SameFile(st, other) {
		return false, nil
	}
	// The entry may have the new spelling already, as a directory does
	// once a file in it was renamed.
	from, dst := strings.Split(local, "/"), strings.Split(to, "/")
	i := 0
	for i < len(dst)-1 && i < len(from)-1 && from[i] == dst[i] {
		i++
	}
	names, err := listed(w.Abs(strings.Join(dst[:i], "/")))
	if err != nil {
		return false, err
	}
	return !(names[from[i]] && names[dst[i]]), nil
}

// respell gives a working file another spelling of its name, one directory
// at a time, so the names on disk are the ones the repository has. It
// returns the directories it renamed, each as the names that lead to it.
func (w *Workspace) respell(local, to string) (dirs [][]string, err error) {
	from, dst := strings.Split(local, "/"), strings.Split(to, "/")
	for i := 0; i < len(dst) && i < len(from); i++ {
		if from[i] == dst[i] {
			continue
		}
		dir := w.Abs(strings.Join(dst[:i], "/"))
		old, new := filepath.Join(dir, from[i]), filepath.Join(dir, dst[i])
		if err := os.Rename(old, new); err != nil {
			return dirs, err
		}
		names, err := listed(dir)
		if err != nil {
			return dirs, err
		}
		if !names[dst[i]] {
			// Windows and macOS rename in one step. Linux with case
			// folding takes the two names for one entry and does
			// nothing, so there the entry goes by way of a third name.
			tmp := filepath.Join(dir, ".willow-respell-"+dst[i])
			if _, err := os.Lstat(tmp); err == nil {
				return dirs, fmt.Errorf("cannot rename %s: %s is in the way", old, tmp)
			}
			if err := os.Rename(old, tmp); err != nil {
				return dirs, err
			}
			if err := os.Rename(tmp, new); err != nil {
				if back := os.Rename(tmp, old); back != nil {
					return dirs, fmt.Errorf("%w; %s is now %s", err, old, tmp)
				}
				return dirs, err
			}
		}
		if i < len(dst)-1 {
			dirs = append(dirs, dst[:i+1])
		}
	}
	return dirs, nil
}

// under returns local with dir as the spelling of that directory, if local
// is in it, however local spelled it.
func under(dir []string, local string) string {
	parts := strings.Split(local, "/")
	if len(parts) <= len(dir) {
		return local
	}
	for i := range dir {
		if core.FoldPath(parts[i]) != core.FoldPath(dir[i]) {
			return local
		}
	}
	return strings.Join(append(slices.Clone(dir), parts[len(dir):]...), "/")
}

// rekey makes dir the spelling of that directory in everything the working
// copy records by name: tracked files, conflicts, flags, and what is
// scheduled to be added or renamed. A file scheduled for removal keeps the
// name it was removed under, which the usual rules then settle. The tracked
// files this gives another name are added to renamed.
func (w *Workspace) rekey(dir []string, renamed map[string]bool) {
	removed := make(map[string]bool, len(w.Pending.Remove))
	for _, l := range w.Pending.Remove {
		removed[l] = true
	}
	name := func(l string) string {
		if removed[l] {
			return l
		}
		return under(dir, l)
	}
	for _, l := range keys(w.Files) {
		if nl := name(l); nl != l {
			w.Files[nl] = w.Files[l]
			delete(w.Files, l)
			renamed[nl] = true
		}
	}
	for _, l := range keys(w.Conflicts) {
		if nl := name(l); nl != l {
			c := w.Conflicts[l]
			c.Path = nl
			w.Conflicts[nl] = c
			delete(w.Conflicts, l)
		}
	}
	for _, l := range keys(w.Pending.Exec) {
		if nl := name(l); nl != l {
			w.Pending.Exec[nl] = w.Pending.Exec[l]
			delete(w.Pending.Exec, l)
		}
	}
	for _, l := range keys(w.Pending.Moves) {
		if nl := name(l); nl != l {
			// A file renamed here to the old spelling of the name the
			// server has it under is no longer renamed.
			if from := w.Pending.Moves[l]; from != nl {
				w.Pending.Moves[nl] = from
			}
			delete(w.Pending.Moves, l)
		}
	}
	for i, l := range w.Pending.Add {
		w.Pending.Add[i] = under(dir, l)
	}
}

// retrack records a tracked file under another name.
func (w *Workspace) retrack(from, to string) {
	w.Files[to] = w.Files[from]
	delete(w.Files, from)
	if c, ok := w.Conflicts[from]; ok {
		c.Path = to
		w.Conflicts[to] = c
		delete(w.Conflicts, from)
	}
	if v, ok := w.Pending.Exec[from]; ok {
		w.Pending.Exec[to] = v
		delete(w.Pending.Exec, from)
	}
}

// listed returns the names in dir, as they are spelled there.
func listed(dir string) (map[string]bool, error) {
	ents, err := os.ReadDir(dir)
	names := make(map[string]bool, len(ents))
	for _, e := range ents {
		names[walkName(e.Name())] = true
	}
	return names, err
}

// removeFile deletes a working file (inside the workspace only) and then any
// directories it leaves empty, so a later file can take a directory's place.
func (w *Workspace) removeFile(local string) error {
	abs := w.Abs(local)
	if err := w.confined(abs); err != nil {
		return err
	}
	os.Chmod(abs, 0o644)
	if err := os.Remove(abs); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	root := filepath.Clean(w.Dir)
	for d := filepath.Dir(abs); d != root && strings.HasPrefix(d, root); d = filepath.Dir(d) {
		// Remove fails unless the directory is empty; a directory that is
		// already gone does not stop the sweep of its ancestors.
		if err := os.Remove(d); err != nil && !errors.Is(err, fs.ErrNotExist) {
			break
		}
	}
	return nil
}

// syncWritable makes clean tracked files writable if and only if mine says
// you hold their lock. Locally modified and renamed files are left alone.
func (w *Workspace) syncWritable(mine map[string]bool) {
	for local, m := range w.Files {
		if _, c := w.Conflicts[local]; c {
			continue
		}
		if _, moved := w.Pending.Moves[local]; moved {
			continue
		}
		if exists, modified, _, err := w.localState(local, m, false); err == nil && exists && !modified {
			w.setWritable(local, mine[local])
		}
	}
}

// Resolve settles a conflict. "theirs" takes the server version; "mine" keeps
// the local file and rebases it onto the server version, so the next commit
// replaces the server version with yours (after you have checked it).
func (w *Workspace) Resolve(local, mode string) error {
	if err := w.writable(); err != nil {
		return err
	}
	c, ok := w.Conflicts[local]
	if !ok {
		return fmt.Errorf("%s is not in conflict", local)
	}
	if _, err := w.lstat(local); errors.Is(err, errLinkedParent) {
		return w.regularFile(local)
	}
	switch mode {
	case "theirs":
		mine, err := w.myLocks()
		if err != nil {
			return err
		}
		if c.Kind == "delete" {
			if err := w.removeFile(local); err != nil {
				return err
			}
			delete(w.Files, local)
		} else {
			data, err := w.Remote.Blob(w.Cache, c.ServerBlob)
			if err != nil {
				return err
			}
			if contains(w.Pending.Remove, local) {
				// The server's file comes back where you removed one. The
				// name is looked at after the download, which took time.
				if err := w.nameFree(local); err != nil {
					return fmt.Errorf("%w; 'wlw resolve --mine %s' keeps your deletion", err, local)
				}
			}
			if err := w.writeFile(local, data, mine[local], c.ServerExec); err != nil {
				return err
			}
			w.record(local, c.ServerBlob, c.ServerRev, c.ServerExec)
		}
		w.Pending.Add = remove(w.Pending.Add, local)
		w.Pending.Remove = remove(w.Pending.Remove, local)
		delete(w.Pending.Exec, local)
	case "mine":
		// Keep the bytes, but the file is writable only if you hold its lock.
		mine, err := w.myLocks()
		if err != nil {
			return err
		}
		// A file you removed stays removed, and has no file to keep: one
		// at its name now was written since, or is another file that has
		// the name in another spelling, and neither is this one to make
		// read-only.
		if !contains(w.Pending.Remove, local) && (c.Kind != "delete" || fileExists(w.Abs(local))) {
			if err := w.setWritable(local, mine[local]); err != nil {
				return err
			}
		}
		if c.Kind == "delete" {
			delete(w.Files, local)
			if !contains(w.Pending.Add, local) {
				w.Pending.Add = append(w.Pending.Add, local)
			}
		} else {
			// base the local file on the server version; it will show as modified
			w.Files[local] = ManifestEntry{Blob: c.ServerBlob, Rev: c.ServerRev, Size: -1, Exec: c.ServerExec}
			w.Pending.Add = remove(w.Pending.Add, local)
		}
	default:
		return fmt.Errorf("resolve needs --mine or --theirs")
	}
	if c.Copy != "" {
		abs := filepath.Join(w.Dir, filepath.FromSlash(c.Copy))
		if err := w.confined(abs); err != nil {
			return err
		}
		os.Chmod(abs, 0o644)
		os.Remove(abs)
	}
	delete(w.Conflicts, local)
	return w.Save()
}

// ---------------------------------------------------------------- add, rm, revert

// Add schedules files for addition. A name that is not in Unicode
// normalisation form C (a decomposed é, as some Linux tools and copies from
// macOS write it) is renamed to it first, since the repository only takes
// NFC names; and a name that would open the same file as a tracked or added
// one on Windows or macOS (equal ignoring letter case or normalisation) is
// refused.
func (w *Workspace) Add(locals []string) ([]string, error) {
	if err := w.writable(); err != nil {
		return nil, err
	}
	pats := w.ignorePatterns()
	known := map[string]string{} // fold key → tracked or added path
	for local := range w.Files {
		if !contains(w.Pending.Remove, local) { // a name being deleted is free, as on the server
			known[core.FoldPath(local)] = local
		}
	}
	for _, local := range w.Pending.Add {
		known[core.FoldPath(local)] = local
	}
	var added []string
	for _, l := range locals {
		abs := w.Abs(l)
		st, err := w.lstat(l)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", l, err)
		}
		var files []string
		if st.IsDir() {
			filepath.WalkDir(abs, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				rel, _ := filepath.Rel(w.Dir, p)
				local := walkName(filepath.ToSlash(rel))
				if d.IsDir() {
					if d.Name() == metaDir || (local != l && ignored(pats, local)) {
						return filepath.SkipDir
					}
					return nil
				}
				if !ignored(pats, local) {
					files = append(files, local)
				}
				return nil
			})
		} else {
			files = []string{l} // an explicitly named file is added even if ignored
		}
		for _, f := range files {
			if err := w.regularFile(f); err != nil {
				return nil, err
			}
			// Everything is checked under the name the file will have,
			// before it is renamed to it.
			nf := core.NFC(f)
			if _, err := core.MustFilePath(w.RepoPath(nf)); err != nil {
				return nil, err
			}
			if other, ok := known[core.FoldPath(nf)]; ok && other != nf {
				return nil, fmt.Errorf("cannot add %s: it differs only in letter case or Unicode normalisation from %s, and Windows and macOS would open the same file for both", nf, other)
			}
			if to, ok := w.renamedTo(nf); ok && to != nf {
				return nil, fmt.Errorf("cannot add %s: it is the old name of %s; commit or revert that rename first", nf, to)
			}
			if _, err := w.composeName(f); err != nil {
				return nil, err
			}
			if _, tracked := w.Files[nf]; tracked {
				// Adding back a file scheduled for deletion keeps it, as 'git
				// add' after 'git rm' does ('svn add' makes it a replacement).
				if contains(w.Pending.Remove, nf) {
					w.Pending.Remove = remove(w.Pending.Remove, nf)
					known[core.FoldPath(nf)] = nf
				}
				continue
			}
			if contains(w.Pending.Add, nf) {
				continue
			}
			known[core.FoldPath(nf)] = nf
			w.Pending.Add = append(w.Pending.Add, nf)
			added = append(added, nf)
		}
	}
	return added, w.Save()
}

// renamedTo reports whether p is, ignoring case and normalisation, the old
// name of a file renamed here and not yet committed, and its new name. That
// name stays taken until then, so the rename can still be reverted. The
// rename's own new name is no exception to make here: after a rename that
// only changed letter case it is such a name, and callers allow it.
func (w *Workspace) renamedTo(p string) (string, bool) {
	for to, from := range w.Pending.Moves {
		if core.FoldPath(from) == core.FoldPath(p) {
			return to, true
		}
	}
	return "", false
}

// nameFree refuses to bring back local, a file removed here, when its name
// is no longer free. 'wlw rm' gave the name up, and Add and Move let another
// file take any spelling of it: where letter case is not told apart that
// file is the one a write to local replaces, and the edits in it were lost
// to 'wlw resolve --theirs' and 'wlw revert' of the removed file. The name
// is taken by a file tracked, renamed or added here that differs from local
// only in letter case or Unicode normalisation. That is asked of the names
// and not of the disk, on every file system: the repository holds one of the
// two, and a renamed file can sit in the removed one's directory, spelled as
// the removed one was. It is also taken by a file the file system has at
// local under another spelling of its name or of a directory's, tracked or
// not, which was written after the removal. A file spelled as local is the
// removed one written again, and is local's to replace.
func (w *Workspace) nameFree(local string) error {
	fold := core.FoldPath(local)
	for _, other := range append(keys(w.Files), w.Pending.Add...) {
		if other == local || contains(w.Pending.Remove, other) || core.FoldPath(other) != fold {
			continue
		}
		what := other
		if from, moved := w.Pending.Moves[other]; moved {
			what = fmt.Sprintf("%s (renamed from %s)", other, from)
		}
		// Reverting it is not offered: that discards the edits in a
		// renamed file, and leaves an added one where it is.
		return fmt.Errorf("cannot bring back %s: %s differs from it only in letter case or Unicode normalisation; rename it with 'wlw mv' first", local, what)
	}
	if _, err := w.lstat(local); err != nil {
		return nil // nothing is there to replace
	}
	// The path as the file system spells it, one directory at a time.
	parts := strings.Split(local, "/")
	there := make([]string, len(parts))
	for i, part := range parts {
		dir := w.Abs(strings.Join(parts[:i], "/"))
		names, err := listed(dir)
		if err != nil {
			return err
		}
		there[i] = part
		if names[part] {
			continue
		}
		// Some other name the file system takes for this one. A name that
		// folds to it is not always that: a directory on Windows can tell
		// letter case apart.
		there[i] = ""
		st, _ := os.Lstat(filepath.Join(dir, part))
		for name := range names {
			if core.FoldPath(name) != core.FoldPath(part) {
				continue
			}
			if other, err := os.Lstat(filepath.Join(dir, name)); err == nil && st != nil && os.SameFile(st, other) {
				there[i] = name
			}
		}
		if there[i] == "" {
			return fmt.Errorf("cannot bring back %s: another file is in its place; move it away first", local)
		}
	}
	if spelled := strings.Join(there, "/"); spelled != local {
		return fmt.Errorf("cannot bring back %s: %s is in its place, and the two names are one file here; move it away first", local, spelled)
	}
	return nil
}

// composeName renames a file whose name is not in NFC to its NFC form and
// returns the new name. Only the file's own name is changed: a directory
// with a decomposed name must be renamed by hand, since other files may be
// in it. On macOS the file system already treats both forms as one name.
func (w *Workspace) composeName(local string) (string, error) {
	nfc := core.NFC(local)
	if nfc == local || runtime.GOOS == "darwin" {
		return nfc, nil
	}
	dir, name := pathpkg.Split(local)
	if core.NFC(dir) != dir {
		return "", fmt.Errorf("cannot add %s: the directory %s is not named in Unicode normalisation form C; rename it (for example by retyping its name) and add again", local, strings.TrimSuffix(dir, "/"))
	}
	if fileExists(w.Abs(nfc)) {
		return "", fmt.Errorf("cannot add %s: its name is not in Unicode normalisation form C, and %s already exists", local, nfc)
	}
	if err := w.confined(w.Abs(nfc)); err != nil {
		return "", err
	}
	if err := os.Rename(w.Abs(local), w.Abs(dir+core.NFC(name))); err != nil {
		return "", err
	}
	fmt.Fprintf(os.Stderr, "wlw: renamed %s to its Unicode NFC form, the form the repository stores names in\n", local)
	return nfc, nil
}

// Remove deletes tracked files and schedules their removal. Like 'git rm' and
// 'svn delete', it refuses, before deleting anything, to throw away a file
// with uncommitted changes unless force is set.
func (w *Workspace) Remove(locals []string, force bool) error {
	if err := w.writable(); err != nil {
		return err
	}
	var dirty, uniq []string
	for _, l := range locals {
		if contains(uniq, l) {
			continue
		}
		uniq = append(uniq, l)
		if _, c := w.Conflicts[l]; c {
			return fmt.Errorf("%s is in conflict; run 'wlw resolve' first", l)
		}
		m, tracked := w.Files[l]
		if contains(w.Pending.Add, l) {
			continue
		}
		if !tracked {
			return fmt.Errorf("%s is not tracked", l)
		}
		// Never delete through a linked directory, even with --force: it
		// could be another file entirely. A directory that has taken the
		// file's place is not the file either.
		st, err := w.lstat(l)
		if errors.Is(err, errLinkedParent) {
			return w.regularFile(l)
		}
		if err == nil && st.IsDir() {
			return fmt.Errorf("%s is now a directory; move it away, then 'wlw rm %s' schedules the file's deletion", l, l)
		}
		if force {
			continue
		}
		exists, modified, _, err := w.localState(l, m, true)
		if err != nil {
			return err
		}
		if exists && modified {
			dirty = append(dirty, l)
		}
	}
	locals = uniq
	if len(dirty) > 0 {
		return fmt.Errorf("%s %s local changes that would be lost; commit or revert them, or use --force to delete anyway",
			strings.Join(dirty, ", "), map[bool]string{true: "has", false: "have"}[len(dirty) == 1])
	}
	var failed error
	for _, l := range locals {
		if contains(w.Pending.Add, l) {
			delete(w.Pending.Exec, l)
			w.Pending.Add = remove(w.Pending.Add, l)
			continue
		}
		if failed = w.removeFile(l); failed != nil {
			// The files deleted before this one are saved as scheduled
			// deletions, or 'wlw status' would show them as missing.
			break
		}
		delete(w.Pending.Exec, l)
		if from, moved := w.Pending.Moves[l]; moved {
			// Deleting a renamed file deletes the file it was renamed from.
			delete(w.Pending.Moves, l)
			w.Files[from] = w.Files[l]
			delete(w.Files, l)
			l = from
		}
		if !contains(w.Pending.Remove, l) {
			w.Pending.Remove = append(w.Pending.Remove, l)
		}
	}
	return errors.Join(failed, w.Save())
}

// renameObstructed reports what stops the rename of from to l being undone:
// something other than a file where the renamed file should be, or the old
// name in use again. The old name may exist as this same file (a rename that
// only changed letter case, on Windows or macOS).
func (w *Workspace) renameObstructed(l, from string) error {
	cur, curErr := os.Lstat(w.Abs(l))
	if curErr == nil && !cur.Mode().IsRegular() {
		return w.regularFile(l) // a directory or link took its place: never moved
	}
	if old, err := os.Lstat(w.Abs(from)); err == nil && (curErr != nil || !os.SameFile(old, cur)) {
		return fmt.Errorf("cannot revert the rename of %s to %s: %s exists again", from, l, from)
	}
	return nil
}

// Revert restores files to their base version and drops pending adds/removes.
func (w *Workspace) Revert(locals []string) (done []string, err error) {
	if err := w.writable(); err != nil {
		return nil, err
	}
	// What was undone before a failure is saved, so the workspace state
	// never describes a rename the disk no longer has.
	changed := false
	defer func() {
		if err != nil && changed {
			err = errors.Join(err, w.Save())
		}
	}()
	// Check every path before rewriting any.
	for _, l := range locals {
		// Reverting a conflicted file would restore the version from before
		// the update, and a later 'resolve --mine' would then commit it over
		// the server's change. git refuses too ("path is unmerged").
		if _, c := w.Conflicts[l]; c {
			return nil, fmt.Errorf("%s is in conflict; 'wlw resolve --theirs <path>' discards your version, 'wlw resolve --mine <path>' keeps it", l)
		}
		if _, tracked := w.Files[l]; !tracked {
			continue
		}
		if _, err := w.lstat(l); errors.Is(err, errLinkedParent) {
			return nil, w.regularFile(l)
		}
		if from, moved := w.Pending.Moves[l]; moved {
			if err := w.renameObstructed(l, from); err != nil {
				return nil, err
			}
		}
		if contains(w.Pending.Remove, l) {
			if err := w.nameFree(l); err != nil {
				return nil, err
			}
		}
	}
	mine, err := w.myLocks()
	if err != nil {
		return nil, err
	}
	for _, l := range locals {
		if contains(w.Pending.Add, l) {
			w.Pending.Add = remove(w.Pending.Add, l)
			delete(w.Pending.Exec, l)
			changed = true
			done = append(done, l)
			continue
		}
		m, tracked := w.Files[l]
		if !tracked {
			continue
		}
		if from, moved := w.Pending.Moves[l]; moved {
			// Undo the rename: the base version goes back to its old path.
			// The old name may exist only as this same file (a rename that
			// changed letter case, on Windows or macOS).
			// The download comes first, so nothing slow sits between
			// looking at the two names and renaming.
			data, err := w.Remote.Blob(w.Cache, m.Blob)
			if err != nil {
				return done, err
			}
			if err := w.renameObstructed(l, from); err != nil {
				return done, err
			}
			if err := w.confined(w.Abs(from)); err != nil {
				return done, err
			}
			if fileExists(w.Abs(l)) {
				// Rename back first, so the old spelling is what is on disk.
				if err := os.MkdirAll(filepath.Dir(w.Abs(from)), 0o777); err != nil {
					return done, err
				}
				if err := os.Rename(w.Abs(l), w.Abs(from)); err != nil {
					return done, err
				}
			}
			// The file has its old name again: record that before restoring
			// its content, so if that fails the revert can be run again.
			delete(w.Pending.Moves, l)
			delete(w.Pending.Exec, l)
			delete(w.Files, l)
			m.Size = -1
			w.Files[from] = m
			changed = true
			if err := w.writeFile(from, data, mine[from], m.Exec); err != nil {
				return done, err
			}
			if core.FoldPath(pathpkg.Dir(l)) != core.FoldPath(pathpkg.Dir(from)) {
				w.removeFile(l) // sweeps the directories the rename left empty
			}
			w.record(from, m.Blob, m.Rev, m.Exec)
			done = append(done, l)
			continue
		}
		exists, modified, _, err := w.localState(l, m, true)
		if err != nil {
			return done, err
		}
		if !exists || modified || contains(w.Pending.Remove, l) {
			data, err := w.Remote.Blob(w.Cache, m.Blob)
			if err != nil {
				return done, err
			}
			if contains(w.Pending.Remove, l) {
				// Looked at again: the download took time.
				if err := w.nameFree(l); err != nil {
					return done, err
				}
			}
			if err := w.writeFile(l, data, mine[l], m.Exec); err != nil {
				return done, err
			}
			w.record(l, m.Blob, m.Rev, m.Exec)
			w.Pending.Remove = remove(w.Pending.Remove, l)
			changed = true
			done = append(done, l)
		}
	}
	changed = false // the save below is the only one
	return done, w.Save()
}

// ---------------------------------------------------------------- commit

// selected reports whether local is covered by the path filters (none = all).
func selected(filters []string, local string) bool {
	if len(filters) == 0 {
		return true
	}
	for _, f := range filters {
		if core.UnderPrefix(local, f) {
			return true
		}
	}
	return false
}

// Commit sends local changes to the server, which creates the changeset.
func (w *Workspace) Commit(message string, filters []string, release bool) (*store.CommitResult, error) {
	if err := w.writable(); err != nil {
		return nil, err
	}
	for local := range w.Conflicts {
		if selected(filters, local) {
			return nil, fmt.Errorf("%s is in conflict; run 'wlw resolve' first", local)
		}
	}
	contents := map[string][]byte{}
	var changes []store.ChangeRequest
	var locals []string
	// read returns a file's content as the repository stores it, and its
	// executable flag.
	read := func(local, base string, baseExec bool) ([]byte, string, bool, error) {
		if err := w.regularFile(local); err != nil {
			return nil, "", false, err
		}
		data, err := os.ReadFile(w.Abs(local))
		if err != nil {
			return nil, "", false, fmt.Errorf("%s: %w", local, err)
		}
		st, err := w.lstat(local)
		if err != nil {
			return nil, "", false, err
		}
		data, h := w.repoContent(local, data, base)
		return data, h, w.localExec(local, st, baseExec), nil
	}
	for local, m := range w.Files {
		from, moved := w.Pending.Moves[local]
		if !selected(filters, local) && !(moved && selected(filters, from)) {
			continue
		}
		if contains(w.Pending.Remove, local) {
			changes = append(changes, store.ChangeRequest{Path: w.RepoPath(local), Op: "delete", BaseRev: m.Rev, BaseBlob: m.Blob})
			locals = append(locals, local)
			continue
		}
		exists, modified, hash, err := w.localState(local, m, true)
		if err != nil {
			return nil, err
		}
		if !exists {
			return nil, fmt.Errorf("%s is missing; use 'wlw rm' to delete it or 'wlw revert' to restore it", local)
		}
		if !modified && !moved {
			continue
		}
		data, h, exec, err := read(local, m.Blob, m.Exec)
		if err != nil {
			return nil, err
		}
		if h != hash {
			return nil, fmt.Errorf("%s changed while committing; try again", local)
		}
		contents[hash] = data
		ch := store.ChangeRequest{Path: w.RepoPath(local), Op: "modify", Blob: hash, BaseRev: m.Rev, BaseBlob: m.Blob, Exec: &exec}
		if moved {
			ch.Op, ch.From = "move", w.RepoPath(from)
		}
		changes = append(changes, ch)
		locals = append(locals, local)
	}
	for _, local := range w.Pending.Add {
		if !selected(filters, local) {
			continue
		}
		data, h, exec, err := read(local, "", false)
		if err != nil {
			return nil, err
		}
		contents[h] = data
		changes = append(changes, store.ChangeRequest{Path: w.RepoPath(local), Op: "add", Blob: h, BaseRev: w.Cfg.Rev, Exec: &exec})
		locals = append(locals, local)
	}
	if len(changes) == 0 {
		return nil, errors.New("nothing to commit")
	}
	if err := w.Remote.Upload(w.Cache, contents); err != nil {
		return nil, err
	}
	var res store.CommitResult
	if err := w.Remote.Post("/commit", store.CommitRequest{Message: message, Changes: changes, ReleaseLocks: release}, &res); err != nil {
		return nil, err
	}
	rev := res.Changeset.Rev
	// With --release the server has handed the locks back. Otherwise, if the
	// lock list cannot be read, leave permissions alone rather than make
	// files read-only whose lock you still hold.
	var mine map[string]bool
	var lockErr error
	if !release {
		mine, lockErr = w.myLocks()
	}
	byRepo := map[string]store.FileChange{}
	policyChanged := false
	for _, fc := range res.Changeset.Changes {
		byRepo[fc.Path] = fc
		policyChanged = policyChanged || fc.Path == core.AttributesFile
	}
	for i, ch := range changes {
		local := locals[i]
		fc, landed := byRepo[ch.Path]
		switch {
		case ch.Op == "delete":
			delete(w.Files, local)
			w.Pending.Remove = remove(w.Pending.Remove, local)
		case landed:
			w.record(local, fc.Blob, rev, fc.Exec)
			w.Pending.Add = remove(w.Pending.Add, local)
			delete(w.Pending.Moves, local)
			switch {
			case release:
				w.setWritable(local, false) // the server released the lock
			case lockErr == nil:
				w.setWritable(local, mine[local])
			}
		}
	}
	if policyChanged {
		// The policy just committed is the repository's from this revision
		// on, so the next commit from here must already follow it.
		text, err := w.fetchAttributes(rev)
		if err == nil {
			err = w.changePolicy(text)
		}
		if err != nil {
			return &res, errors.Join(fmt.Errorf("committed r%d, but its line-ending policy could not be applied to this working copy (run 'wlw update'): %w", rev, err), w.Save())
		}
	}
	return &res, w.Save()
}

// ---------------------------------------------------------------- locks

// serverName is the path the server knows a working file by: for a file
// renamed here and not yet committed, the path it was renamed from, which is
// the one to lock (the commit moves the lock to the new path).
func (w *Workspace) serverName(local string) string {
	if from, moved := w.Pending.Moves[local]; moved {
		return from
	}
	return local
}

// spelling returns the name a file is tracked under when local names it in
// another letter case or Unicode form. On a Windows desktop "ADAM/adsl.sas"
// opens adam/adsl.sas, so a lock asked for by one name is a lock on the
// other; a name that matches no tracked file is returned as it is.
func (w *Workspace) spelling(local string) string {
	if _, tracked := w.Files[local]; tracked {
		return local
	}
	if _, moved := w.Pending.Moves[local]; moved {
		return local
	}
	fold := core.FoldPath(local)
	for l := range w.Files {
		if core.FoldPath(l) == fold {
			return l
		}
	}
	return local
}

func (w *Workspace) Lock(locals []string, comment string) ([]store.Lock, error) {
	if err := w.writable(); err != nil {
		return nil, err
	}
	locals = slices.Clone(locals)
	for i, l := range locals {
		locals[i] = w.spelling(l)
	}
	req := store.LockRequest{Comment: comment, Bases: map[string]string{}}
	for _, l := range locals {
		rp := w.RepoPath(w.serverName(l))
		req.Paths = append(req.Paths, rp)
		req.Bases[rp] = w.Files[l].Blob // "" for files not yet tracked
	}
	// Refuse before asking the server, so a file outside the workspace never
	// leaves a lock behind that the caller believes failed.
	for _, l := range locals {
		if err := w.confined(w.Abs(l)); err != nil {
			return nil, err
		}
	}
	var ls []store.Lock
	if err := w.Remote.Post("/locks", req, &ls); err != nil {
		return nil, err
	}
	var failed []string
	for _, l := range locals {
		if err := w.setWritable(l, true); err != nil {
			failed = append(failed, fmt.Sprintf("%s (%v)", l, err))
		}
	}
	if len(failed) > 0 {
		return ls, fmt.Errorf("the lock is held, but these files could not be made writable: %s", strings.Join(failed, "; "))
	}
	return ls, nil
}

func (w *Workspace) Unlock(locals []string, force bool, reason string) error {
	if err := w.writable(); err != nil {
		return err
	}
	req := store.LockRequest{Force: force, Reason: reason}
	locals = slices.Clone(locals)
	var held map[string]bool
	for i, l := range locals {
		locals[i] = w.spelling(l)
		rp := w.RepoPath(w.serverName(locals[i]))
		if locals[i] != l {
			// Willow 0.1.0 locked the name as it was typed. Such a lock is
			// released under that name, when the tracked name has none.
			if held == nil {
				var ls []store.Lock
				if err := w.Remote.Get("/locks", Q("path", w.Cfg.Root), &ls); err != nil {
					return err
				}
				held = map[string]bool{}
				for _, k := range ls {
					held[k.Path] = true
				}
			}
			if typed := w.RepoPath(l); held[typed] && !held[rp] {
				rp = typed
			}
		}
		req.Paths = append(req.Paths, rp)
	}
	if err := w.Remote.Post("/locks/release", req, nil); err != nil {
		return err
	}
	for _, l := range locals {
		if _, tracked := w.Files[l]; tracked {
			w.setWritable(l, false)
		}
	}
	return nil
}

// ---------------------------------------------------------------- diff

// LocalDiff renders unified diffs of local changes against their base
// versions, comparing content as the repository would store it, and notes
// executable flag changes.
func (w *Workspace) LocalDiff(filters []string) (string, error) {
	sts, err := w.Status(true)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	for _, st := range sts {
		if !selected(filters, st.Path) && !(st.From != "" && selected(filters, st.From)) {
			continue
		}
		changed := st.Code == "M" || st.Code == "A" || st.Code == "R"
		var old, cur []byte
		if changed {
			if err := w.regularFile(st.Path); err != nil {
				return "", err
			}
		}
		m := w.Files[st.Path]
		switch st.Code {
		case "M", "R", "D", "!":
			if old, err = w.Remote.Blob(w.Cache, m.Blob); err != nil {
				return "", err
			}
		case "A":
		default:
			continue
		}
		exec := m.Exec
		if changed {
			if cur, err = os.ReadFile(w.Abs(st.Path)); err != nil {
				return "", err
			}
			cur, _ = w.repoContent(st.Path, cur, m.Blob)
			if fi, err := w.lstat(st.Path); err == nil {
				exec = w.localExec(st.Path, fi, m.Exec)
			}
		}
		base := fmt.Sprintf("%s (r%d)", st.Path, m.Rev)
		switch {
		case st.Code == "A":
			base = "/dev/null"
		case st.From != "":
			base = fmt.Sprintf("%s (r%d)", st.From, m.Rev)
			fmt.Fprintf(&sb, "# %s: renamed from %s\n", st.Path, st.From)
		}
		switch {
		case exec && (!m.Exec || st.Code == "A"):
			fmt.Fprintf(&sb, "# %s: now executable\n", st.Path)
		case !exec && m.Exec && changed:
			fmt.Fprintf(&sb, "# %s: no longer executable\n", st.Path)
		}
		sb.WriteString(diff.Unified(base, st.Path+" (working copy)", old, cur))
	}
	return sb.String(), nil
}

// ---------------------------------------------------------------- mv, chmod

// Move renames a tracked file, keeping its history: the commit records the
// new path as a copy of the old one plus a delete of the old one, as
// svn move does. Your lock moves with it when you commit.
func (w *Workspace) Move(from, to string) error {
	if err := w.writable(); err != nil {
		return err
	}
	if from == to {
		return fmt.Errorf("%s and %s are the same path", from, to)
	}
	if _, c := w.Conflicts[from]; c {
		return fmt.Errorf("%s is in conflict; run 'wlw resolve' first", from)
	}
	to = core.NFC(to)
	if _, err := core.MustFilePath(w.RepoPath(to)); err != nil {
		return err
	}
	if !w.included(to) {
		return fmt.Errorf("%s is outside this sparse workspace's includes", to)
	}
	if _, tracked := w.Files[to]; tracked || contains(w.Pending.Add, to) {
		return fmt.Errorf("%s is already tracked", to)
	}
	// The new name may already exist only as the same file, which is what a
	// rename that only changes letter case sees on Windows and macOS.
	if st, err := os.Lstat(w.Abs(to)); err == nil {
		if fst, err := os.Lstat(w.Abs(from)); err != nil || !os.SameFile(st, fst) {
			return fmt.Errorf("%s already exists", to)
		}
	}
	if other, ok := w.renamedTo(to); ok && other != from {
		return fmt.Errorf("cannot rename %s to %s: that is the old name of %s; commit or revert that rename first", from, to, other)
	}
	for _, other := range append(keys(w.Files), w.Pending.Add...) {
		if other != from && !contains(w.Pending.Remove, other) && core.FoldPath(other) == core.FoldPath(to) {
			return fmt.Errorf("cannot rename %s to %s: it differs only in letter case or Unicode normalisation from %s", from, to, other)
		}
	}
	m, tracked := w.Files[from]
	added := contains(w.Pending.Add, from)
	switch {
	case added:
	case !tracked:
		return fmt.Errorf("%s is not tracked", from)
	case contains(w.Pending.Remove, from):
		return fmt.Errorf("%s is scheduled for deletion; 'wlw revert %s' first", from, from)
	}
	if err := w.regularFile(from); err != nil {
		return err
	}
	if _, err := w.lstat(to); errors.Is(err, errLinkedParent) {
		return w.regularFile(to)
	}
	abs := w.Abs(to)
	if err := w.confined(abs); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o777); err != nil {
		return err
	}
	if err := w.confined(abs); err != nil {
		return err
	}
	if err := os.Rename(w.Abs(from), abs); err != nil {
		return err
	}
	if v, ok := w.Pending.Exec[from]; ok {
		delete(w.Pending.Exec, from)
		w.Pending.Exec[to] = v
	}
	if added {
		w.Pending.Add = append(remove(w.Pending.Add, from), to)
		return w.Save()
	}
	orig := from
	if o, ok := w.Pending.Moves[from]; ok {
		orig = o // renamed again before committing
		delete(w.Pending.Moves, from)
	}
	delete(w.Files, from)
	w.Files[to] = m
	if orig != to {
		if w.Pending.Moves == nil {
			w.Pending.Moves = map[string]string{}
		}
		w.Pending.Moves[to] = orig
	}
	return w.Save()
}

// Chmod sets or clears the executable flag of tracked or added files. Where
// the file system keeps an executable bit it changes the file's mode, as
// chmod +x does (and that is what wlw commits); elsewhere it records the
// flag for the next commit.
func (w *Workspace) Chmod(locals []string, exec bool) error {
	if err := w.writable(); err != nil {
		return err
	}
	for _, l := range locals {
		if _, tracked := w.Files[l]; !tracked && !contains(w.Pending.Add, l) {
			return fmt.Errorf("%s is not tracked (wlw add it first)", l)
		}
		if err := w.regularFile(l); err != nil {
			return err
		}
	}
	for _, l := range locals {
		if err := w.setExec(l, exec); err != nil {
			return err
		}
		if m, tracked := w.Files[l]; tracked && !w.execBits() && m.Exec == exec {
			delete(w.Pending.Exec, l) // back to the committed flag
		}
	}
	return w.Save()
}
