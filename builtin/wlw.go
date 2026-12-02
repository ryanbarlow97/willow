// Package builtin implements the wlw command, the Willow client. Each of
// its commands is in the file named after it, as its page in Documentation
// is: "wlw commit" is commit.go and Documentation/wlw-commit.md. This file
// is the command line they share: the usage message, the options every
// command takes, and the switch that picks the command.
package builtin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/ryanbarlow97/willow/core"
	"github.com/ryanbarlow97/willow/version"
)

var jsonOut bool

const usage = `wlw - the Willow version control client

Working copy:
  login <server> [-i keyfile]         sign in with an SSH key registered on the server
  checkout <repo-path> [dir]          check out a reporting effort (--rev N, --include a,b for sparse)
  status                              show changed (M), added (A), removed (D), renamed (R), missing (!), untracked (?), conflicted (C) files
  update [--rev N]                    bring the working copy up to date
  add <path>...                       schedule new files for addition
  rm [--force] <path>...              delete files and schedule the deletion
  mv <path> <new-path>                rename a file, keeping its history
  chmod +x|-x <path>...               set or clear the executable flag
  revert <path>...                    discard local changes
  diff [path...]                      show local changes
  commit -m <reason> [path...]        commit (the server creates the revision); --release gives up locks
  resolve --mine|--theirs <path>      settle a conflict
  lock [-m comment] <path>...         take the lock on files (required before editing)
  unlock [--force --reason R] <path>... release locks
  locks [path]                        list locks

History (no working copy needed; paths are repository paths outside a workspace):
  log [path] [-n N]                   revisions touching a path
  show <rev>                          one revision with its diff
  blame <path> [--rev N]              who last changed each line
  cat <path> [--rev N]                print a file

QC lifecycle:
  qc status [path]                    the QC tracker
  qc request <program> --reviewer U   sign and open a QC review
  qc approve <id> [-m comment]        sign the QC approval
  qc reject <id> -m <findings>        request changes
  qc withdraw <id>                    cancel your request
  qc comment <id> [--line N] -m text  comment on a review
  qc show <id>                        review details, signatures and delta diff
  qc list [--mine] [--state S]        reviews
  qc link <program> --qc <qc-program> link a double-programming QC program
  qc deps <program> <dep>...          declare dependencies (macros, %include files); --clear to remove all

Provenance:
  output record <file> --program <p> [--input name=file]... [--log file] [--as repo-path] [--env K=V]...
  output list [path]                  outputs and whether they are validated, unvalidated or stale

Global flags: --json (machine readable output, for editors and scripts), --server URL, --version

The full reference is at <server>/docs, for example http://localhost:8080/docs/wlw-commit.
`

// fail reports err in the requested format and exits.
func fail(err error) {
	if jsonOut {
		var we *core.Error
		if !errors.As(err, &we) {
			we = &core.Error{Code: "error", Message: err.Error()}
		}
		json.NewEncoder(os.Stdout).Encode(we)
	} else {
		fmt.Fprintln(os.Stderr, "wlw:", err)
	}
	os.Exit(1)
}

// Main is the wlw command.
func Main() {
	args := os.Args[1:]
	var server string
	var rest []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			// Everything after it is for the command, paths included. (If it
			// was really an option's value, as in "commit -m --", the command
			// sees the rest unchanged and fails on any flag it does not know,
			// rather than drop a path.)
			rest = append(rest, args[i:]...)
			i = len(args)
		case a == "--json":
			jsonOut = true
		case a == "--server" && i+1 < len(args):
			server = args[i+1]
			i++
		case strings.HasPrefix(a, "--server="):
			server = strings.TrimPrefix(a, "--server=")
		default:
			rest = append(rest, a)
		}
	}
	if len(rest) == 0 || rest[0] == "help" || rest[0] == "-h" || rest[0] == "--help" {
		fmt.Print(usage)
		return
	}
	if rest[0] == "--version" || rest[0] == "version" {
		emit(map[string]string{"version": version.Version}, func() { fmt.Printf("wlw version %s\n", version.Version) })
		return
	}
	if err := run(rest[0], rest[1:], server); err != nil {
		fail(err)
	}
}

func emit(v any, text func()) {
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(v)
		return
	}
	text()
}

func run(cmd string, args []string, server string) error {
	switch cmd {
	case "login":
		return cmdLogin(args, server)
	case "checkout", "co":
		return cmdCheckout(args, server)
	case "status", "st":
		return cmdStatus(args)
	case "update", "up":
		return cmdUpdate(args)
	case "add":
		return cmdAdd(args)
	case "rm":
		return cmdRm(args)
	case "mv", "move":
		return cmdMv(args)
	case "chmod":
		return cmdChmod(args)
	case "revert":
		return cmdRevert(args)
	case "diff":
		return cmdDiff(args, server)
	case "commit", "ci":
		return cmdCommit(args)
	case "resolve":
		return cmdResolve(args)
	case "lock":
		return cmdLock(args)
	case "unlock":
		return cmdUnlock(args)
	case "locks":
		return cmdLocks(args, server)
	case "log":
		return cmdLog(args, server)
	case "show":
		return cmdShow(args, server)
	case "blame":
		return cmdBlame(args, server)
	case "cat":
		return cmdCat(args, server)
	case "qc":
		return cmdQC(args, server)
	case "output":
		return cmdOutput(args, server)
	case "whoami":
		return cmdWhoami(server)
	}
	return fmt.Errorf("unknown command %q (see 'wlw help')", cmd)
}
