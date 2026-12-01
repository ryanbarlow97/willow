package client

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ryanbarlow97/willow/api"
	"github.com/ryanbarlow97/willow/store"
)

// failLockList makes practicesServer's GET /locks fail; lockListCalls counts
// those requests.
var (
	failLockList  atomic.Bool
	lockListCalls atomic.Int64
)

// practicesServer starts a store and API server with one programmer, alice,
// and returns alice's workspace on S/CSR holding one committed, unlocked file.
func practicesServer(t *testing.T) *Workspace {
	t.Helper()
	t.Setenv("WILLOW_CACHE_DIR", t.TempDir())
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.CreateUser(nil, "alice", "Alice Example", "alice@example.org", pw, store.RoleProgrammer); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h := http.StripPrefix("/api/v1", (&api.Server{Store: s}).Handler())
	mux.HandleFunc("/api/v1/", func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/api/v1/locks" {
			lockListCalls.Add(1)
			if failLockList.Load() {
				http.Error(rw, "unavailable", http.StatusServiceUnavailable)
				return
			}
		}
		h.ServeHTTP(rw, r)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Cleanup(func() { failLockList.Store(false) })
	w := newWorkspace(t, s, srv, "alice", "S/CSR")
	os.MkdirAll(filepath.Join(w.Dir, "tlf"), 0o755)
	os.WriteFile(filepath.Join(w.Dir, "tlf", "t_ae.sas"), []byte("proc freq; run;\n"), 0o644)
	if _, err := w.Add([]string{"tlf/t_ae.sas"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Commit("add t_ae", nil, false); err != nil {
		t.Fatal(err)
	}
	return w
}

// Like 'git rm' and 'svn delete', 'wlw rm' must not throw away uncommitted
// edits unless forced, and must check every path before deleting any.
func TestRemoveRefusesLocalChanges(t *testing.T) {
	w := practicesServer(t)
	clean := filepath.Join(w.Dir, "tlf", "t_clean.sas")
	os.WriteFile(clean, []byte("data x; run;\n"), 0o644)
	w.Add([]string{"tlf/t_clean.sas"})
	if _, err := w.Commit("add t_clean", nil, false); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(w.Dir, "tlf", "t_ae.sas")
	os.Chmod(p, 0o644)
	os.WriteFile(p, []byte("proc freq; tables aesoc; run;\n"), 0o644)

	err := w.Remove([]string{"tlf/t_clean.sas", "tlf/t_ae.sas"}, false)
	if err == nil || !strings.Contains(err.Error(), "local changes") {
		t.Fatalf("rm of a modified file: %v", err)
	}
	if b, _ := os.ReadFile(p); !strings.Contains(string(b), "aesoc") {
		t.Fatal("rm deleted uncommitted edits")
	}
	if _, err := os.Stat(clean); err != nil {
		t.Fatal("a refused rm still deleted another file")
	}
	if len(w.Pending.Remove) != 0 {
		t.Fatalf("a refused rm scheduled removals: %v", w.Pending.Remove)
	}
	if err := w.Remove([]string{"tlf/t_ae.sas"}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatal("rm --force kept the file")
	}

	// Naming a scheduled addition twice cancels it once and never deletes it.
	n := filepath.Join(w.Dir, "tlf", "t_new.sas")
	os.WriteFile(n, []byte("new\n"), 0o644)
	w.Add([]string{"tlf/t_new.sas"})
	if err := w.Remove([]string{"tlf/t_new.sas", "tlf/t_new.sas"}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(n); err != nil {
		t.Fatal("rm of a repeated scheduled addition deleted the file")
	}

	// A conflicted file must be resolved, not removed, even with --force.
	w.Conflicts["tlf/t_clean.sas"] = Conflict{Path: "tlf/t_clean.sas", Kind: "modify"}
	if err := w.Remove([]string{"tlf/t_clean.sas"}, true); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("rm --force of a conflicted file: %v", err)
	}
}

// git's "racy git" problem: an edit in the same timestamp tick as the record
// keeps the recorded size and mtime. Once a later Save moves the racy window
// past it, status must still see the change (git smudges such entries).
func TestStatusSeesRacilyCleanEdit(t *testing.T) {
	w := practicesServer(t)
	p := filepath.Join(w.Dir, "tlf", "t_ae.sas")
	m := w.Files["tlf/t_ae.sas"]
	// Same size, same mtime: what a coarse-timestamp file system shows.
	os.Chmod(p, 0o644)
	os.WriteFile(p, []byte("proc FREQ; run;\n"), 0o644)
	mt := time.Unix(0, m.MtimeNs)
	os.Chtimes(p, mt, mt)

	// Some other command saves the workspace a while later.
	time.Sleep(10 * time.Millisecond)
	if err := w.Save(); err != nil {
		t.Fatal(err)
	}
	w.writtenNs += int64(time.Hour) // the window has long passed
	sts, err := w.Status(false)
	if err != nil {
		t.Fatal(err)
	}
	if len(sts) != 1 || sts[0].Code != "M" {
		t.Fatalf("status after a racily clean edit = %+v, want one M", sts)
	}
}

func TestSymlinksAreNotTracked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need privileges on Windows")
	}
	w := practicesServer(t)
	secret := filepath.Join(t.TempDir(), "id_ed25519")
	os.WriteFile(secret, []byte("PRIVATE KEY"), 0o600)
	os.Symlink(secret, filepath.Join(w.Dir, "tlf", "key.sas"))
	if _, err := w.Add([]string{"tlf"}); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("add of a directory holding a symlink: %v", err)
	}
	if _, err := w.Add([]string{"tlf/key.sas"}); err == nil {
		t.Fatal("add accepted a symbolic link")
	}
	// A tracked file replaced by a link is never read through.
	p := filepath.Join(w.Dir, "tlf", "t_ae.sas")
	os.Chmod(p, 0o644)
	os.Remove(p)
	os.Symlink(secret, p)
	if _, err := w.Commit("leak", nil, false); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("commit through a symlink: %v", err)
	}
	if _, err := w.LocalDiff(nil); err == nil {
		t.Fatal("diff read through a symlink")
	}
	os.Remove(p)
	if _, err := w.Revert([]string{"tlf/t_ae.sas"}); err != nil {
		t.Fatal(err)
	}

	// A regular file reached through a linked directory is refused too.
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "id.sas"), []byte("PRIVATE KEY"), 0o600)
	os.Symlink(outside, filepath.Join(w.Dir, "linked"))
	if _, err := w.Add([]string{"linked/id.sas"}); err == nil || !strings.Contains(err.Error(), "symbolic") {
		t.Fatalf("add through a linked directory: %v", err)
	}

	// rm --force through a linked directory must not delete what the link
	// points at, even inside the workspace.
	os.MkdirAll(filepath.Join(w.Dir, "real"), 0o755)
	os.WriteFile(filepath.Join(w.Dir, "real", "t_ae.sas"), []byte("keep me\n"), 0o644)
	os.Rename(filepath.Join(w.Dir, "tlf"), filepath.Join(w.Dir, "tlf.bak"))
	os.Symlink("real", filepath.Join(w.Dir, "tlf"))
	if err := w.Remove([]string{"tlf/t_ae.sas"}, true); err == nil {
		t.Fatal("rm --force went through a linked directory")
	}
	if _, err := os.Stat(filepath.Join(w.Dir, "real", "t_ae.sas")); err != nil {
		t.Fatal("rm --force deleted the link's target")
	}
}

