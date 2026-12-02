// Command wlw is the Willow client.
package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/ryanbarlow97/willow/api"
	"github.com/ryanbarlow97/willow/core"
	"github.com/ryanbarlow97/willow/internal/client"
	"github.com/ryanbarlow97/willow/store"
	"github.com/ryanbarlow97/willow/version"
)

var jsonOut bool

// stdin is shared so prompts read consecutive lines when input is piped.
var stdin = bufio.NewReader(os.Stdin)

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

func main() {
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

// multi is a repeatable string flag.
type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// atMost refuses arguments a command has no use for. Ignoring them would do
// something other than what was asked: "wlw update adsl.sas" would update
// every file.
func atMost(max int, pos []string, usage string) error {
	if len(pos) > max {
		return fmt.Errorf("unexpected argument %q\nusage: %s", pos[max], usage)
	}
	return nil
}

func parse(fs *flag.FlagSet, args []string) []string {
	if jsonOut {
		fs.SetOutput(io.Discard)
	}
	// allow flags after positional arguments
	var pos []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			fail(fmt.Errorf("%s: %w", fs.Name(), err))
		}
		rest := fs.Args()
		// After "--", every argument is a path, even one that looks like a flag.
		if n := len(args) - len(rest); n > 0 && args[n-1] == "--" && !takesValue(fs, args[:n-1]) {
			return append(pos, rest...)
		}
		args = rest
		if len(args) > 0 {
			pos = append(pos, args[0])
			args = args[1:]
		}
	}
	return pos
}

// takesValue reports whether the last of consumed is a flag still waiting
// for its value, so that a following "--" is that value, not the separator
// ("wlw commit -m -- a.sas").
func takesValue(fs *flag.FlagSet, consumed []string) bool {
	if len(consumed) == 0 {
		return false
	}
	a := consumed[len(consumed)-1]
	name := strings.TrimLeft(a, "-")
	if !strings.HasPrefix(a, "-") || name == "" || strings.Contains(name, "=") {
		return false
	}
	f := fs.Lookup(name)
	if f == nil {
		return false
	}
	if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
		return false
	}
	// "-m -m --": the earlier flag took the later one as its value.
	return !takesValue(fs, consumed[:len(consumed)-1])
}

// ---------------------------------------------------------------- context

type ctx struct {
	ws     *client.Workspace
	remote *client.Remote
	user   string
	cache  *client.Cache
}

func open(server string, needWS bool) (*ctx, error) {
	c := &ctx{cache: client.OpenCache()}
	if ws, err := client.FindWorkspace("."); err == nil {
		c.ws, c.remote, c.user = ws, ws.Remote, ws.Username
		if !needWS {
			// These commands only read the workspace: let others use it.
			ws.Close()
		}
	} else if needWS || !errors.Is(err, client.ErrNotWorkspace) {
		return nil, err
	}
	if c.remote == nil || server != "" {
		creds := client.LoadCredentials()
		s := client.NormServer(server)
		if s == "" {
			s = creds.Default
		}
		if s == "" {
			return nil, errors.New("no server: run 'wlw login <server>' or pass --server")
		}
		c.remote, c.user = client.Connect(s)
	}
	return c, nil
}

// repoPath maps an argument to a repository path: relative to the workspace
// when inside one, otherwise taken as a repository path.
func (c *ctx) repoPath(arg string) (string, error) {
	if c.ws != nil {
		if strings.HasPrefix(arg, "//") {
			return core.NormPath(arg[2:])
		}
		l, err := c.ws.Rel(arg)
		if err != nil {
			return "", err
		}
		return c.ws.RepoPath(l), nil
	}
	return core.NormPath(arg)
}

func (c *ctx) locals(args []string) ([]string, error) {
	var out []string
	for _, a := range args {
		l, err := c.ws.Rel(a)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, nil
}

func init() {
	client.PassphrasePrompt = func(path string) ([]byte, error) {
		if jsonOut || !term.IsTerminal(int(os.Stdin.Fd())) {
			return nil, fmt.Errorf("%s is encrypted with a passphrase; load it into ssh-agent to use it from a script or editor", path)
		}
		pp, err := readPassword("Passphrase for " + path + ": ")
		return []byte(pp), err
	}
}

func readPassword(prompt string) (string, error) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, prompt)
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	// non-interactive (scripts, tests): first line of stdin
	line, err := stdin.ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("password required on stdin")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// signingCredentials runs the e-signature ceremony: the signer re-enters both
// user name and password and is shown what they are signing.
func signingCredentials(user, meaning string) (store.SigningCredentials, error) {
	if !jsonOut {
		fmt.Fprintf(os.Stderr, "Electronic signature\n  Meaning: %s\n  Signer:  %s\nBy entering your password you sign this record.\n", meaning, user)
	}
	name := user
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, "User name: ")
		l, _ := stdin.ReadString('\n')
		name = strings.TrimSpace(l)
	}
	pw, err := readPassword("Password: ")
	return store.SigningCredentials{Username: name, Password: pw}, err
}

