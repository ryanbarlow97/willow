package t

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ryanbarlow97/willow/core"
)

// TestSigningAndRecordingUnderACRLFPolicy: a file the line-ending policy
// checks out with CRLF is stored with LF, and it is unchanged. Requesting QC
// for it and recording an output of it must not call it changed, nor when
// only its executable flag differs: both are about its content.
func TestSigningAndRecordingUnderACRLFPolicy(t *testing.T) {
	s := newSite(t)
	alice := s.programmer("alice")
	s.programmer("bob")
	s.commit("alice", map[string]string{
		core.AttributesFile: "*.sas text eol=crlf\n",
		"S/CSR/adsl.sas":    "data adsl;\nrun;\n",
	})
	alice.wlw("", "checkout", "S/CSR", "csr")
	if got, _ := os.ReadFile(filepath.Join(alice.home, "csr", "adsl.sas")); string(got) != "data adsl;\r\nrun;\r\n" {
		t.Fatalf("checked out as %q, want CRLF", got)
	}

	if err := os.Chmod(filepath.Join(alice.home, "csr", "adsl.sas"), 0o755); err != nil {
		t.Fatal(err)
	}
	alice.write("csr/adsl.sas7bdat", "the dataset")
	alice.wlw("csr", "output", "record", "adsl.sas7bdat", "--program", "adsl.sas")

	if out, errb, status := alice.run("csr", testPassword+"\n", "qc", "request", "adsl.sas", "--reviewer", "bob"); status != 0 {
		t.Fatalf("qc request: exit %d\n%s%s", status, out, errb)
	}

	// A real edit is still refused.
	alice.wlw("csr", "lock", "adsl.sas")
	alice.write("csr/adsl.sas", "data adsl;\r\n  set dm;\r\nrun;\r\n")
	alice.refused("csr", "has uncommitted changes", "output", "record", "adsl.sas7bdat", "--program", "adsl.sas")
}

// TestLockNamesTheFileNotItsSpelling: a lock on a name that differs from a
// tracked file's only in letter case is a lock on that file, as it is the
// same file on a Windows desktop. It must not succeed beside the lock
// someone else holds on the file.
func TestLockNamesTheFileNotItsSpelling(t *testing.T) {
	s := newSite(t)
	alice, bob := s.programmer("alice"), s.programmer("bob")
	s.commit("alice", map[string]string{"S/CSR/adam/adsl.sas": "data adsl;\nrun;\n"})
	alice.wlw("", "checkout", "S/CSR", "csr")
	bob.wlw("", "checkout", "S/CSR", "csr")

	bob.wlw("csr", "lock", "adam/adsl.sas")
	alice.refused("csr", "already locked by bob", "lock", "ADAM/adsl.sas")
	alice.refused("csr", "already locked by bob", "lock", "adam/ADSL.SAS")
	if out := alice.wlw("csr", "locks"); strings.Count(out, "adsl") != 1 {
		t.Fatalf("locks after the refusals:\n%s", out)
	}

	bob.wlw("csr", "unlock", "ADAM/ADSL.sas")
	if out := alice.wlw("csr", "lock", "Adam/Adsl.sas"); !strings.Contains(out, "Locked S/CSR/adam/adsl.sas") {
		t.Fatalf("lock by another spelling printed %q", out)
	}
}

// TestUnexpectedArgumentsAreRefused: a command given an argument it has no
// use for says so and does nothing. "wlw update adsl.sas" used to update
// every file, to the newest revision.
func TestUnexpectedArgumentsAreRefused(t *testing.T) {
	s := newSite(t)
	alice := s.programmer("alice")
	s.commit("alice", map[string]string{"S/CSR/adsl.sas": "data adsl;\nrun;\n", "S/CSR/adae.sas": "data adae;\nrun;\n"})
	alice.wlw("", "checkout", "S/CSR", "csr")
	s.commit("alice", map[string]string{"S/CSR/advs.sas": "data advs;\nrun;\n"})

	for _, args := range [][]string{
		{"update", "adsl.sas"},
		{"update", "--rev", "1", "adsl.sas"},
		{"status", "adsl.sas"},
		{"locks", "adsl.sas", "adae.sas"},
		{"log", "adsl.sas", "adae.sas"},
		{"qc", "list", "adsl.sas"},
		{"checkout", "S/CSR", "again", "more"},
		{"login", s.url, "more"},
	} {
		alice.refused("csr", "unexpected argument", args...)
	}
	if _, err := os.Stat(filepath.Join(alice.home, "csr", "advs.sas")); err == nil {
		t.Fatal("a refused update updated the working copy")
	}
	if _, err := os.Stat(filepath.Join(alice.home, "csr", "again")); err == nil {
		t.Fatal("a refused checkout made a directory")
	}
	alice.wlw("csr", "status", "--") // the end of options is no argument
	if out := alice.wlw("csr", "update"); !strings.Contains(out, "advs.sas") {
		t.Fatalf("update printed %q", out)
	}
}