// commit --release hands the locks back, so committed files go read-only
// even if the lock list cannot be read afterwards.
func TestCommitReleaseMakesFilesReadOnly(t *testing.T) {
	w := practicesServer(t)
	if _, err := w.Lock([]string{"tlf/t_ae.sas"}, ""); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(w.Dir, "tlf", "t_ae.sas")
	os.WriteFile(p, []byte("proc freq; tables sex; run;\n"), 0o644)
	failLockList.Store(true) // the lock list is unreachable after the commit
	lockListCalls.Store(0)
	if _, err := w.Commit("release", nil, true); err != nil {
		t.Fatal(err)
	}
	if n := lockListCalls.Load(); n != 0 {
		t.Fatalf("commit --release asked for the lock list %d times; the server already released them", n)
	}
	if st, _ := os.Stat(p); st.Mode().Perm()&0o200 != 0 {
		t.Fatal("a released file is still writable")
	}
}

// A read-only workspace (snapshot, read-only mount) is read under a shared
// lock, which several readers can hold at once.
func TestReadOnlyWorkspaceTakesSharedLock(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs Unix permissions that apply to this user")
	}
	w := practicesServer(t)
	w.Save()
	os.WriteFile(w.meta("lock"), nil, 0o644)
	os.Chmod(w.meta("lock"), 0o444)
	a, err := LoadWorkspace(w.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := LoadWorkspace(w.Dir)
	if err != nil {
		t.Fatalf("second reader of a read-only workspace: %v", err)
	}
	b.Close()
	// Readers share the lock, so neither may change anything, starting
	// with the first side effect, not only the final save.
	if err := a.Save(); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("save under a shared lock: %v", err)
	}
	p := filepath.Join(w.Dir, "tlf", "t_ae.sas")
	if err := a.Remove([]string{"tlf/t_ae.sas"}, true); err == nil {
		t.Fatal("rm under a shared lock")
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal("rm under a shared lock deleted the file before refusing")
	}
}