// ---------------------------------------------------------------- commands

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
		return wsLocals(noOptions(args), func(c *ctx, ls []string) error {
			added, err := c.ws.Add(ls)
			if added == nil {
				added = []string{}
			}
			emit(added, func() {
				for _, a := range added {
					fmt.Println("A", a)
				}
			})
			return err
		})
	case "rm":
		fs := flag.NewFlagSet("rm", flag.ContinueOnError)
		force := fs.Bool("force", false, "delete files even if they have uncommitted changes")
		return wsLocals(parse(fs, args), func(c *ctx, ls []string) error {
			if err := c.ws.Remove(ls, *force); err != nil {
				return err
			}
			emit(map[string]any{"removed": ls}, func() {
				for _, l := range ls {
					fmt.Println("D", l)
				}
			})
			return nil
		})
	case "mv", "move":
		args = noOptions(args)
		if len(args) != 2 {
			return errors.New("usage: wlw mv <path> <new-path>")
		}
		return wsLocals(args, func(c *ctx, ls []string) error {
			if err := c.ws.Move(ls[0], ls[1]); err != nil {
				return err
			}
			to := core.NFC(ls[1])
			emit(map[string]string{"from": ls[0], "to": to}, func() { fmt.Printf("R %s (from %s)\n", to, ls[0]) })
			return nil
		})
	case "chmod":
		args = noOptions(args)
		if len(args) < 2 || (args[0] != "+x" && args[0] != "-x") {
			return errors.New("usage: wlw chmod +x|-x <path>...")
		}
		exec := args[0] == "+x"
		return wsLocals(args[1:], func(c *ctx, ls []string) error {
			if err := c.ws.Chmod(ls, exec); err != nil {
				return err
			}
			emit(map[string]any{"exec": exec, "paths": ls}, func() {
				for _, l := range ls {
					fmt.Println(args[0], l)
				}
			})
			return nil
		})
	case "revert":
		return wsLocals(noOptions(args), func(c *ctx, ls []string) error {
			done, err := c.ws.Revert(ls)
			if done == nil {
				done = []string{}
			}
			emit(done, func() {
				for _, d := range done {
					fmt.Println("Reverted", d)
				}
			})
			return err
		})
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
		c, err := open(server, false)
		if err != nil {
			return err
		}
		var u store.User
		if err := c.remote.Get("/me", nil, &u); err != nil {
			return err
		}
		emit(u, func() { fmt.Printf("%s (%s) on %s, role %s\n", u.Username, u.FullName, c.remote.Base, u.Role) })
		return nil
	}
	return fmt.Errorf("unknown command %q (see 'wlw help')", cmd)
}

// noOptions drops the "--" that ends options, for commands that take none.
func noOptions(args []string) []string {
	if len(args) > 0 && args[0] == "--" {
		return args[1:]
	}
	return args
}

func wsLocals(args []string, fn func(*ctx, []string) error) error {
	if len(args) == 0 {
		return errors.New("no paths given")
	}
	c, err := open("", true)
	if err != nil {
		return err
	}
	ls, err := c.locals(args)
	if err != nil {
		return err
	}
	return fn(c, ls)
}

func cmdLogin(args []string, server string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	identity := fs.String("i", "", "private key file")
	fs.StringVar(identity, "identity", "", "private key file")
	pos := parse(fs, args)
	if err := atMost(1, pos, "wlw login <server> [-i <keyfile>]"); err != nil {
		return err
	}
	if len(pos) > 0 {
		server = pos[0]
	}
	server = client.NormServer(server)
	if server == "" {
		return errors.New("usage: wlw login <server> [-i keyfile]")
	}
	host, _ := os.Hostname()
	res, err := client.Login(server, *identity, "", "wlw@"+host)
	if err != nil {
		return err
	}
	if _, err := client.SaveLogin(server, res, true); err != nil {
		return fmt.Errorf("signed in, but could not save the sign-in: %w", err)
	}
	key := res.Key + " (ssh-agent)"
	if res.File != "" {
		key = res.Key + " (" + res.File + ")"
	}
	emit(res.User, func() {
		fmt.Printf("Signed in to %s as %s (%s) with SSH key %s\n", server, res.User.Username, res.User.FullName, key)
	})
	return nil
}

func cmdCheckout(args []string, server string) error {
	fs := flag.NewFlagSet("checkout", flag.ContinueOnError)
	rev := fs.Int64("rev", 0, "revision")
	include := fs.String("include", "", "comma separated sub-directories for a sparse checkout")
	pos := parse(fs, args)
	if len(pos) == 0 {
		return errors.New("usage: wlw checkout <repo-path> [dir]")
	}
	if err := atMost(2, pos, "wlw checkout [--rev <n>] [--include <dir>[,<dir>...]] <repo-path> [<directory>]"); err != nil {
		return err
	}
	root, err := core.NormPath(pos[0])
	if err != nil {
		return err
	}
	dir := filepath.Base(root)
	if root == "" {
		dir = "willow"
	}
	if len(pos) > 1 {
		dir = pos[1]
	}
	if _, err := os.Stat(filepath.Join(dir, ".willow")); err == nil {
		return fmt.Errorf("%s is already a workspace", dir)
	}
	creds := client.LoadCredentials()
	s := client.NormServer(server)
	if s == "" {
		s = creds.Default
	}
	if s == "" {
		return errors.New("no server: run 'wlw login <server>' first")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	abs, _ := filepath.Abs(dir)
	cfg := client.WSConfig{Server: s, Root: root}
	for _, inc := range strings.Split(*include, ",") {
		if inc = strings.TrimSpace(inc); inc != "" {
			n, err := core.NormPath(inc)
			if err != nil {
				return err
			}
			cfg.Include = append(cfg.Include, n)
		}
	}
	ws := &client.Workspace{Dir: abs, Cfg: cfg, Files: map[string]client.ManifestEntry{}, Conflicts: map[string]client.Conflict{}}
	if err := ws.Save(); err != nil {
		return err
	}
	ws, err = client.LoadWorkspace(abs)
	if err != nil {
		return err
	}
	res, err := ws.Update(*rev)
	if err != nil {
		ws.Close() // Windows cannot delete the lock file while it is open
		os.RemoveAll(filepath.Join(abs, ".willow"))
		return err
	}
	emit(res, func() {
		fmt.Printf("Checked out %s at r%d into %s (%d files)\n", "//"+root, res.Rev, dir, len(res.Added))
	})
	return nil
}

func cmdStatus(args []string) error {
	if err := atMost(0, noOptions(args), "wlw status"); err != nil {
		return err
	}
	c, err := open("", true)
	if err != nil {
		return err
	}
	c.ws.Close() // status only reads the workspace
	sts, err := c.ws.Status(false)
	if err != nil {
		return err
	}
	mine := map[string]bool{}
	var ls []store.Lock
	if c.ws.Remote.Get("/locks", client.Q("path", c.ws.Cfg.Root), &ls) == nil {
		for _, l := range ls {
			if local, ok := c.ws.LocalPath(l.Path); ok && l.Owner == c.user {
				mine[local] = true
			}
		}
	}
	for i := range sts {
		// a renamed file's lock is still on the path it was renamed from
		sts[i].Locked = mine[sts[i].Path] || (sts[i].From != "" && mine[sts[i].From])
	}
	lockedOnly := []string{}
	for l := range mine {
		lockedOnly = append(lockedOnly, l)
	}
	sort.Strings(lockedOnly)
	emit(map[string]any{"rev": c.ws.Cfg.Rev, "root": c.ws.Cfg.Root, "files": sts, "locked": lockedOnly}, func() {
		fmt.Printf("Workspace //%s at r%d\n", c.ws.Cfg.Root, c.ws.Cfg.Rev)
		for _, s := range sts {
			k := " "
			if s.Locked {
				k = "K"
			}
			if s.From != "" {
				fmt.Printf("%s %s %s (from %s)\n", s.Code, k, s.Path, s.From)
				continue
			}
			fmt.Printf("%s %s %s\n", s.Code, k, s.Path)
		}
		if len(lockedOnly) > 0 {
			fmt.Printf("Locked by you: %s\n", strings.Join(lockedOnly, ", "))
		}
	})
	return nil
}

func cmdUpdate(args []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	rev := fs.Int64("rev", 0, "revision")
	if err := atMost(0, parse(fs, args), "wlw update [--rev <n>] (it updates the whole working copy)"); err != nil {
		return err
	}
	c, err := open("", true)
	if err != nil {
		return err
	}
	res, err := c.ws.Update(*rev)
	if err != nil {
		return err
	}
	emit(res, func() {
		for _, p := range res.Added {
			fmt.Println("A", p)
		}
		for _, p := range res.Updated {
			fmt.Println("U", p)
		}
		for _, p := range res.Removed {
			fmt.Println("D", p)
		}
		for _, p := range res.Conflicts {
			fmt.Println("C", p, "(server version saved under .willow/conflicts; run 'wlw resolve')")
		}
		fmt.Printf("At r%d\n", res.Rev)
	})
	return nil
}

func cmdDiff(args []string, server string) error {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	from := fs.Int64("from", 0, "server-side diff: from revision")
	to := fs.Int64("to", 0, "server-side diff: to revision")
	pos := parse(fs, args)
	c, err := open(server, false)
	if err != nil {
		return err
	}
	if *from > 0 || c.ws == nil {
		if len(pos) != 1 {
			return errors.New("usage: wlw diff --from N [--to M] <path>")
		}
		p, err := c.repoPath(pos[0])
		if err != nil {
			return err
		}
		var d store.FileDiff
		if err := c.remote.Get("/diff", client.Q("path", p, "from", client.Rev(*from), "to", client.Rev(*to)), &d); err != nil {
			return err
		}
		emit(d, func() { printDiff(d) })
		return nil
	}
	ls, err := c.locals(pos)
	if err != nil {
		return err
	}
	out, err := c.ws.LocalDiff(ls)
	if err != nil {
		return err
	}
	emit(map[string]string{"diff": out}, func() { fmt.Print(out) })
	return nil
}

func cmdCommit(args []string) error {
	fs := flag.NewFlagSet("commit", flag.ContinueOnError)
	msg := fs.String("m", "", "reason for change (required)")
	release := fs.Bool("release", false, "release your locks on the committed files")
	pos := parse(fs, args)
	c, err := open("", true)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*msg) == "" {
		return errors.New("a reason for change is required: wlw commit -m \"...\"")
	}
	ls, err := c.locals(pos)
	if err != nil {
		return err
	}
	res, err := c.ws.Commit(*msg, ls, *release)
	if err != nil {
		return err
	}
	emit(res, func() {
		printChanges(res.Changeset.Changes, "")
		fmt.Printf("Committed r%d\n", res.Changeset.Rev)
		for _, p := range res.Invalidated {
			fmt.Printf("  validation revoked: %s is back in development\n", p)
		}
	})
	return nil
}