func TestWorkspaceLockSerialisesCommands(t *testing.T) {
	w := practicesServer(t)
	if err := w.Save(); err != nil {
		t.Fatal(err)
	}
	first, err := LoadWorkspace(w.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if first.lock == nil {
		t.Skip("file locking is not available here")
	}
	defer func(d time.Duration) { wcLockWait = d }(wcLockWait)
	wcLockWait = 200 * time.Millisecond
	if _, err := LoadWorkspace(w.Dir); err == nil || !strings.Contains(err.Error(), "another wlw command") {
		t.Fatalf("second command while the first holds the workspace: %v", err)
	}
	first.Close()
	second, err := LoadWorkspace(w.Dir)
	if err != nil {
		t.Fatalf("after the first command finished: %v", err)
	}
	second.Close()
}

// Datasets must stay out however SAS spells the extension: history cannot be
// rewritten, so patient data committed by accident could never be purged.
func TestIgnoreMatchesAnyLetterCase(t *testing.T) {
	w := practicesServer(t)
	os.MkdirAll(filepath.Join(w.Dir, "adam"), 0o755)
	for _, f := range []string{"ADSL.SAS7BDAT", "adsl.sas7bdat", "ADSL.LOG", "adsl.sas"} {
		os.WriteFile(filepath.Join(w.Dir, "adam", f), []byte("x"), 0o644)
	}
	added, err := w.Add([]string{"adam"})
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 1 || added[0] != "adam/adsl.sas" {
		t.Fatalf("added %v, want only the program", added)
	}
}

// The manifest's timestamp is the file system's clock when the save began, so
// an edit made while a long save is hashing racy entries is still racy against
// it. A timestamp taken after the scan could place a same-tick edit outside
// the racy window and hide it for good.
func TestManifestTimeIsTakenBeforeTheScan(t *testing.T) {
	w := practicesServer(t)
	var scan time.Time
	beforeScan = func() {
		time.Sleep(50 * time.Millisecond) // beyond any timestamp tick
		scan, _ = w.fsNow()
	}
	defer func() { beforeScan = nil }()
	if err := w.Save(); err != nil {
		t.Fatal(err)
	}
	if scan.IsZero() || w.writtenNs >= scan.UnixNano() {
		t.Fatalf("manifest time %d is not before the scan (%d)", w.writtenNs, scan.UnixNano())
	}
	var mf manifestFile
	if err := readJSON(w.meta("manifest.json"), &mf); err != nil || mf.WrittenNs != w.writtenNs {
		t.Fatalf("manifest holds %d, workspace %d (%v)", mf.WrittenNs, w.writtenNs, err)
	}
}

// git judges racy entries against the index file's own mtime (read-cache.c
// sets istate->timestamp from stat of the index), never the local clock, so a
// file server whose clock differs from this machine's cannot hide an edit.
// wlw saves the file system's clock; a manifest saved by an older wlw holds
// this machine's, so none of its entries can be trusted to be clean.
func TestManifestOnLocalClockIsNotTrusted(t *testing.T) {
	w := practicesServer(t)
	p := filepath.Join(w.Dir, "tlf", "t_ae.sas")
	// The file server's clock runs a minute behind this machine.
	behind := time.Now().Add(-time.Minute)
	os.Chtimes(p, behind, behind)
	w.record("tlf/t_ae.sas", w.Files["tlf/t_ae.sas"].Blob, w.Files["tlf/t_ae.sas"].Rev, false)
	if err := w.Save(); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(w.meta("manifest.json"), manifestFile{WrittenNs: time.Now().UnixNano(), Files: w.Files}); err != nil {
		t.Fatal(err)
	}
	// Same size, same coarse timestamp: the edit leaves no stat trace.
	os.Chmod(p, 0o644)
	os.WriteFile(p, []byte("proc FREQ; run;\n"), 0o644)
	os.Chtimes(p, behind, behind)
	w.Close()
	w2, err := LoadWorkspace(w.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w2.Close()
	sts, err := w2.Status(false)
	if err != nil {
		t.Fatal(err)
	}
	if len(sts) != 1 || sts[0].Code != "M" {
		t.Fatalf("status with a skewed file server = %+v, want one M", sts)
	}
	// The next save hashes the entry, so the edit stays visible afterwards.
	if err := w2.Save(); err != nil {
		t.Fatal(err)
	}
	w2.writtenNs += int64(time.Hour) // the racy window has long passed
	if sts, _ := w2.Status(false); len(sts) != 1 || sts[0].Code != "M" {
		t.Fatalf("status after the next save = %+v, want one M", sts)
	}
}

// 'git add' after 'git rm' keeps the file, and 'svn add' of a deleted path
// replaces it: adding a re-created file must cancel its scheduled delete.
func TestAddCancelsScheduledRemove(t *testing.T) {
	w := practicesServer(t)
	if _, err := w.Lock([]string{"tlf/t_ae.sas"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := w.Remove([]string{"tlf/t_ae.sas"}, false); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(w.Dir, "tlf", "t_ae.sas")
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte("proc freq; tables aerel; run;\n"), 0o644)
	if _, err := w.Add([]string{"tlf/t_ae.sas"}); err != nil {
		t.Fatal(err)
	}
	if contains(w.Pending.Remove, "tlf/t_ae.sas") {
		t.Fatal("add left the file scheduled for deletion")
	}
	res, err := w.Commit("aerel", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Changeset.Changes) != 1 || res.Changeset.Changes[0].Action != "M" {
		t.Fatalf("commit after rm and add = %+v, want one modify", res.Changeset.Changes)
	}
}

// 'git checkout -- path' refuses an unmerged path ("path is unmerged"): a
// revert of a conflicted file would restore the version from before the
// update, and a later 'resolve --mine' would commit it over the server's
// change. Revert must send the user to resolve instead.
func TestRevertRefusesConflict(t *testing.T) {
	w := practicesServer(t)
	p := filepath.Join(w.Dir, "tlf", "t_ae.sas")
	os.Chmod(p, 0o644)
	os.WriteFile(p, []byte("mine\n"), 0o644)
	w.Conflicts["tlf/t_ae.sas"] = Conflict{Path: "tlf/t_ae.sas", Kind: "modify"}
	if _, err := w.Revert([]string{"tlf/t_ae.sas"}); err == nil || !strings.Contains(err.Error(), "resolve") {
		t.Fatalf("revert of a conflicted file: %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != "mine\n" {
		t.Fatal("a refused revert changed the file")
	}
}