func cmdResolve(args []string) error {
	fs := flag.NewFlagSet("resolve", flag.ContinueOnError)
	mine := fs.Bool("mine", false, "keep your version")
	theirs := fs.Bool("theirs", false, "take the server version")
	pos := parse(fs, args)
	mode := ""
	switch {
	case *mine && !*theirs:
		mode = "mine"
	case *theirs && !*mine:
		mode = "theirs"
	default:
		return errors.New("usage: wlw resolve --mine|--theirs <path>...")
	}
	return wsLocals(pos, func(c *ctx, ls []string) error {
		for _, l := range ls {
			if err := c.ws.Resolve(l, mode); err != nil {
				return err
			}
		}
		emit(map[string]any{"resolved": ls, "kept": mode}, func() {
			for _, l := range ls {
				fmt.Printf("Resolved %s (kept %s)\n", l, mode)
			}
		})
		return nil
	})
}

func cmdLock(args []string) error {
	fs := flag.NewFlagSet("lock", flag.ContinueOnError)
	msg := fs.String("m", "", "comment")
	pos := parse(fs, args)
	return wsLocals(pos, func(c *ctx, ls []string) error {
		locks, err := c.ws.Lock(ls, *msg)
		if err != nil {
			return err
		}
		emit(locks, func() {
			for _, l := range locks {
				fmt.Println("Locked", l.Path)
			}
		})
		return nil
	})
}

func cmdUnlock(args []string) error {
	fs := flag.NewFlagSet("unlock", flag.ContinueOnError)
	force := fs.Bool("force", false, "administrators: release another user's lock")
	reason := fs.String("reason", "", "reason (required with --force)")
	pos := parse(fs, args)
	return wsLocals(pos, func(c *ctx, ls []string) error {
		if err := c.ws.Unlock(ls, *force, *reason); err != nil {
			return err
		}
		emit(map[string]any{"unlocked": ls}, func() {
			for _, l := range ls {
				fmt.Println("Unlocked", l)
			}
		})
		return nil
	})
}

func cmdLocks(args []string, server string) error {
	args = noOptions(args)
	if err := atMost(1, args, "wlw locks [<path>]"); err != nil {
		return err
	}
	c, err := open(server, false)
	if err != nil {
		return err
	}
	p := ""
	if c.ws != nil {
		p = c.ws.Cfg.Root
	}
	if len(args) > 0 {
		if p, err = c.repoPath(args[0]); err != nil {
			return err
		}
	}
	var ls []store.Lock
	if err := c.remote.Get("/locks", client.Q("path", p), &ls); err != nil {
		return err
	}
	emit(ls, func() {
		for _, l := range ls {
			fmt.Printf("%-12s %s  %s  %s\n", l.Owner, l.AcquiredAt[:16], l.Path, l.Comment)
		}
	})
	return nil
}

func cmdLog(args []string, server string) error {
	fs := flag.NewFlagSet("log", flag.ContinueOnError)
	n := fs.Int("n", 20, "number of revisions")
	pos := parse(fs, args)
	if err := atMost(1, pos, "wlw log [-n <count>] [<path>]"); err != nil {
		return err
	}
	c, err := open(server, false)
	if err != nil {
		return err
	}
	p := ""
	if c.ws != nil {
		p = c.ws.Cfg.Root
	}
	if len(pos) > 0 {
		if p, err = c.repoPath(pos[0]); err != nil {
			return err
		}
	}
	var cs []store.Changeset
	if err := c.remote.Get("/log", client.Q("path", p, "limit", strconv.Itoa(*n)), &cs); err != nil {
		return err
	}
	emit(cs, func() {
		for _, x := range cs {
			fmt.Printf("r%-6d %s  %-10s %s\n", x.Rev, x.CreatedAt[:16], x.Author, firstLine(x.Message))
			printChanges(x.Changes, "          ")
		}
	})
	return nil
}

// printDiff prints a file's unified diff, and before it the notes the
// diff does not carry itself (it has the line-ending ones): a change of the
// executable flag.
func printDiff(d store.FileDiff) {
	for _, n := range d.Notes {
		if !strings.Contains(d.Unified, "# "+n+"\n") {
			fmt.Printf("# %s: %s\n", d.Path, n)
		}
	}
	fmt.Print(d.Unified)
}

// printChanges lists a changeset's files, a rename as one R line with the
// path it came from (its delete half is left out), as svn status shows it.
func printChanges(fcs []store.FileChange, indent string) {
	renamed := map[string]bool{}
	for _, f := range fcs {
		if f.From != "" {
			renamed[f.From] = true
		}
	}
	for _, f := range fcs {
		switch {
		case f.From != "":
			fmt.Printf("%sR %s (from %s@r%d)\n", indent, f.Path, f.From, f.FromRev)
		case f.Action == "D" && renamed[f.Path]:
		default:
			fmt.Printf("%s%s %s\n", indent, f.Action, f.Path)
		}
	}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func cmdShow(args []string, server string) error {
	if len(args) != 1 {
		return errors.New("usage: wlw show <rev>")
	}
	rev, err := strconv.ParseInt(strings.TrimPrefix(args[0], "r"), 10, 64)
	if err != nil {
		return err
	}
	c, err := open(server, false)
	if err != nil {
		return err
	}
	var cs store.Changeset
	if err := c.remote.Get("/changesets/"+client.Itoa(rev), nil, &cs); err != nil {
		return err
	}
	var ds []store.FileDiff
	if err := c.remote.Get("/changesets/"+client.Itoa(rev)+"/diff", nil, &ds); err != nil {
		return err
	}
	emit(map[string]any{"changeset": cs, "diffs": ds}, func() {
		fmt.Printf("r%d  %s  %s\nid %s\n\n    %s\n\n", cs.Rev, cs.Author, cs.CreatedAt, cs.ID, strings.ReplaceAll(cs.Message, "\n", "\n    "))
		for _, d := range ds {
			if d.From != "" {
				fmt.Printf("R %s (from %s)\n", d.Path, d.From)
			}
			if d.Binary {
				fmt.Printf("%s %s (binary)\n", d.Action, d.Path)
				continue
			}
			printDiff(d)
		}
	})
	return nil
}

func cmdBlame(args []string, server string) error {
	fs := flag.NewFlagSet("blame", flag.ContinueOnError)
	rev := fs.Int64("rev", 0, "revision")
	pos := parse(fs, args)
	if len(pos) != 1 {
		return errors.New("usage: wlw blame <path>")
	}
	c, err := open(server, false)
	if err != nil {
		return err
	}
	p, err := c.repoPath(pos[0])
	if err != nil {
		return err
	}
	var bl []store.BlameLine
	if err := c.remote.Get("/blame", client.Q("path", p, "rev", client.Rev(*rev)), &bl); err != nil {
		return err
	}
	emit(bl, func() {
		for _, l := range bl {
			fmt.Printf("r%-5d %-10s %4d  %s\n", l.Rev, l.Author, l.Line, l.Text)
		}
	})
	return nil
}

func cmdCat(args []string, server string) error {
	fs := flag.NewFlagSet("cat", flag.ContinueOnError)
	rev := fs.Int64("rev", 0, "revision")
	pos := parse(fs, args)
	if len(pos) != 1 {
		return errors.New("usage: wlw cat <path>")
	}
	c, err := open(server, false)
	if err != nil {
		return err
	}
	p, err := c.repoPath(pos[0])
	if err != nil {
		return err
	}
	var e store.Entry
	if err := c.remote.Get("/stat", client.Q("path", p, "rev", client.Rev(*rev)), &e); err != nil {
		return err
	}
	data, err := c.remote.Blob(c.cache, e.Blob)
	if err != nil {
		return err
	}
	if jsonOut {
		out := map[string]any{"path": e.Path, "rev": e.Rev, "blob": e.Blob, "size": e.Size}
		if utf8.Valid(data) {
			out["text"] = string(data)
		} else {
			out["base64"] = base64.StdEncoding.EncodeToString(data)
		}
		emit(out, nil)
		return nil
	}
	os.Stdout.Write(data)
	return nil
}

// ---------------------------------------------------------------- qc

func cmdQC(args []string, server string) error {
	if len(args) == 0 {
		return errors.New("usage: wlw qc <status|request|approve|reject|withdraw|comment|show|list|link|deps>")
	}
	sub, args := args[0], args[1:]
	c, err := open(server, false)
	if err != nil {
		return err
	}
	reviewID := func(pos []string) (string, error) {
		if len(pos) != 1 {
			return "", errors.New("a review id is required")
		}
		return strings.TrimPrefix(pos[0], "#"), nil
	}
	switch sub {
	case "status", "tracker":
		p := ""
		if c.ws != nil {
			p = c.ws.Cfg.Root
		}
		if len(args) > 0 {
			if p, err = c.repoPath(args[0]); err != nil {
				return err
			}
		}
		var rows []store.TrackerRow
		if err := c.remote.Get("/programs", client.Q("path", p), &rows); err != nil {
			return err
		}
		emit(rows, func() {
			fmt.Printf("%-44s %-12s %-6s %-9s %-10s %-10s %s\n", "PROGRAM", "STATE", "HEAD", "VALIDATED", "AUTHOR", "QC BY", "LOCK")
			for _, r := range rows {
				qcBy := r.Reviewer
				if qcBy == "" {
					qcBy = r.LastReviewer
				}
				v := "-"
				if r.ValidatedRev > 0 {
					v = fmt.Sprintf("r%d", r.ValidatedRev)
				}
				fmt.Printf("%-44s %-12s r%-5d %-9s %-10s %-10s %s\n", r.Path, r.State, r.HeadRev, v, r.LastAuthor, qcBy, r.LockOwner)
			}
		})
		return nil
	case "request":
		fs := flag.NewFlagSet("qc request", flag.ContinueOnError)
		reviewer := fs.String("reviewer", "", "independent QC reviewer (user name)")
		title := fs.String("title", "", "title")
		pos := parse(fs, args)
		if len(pos) != 1 || *reviewer == "" {
			return errors.New("usage: wlw qc request <program> --reviewer <user>")
		}
		p, err := c.repoPath(pos[0])
		if err != nil {
			return err
		}
		// Sign for the content in this working copy, if it is checked out and clean.
		expected := ""
		if c.ws != nil {
			if local, ok := c.ws.LocalPath(p); ok {
				if m, tracked := c.ws.Files[local]; tracked {
					same, err := c.ws.Unchanged(local)
					if err != nil {
						return err
					}
					if !same {
						return fmt.Errorf("%s has uncommitted changes; commit them before requesting QC", local)
					}
					expected = m.Blob
				}
			}
		}
		cred, err := signingCredentials(c.user, store.MeaningAuthor+" ("+p+")")
		if err != nil {
			return err
		}
		var rv store.Review
		if err := c.remote.Post("/reviews", api.QCRequest{Path: p, Reviewer: *reviewer, Title: *title, ExpectedBlob: expected, SigningCredentials: cred}, &rv); err != nil {
			return err
		}
		emit(rv, func() {
			fmt.Printf("Opened QC review #%d for %s at r%d, assigned to %s\n", rv.ID, rv.Path, rv.Rev, rv.Reviewer)
		})
		return nil
	case "approve", "reject", "withdraw", "comment":
		fs := flag.NewFlagSet("qc "+sub, flag.ContinueOnError)
		msg := fs.String("m", "", "comment or findings")
		line := fs.Int("line", 0, "line number (comment)")
		pos := parse(fs, args)
		id, err := reviewID(pos)
		if err != nil {
			return err
		}
		req := api.DecisionRequest{Comment: *msg, Line: *line}
		path := "/reviews/" + id + "/" + sub
		switch sub {
		case "approve":
			// Show exactly what the signature will cover, and bind to it.
			var as api.ApprovalScopeResponse
			if err := c.remote.Get("/reviews/"+id+"/approval-scope", nil, &as); err != nil {
				return err
			}
			if !jsonOut {
				fmt.Fprintf(os.Stderr, "You are signing review #%s, which covers:\n", id)
				fmt.Fprintf(os.Stderr, "  program     %s at r%d (%s)\n", as.Scope.Program.Path, as.Scope.Program.Rev, as.Scope.Program.Blob[:12])
				if as.Scope.QC != nil {
					fmt.Fprintf(os.Stderr, "  QC program  %s at r%d (%s)\n", as.Scope.QC.Path, as.Scope.QC.Rev, as.Scope.QC.Blob[:12])
				}
				for _, d := range as.Scope.Deps {
					fmt.Fprintf(os.Stderr, "  dependency  %s at r%d (%s)\n", d.Path, d.Rev, d.Blob[:12])
				}
			}
			req.ExpectedScopeHash = as.ScopeHash
			if req.SigningCredentials, err = signingCredentials(c.user, store.MeaningApproved+" (review #"+id+")"); err != nil {
				return err
			}
		case "comment":
			path = "/reviews/" + id + "/comments"
		}
		var rv store.Review
		if err := c.remote.Post(path, req, &rv); err != nil {
			return err
		}
		emit(rv, func() { fmt.Printf("Review #%d (%s) is %s\n", rv.ID, rv.Path, rv.State) })
		return nil
	case "show":
		id, err := reviewID(args)
		if err != nil {
			return err
		}
		var rv store.Review
		if err := c.remote.Get("/reviews/"+id, nil, &rv); err != nil {
			return err
		}
		var ds []store.FileDiff
		if err := c.remote.Get("/reviews/"+id+"/diff", nil, &ds); err != nil {
			return err
		}
		emit(map[string]any{"review": rv, "diffs": ds}, func() {
			fmt.Printf("#%d %s\n  program  %s at r%d (since r%d)\n  state    %s\n  by       %s, reviewer %s\n", rv.ID, rv.Title, rv.Path, rv.Rev, rv.SinceRev, rv.State, rv.Requester, rv.Reviewer)
			for _, s := range rv.Signatures {
				fmt.Printf("  signed   %s (%s) %s: %s\n", s.SignerName, s.Signer, s.SignedAt, s.Meaning)
			}
			for _, cm := range rv.Comments {
				fmt.Printf("  %s %s: %s\n", cm.CreatedAt[:16], cm.Author, cm.Body)
			}
			fmt.Println()
			for _, d := range ds {
				fmt.Print(d.Unified)
			}
		})
		return nil
	case "list":
		fs := flag.NewFlagSet("qc list", flag.ContinueOnError)
		mine := fs.Bool("mine", false, "reviews assigned to me")
		state := fs.String("state", "", "open, approved, changes_requested, superseded, withdrawn")
		if err := atMost(0, parse(fs, args), "wlw qc list [--mine] [--state <state>]"); err != nil {
			return err
		}
		q := client.Q("state", *state)
		if *mine {
			q.Set("reviewer", c.user)
		}
		if c.ws != nil {
			q.Set("path", c.ws.Cfg.Root)
		}
		var rs []store.Review
		if err := c.remote.Get("/reviews", q, &rs); err != nil {
			return err
		}
		emit(rs, func() {
			for _, r := range rs {
				fmt.Printf("#%-5d %-18s %-44s r%-5d %s -> %s\n", r.ID, r.State, r.Path, r.Rev, r.Requester, r.Reviewer)
			}
		})
		return nil
	case "link", "deps":
		fs := flag.NewFlagSet("qc "+sub, flag.ContinueOnError)
		qc := fs.String("qc", "", "QC program (empty string with --unlink)")
		unlink := fs.Bool("unlink", false, "remove the QC program link")
		clear := fs.Bool("clear", false, "remove all dependencies")
		pos := parse(fs, args)
		if len(pos) == 0 {
			return errors.New("a program path is required")
		}
		p, err := c.repoPath(pos[0])
		if err != nil {
			return err
		}
		req := api.LinksRequest{Path: p}
		if sub == "link" {
			q := ""
			if !*unlink {
				if *qc == "" {
					return errors.New("usage: wlw qc link <program> --qc <qc-program>")
				}
				if q, err = c.repoPath(*qc); err != nil {
					return err
				}
			}
			req.QCPath = &q
		} else {
			deps := []string{}
			if !*clear {
				for _, d := range pos[1:] {
					dp, err := c.repoPath(d)
					if err != nil {
						return err
					}
					deps = append(deps, dp)
				}
				if len(deps) == 0 {
					return errors.New("usage: wlw qc deps <program> <dependency>... (or --clear)")
				}
			}
			req.Deps = &deps
		}
		var prog store.Program
		if err := c.remote.Post("/program/links", req, &prog); err != nil {
			return err
		}
		emit(prog, func() {
			fmt.Printf("%s: state %s, QC program %q, dependencies %v\n", prog.Path, prog.State, prog.QCPath, prog.Deps)
		})
		return nil
	}
	return fmt.Errorf("unknown qc command %q", sub)
}

// ---------------------------------------------------------------- outputs

func cmdOutput(args []string, server string) error {
	if len(args) == 0 {
		return errors.New("usage: wlw output <record|list>")
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "list":
		c, err := open(server, false)
		if err != nil {
			return err
		}
		p := ""
		if c.ws != nil {
			p = c.ws.Cfg.Root
		}
		if len(args) > 0 {
			if p, err = c.repoPath(args[0]); err != nil {
				return err
			}
		}
		var os_ []store.Output
		if err := c.remote.Get("/outputs", client.Q("path", p), &os_); err != nil {
			return err
		}
		emit(os_, func() {
			for _, o := range os_ {
				fmt.Printf("%-12s %-44s %s@r%d  %s\n", o.Status, o.Path, o.Program.Path, o.Program.Rev, o.StatusReason)
			}
		})
		return nil
	case "record":
		return cmdOutputRecord(args)
	}
	return fmt.Errorf("unknown output command %q", sub)
}

func cmdOutputRecord(args []string) error {
	fs := flag.NewFlagSet("output record", flag.ContinueOnError)
	program := fs.String("program", "", "program that produced the output")
	logf := fs.String("log", "", "log file of the run")
	as := fs.String("as", "", "repository path to record the output under (default: its workspace path)")
	var inputs, envs multi
	fs.Var(&inputs, "input", "name=file (repeatable)")
	fs.Var(&envs, "env", "KEY=VALUE environment detail (repeatable)")
	pos := parse(fs, args)
	if len(pos) != 1 || *program == "" {
		return errors.New("usage: wlw output record <file> --program <program> [--input name=file]...")
	}
	c, err := open("", true)
	if err != nil {
		return err
	}
	ws := c.ws
	ws.Close() // recording an output only reads the workspace
	outHash, err := hashFile(pos[0])
	if err != nil {
		return err
	}
	outPath := *as
	if outPath == "" {
		l, err := ws.Rel(pos[0])
		if err != nil {
			return err
		}
		outPath = ws.RepoPath(l)
	}
	// The program and its declared dependencies must be byte-identical to
	// committed content; the server re-checks every pin.
	pinOf := func(repo string) (store.Pin, error) {
		local, ok := ws.LocalPath(repo)
		m, tracked := ws.Files[local]
		if !ok || !tracked {
			return store.Pin{}, fmt.Errorf("%s is not checked out in this workspace", repo)
		}
		same, err := ws.Unchanged(local)
		if err != nil {
			return store.Pin{}, err
		}
		if !same {
			return store.Pin{}, fmt.Errorf("%s has uncommitted changes; commit before recording outputs", local)
		}
		return store.Pin{Path: repo, Rev: m.Rev, Blob: m.Blob}, nil
	}
	progRepo, err := c.repoPath(*program)
	if err != nil {
		return err
	}
	req := store.RecordOutputRequest{Path: outPath, Hash: outHash, Environment: map[string]string{
		"os": runtime.GOOS + "/" + runtime.GOARCH, "wlw_rev": client.Itoa(ws.Cfg.Rev),
	}}
	if req.Program, err = pinOf(progRepo); err != nil {
		return err
	}
	var prog store.Program
	if err := c.remote.Get("/program", client.Q("path", progRepo), &prog); err == nil {
		for _, d := range prog.Deps {
			pin, err := pinOf(d)
			if err != nil {
				return fmt.Errorf("dependency: %w", err)
			}
			req.Deps = append(req.Deps, pin)
		}
	}
	if host, err := os.Hostname(); err == nil {
		req.Environment["host"] = host
	}
	for _, e := range envs {
		k, v, _ := strings.Cut(e, "=")
		req.Environment[k] = v
	}
	for _, in := range inputs {
		name, file, ok := strings.Cut(in, "=")
		if !ok {
			return fmt.Errorf("--input must be name=file, got %q", in)
		}
		h, err := hashFile(file)
		if err != nil {
			return err
		}
		abs, _ := filepath.Abs(file)
		req.Inputs = append(req.Inputs, store.OutputInput{Name: name, Hash: h, Location: abs})
	}
	if *logf != "" {
		b, err := os.ReadFile(*logf)
		if err != nil {
			return err
		}
		h := core.HashBytes(b)
		if err := c.remote.Upload(c.cache, map[string][]byte{h: b}); err != nil {
			return err
		}
		req.LogBlob = h
	}
	var o store.Output
	if err := c.remote.Post("/outputs", req, &o); err != nil {
		return err
	}
	emit(o, func() { fmt.Printf("Recorded %s from %s@r%d: %s\n", o.Path, o.Program.Path, o.Program.Rev, o.Status) })
	return nil
}

// hashFile streams a file through SHA-256, so multi-gigabyte datasets are
// never loaded into memory.
func hashFile(name string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
