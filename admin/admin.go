// Package admin implements the willow command: it creates, serves,
// administers and verifies a Willow repository on the server that holds it.
//
// A server built on Willow keeps these commands under its own name by
// handing the ones it does not replace to Run: Grove, the web platform, adds
// its interface to serve and passes everything else through.
package admin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	docs "github.com/ryanbarlow97/willow/Documentation"
	"github.com/ryanbarlow97/willow/api"
	"github.com/ryanbarlow97/willow/core"
	"github.com/ryanbarlow97/willow/store"
	"github.com/ryanbarlow97/willow/version"
)

// DefaultName is the command's own name.
const DefaultName = "willow"

const usage = `  PROG init --data DIR --admin USER --name "Full Name" --email E
  PROG serve --data DIR [--addr :8080] [--public-url https://willow.example.com]
      [--trusted-proxy 10.0.0.5,...]   believe X-Forwarded-For from these proxies
  PROG user add --data DIR --username U --name "Full Name" --email E [--role programmer|viewer|admin]
  PROG user add-key --data DIR --username U --key FILE.pub [--title T]   register an SSH key for wlw
  PROG user set-password --data DIR --username U   reset a forgotten password
  PROG user set-email --data DIR --username U --email E   change an address without confirming it
  PROG user set-role --data DIR --username U --role admin|programmer|viewer   change a site role
  PROG user deactivate --data DIR --username U
  PROG user unlock --data DIR --username U     lift a lockout after failed passwords
  PROG user reset-2fa --data DIR --username U   turn off a user's two-factor sign-in
  PROG user reset-2fa --data DIR --all   remove everyone's authenticator app, after losing the secret key
  PROG area add --data DIR --path P --kind compound|study|effort --title T [--description D]
  PROG area restrict --data DIR --path P --members a,b,c   (or --open to lift the restriction)
  PROG area access --data DIR --path P --everyone contributor|reader|none   what non-members may do
  PROG area member --data DIR --path P --username U --role admin|contributor|reader   (or --remove)
  PROG area members --data DIR --path P       list an area's members and their roles
  PROG verify --data DIR [--anchor FILE]...   re-check every hash chain, blob and signature
  PROG checkpoint --data DIR                  print an anchor to store outside the server
  PROG backup --data DIR --out NEWDIR         copy the repository, also while it is being served
`

const usageNotes = `
Every command takes --secret-key FILE (or ENV_SECRET_KEY_FILE): the key that
encrypts two-factor secrets, made on first use. Defaults to DIR/secret.key.

Passwords are prompted for (or read from stdin when it is not a terminal).
Offline administration commands are recorded in the audit trail as "system".
`

// Commands lists the commands Run understands, one usage line each, as the
// program named prog.
func Commands(prog string) string {
	return strings.ReplaceAll(usage, "PROG", prog)
}

// Notes is the text that follows the command list in a usage message.
func Notes(prog string) string {
	return strings.ReplaceAll(usageNotes, "ENV", strings.ToUpper(prog))
}

// Usage is the willow command's usage message.
func Usage() string {
	return "willow - the Willow server: create, serve and administer a repository\n\n" +
		Commands(DefaultName) + "  willow --version\n" + Notes(DefaultName) +
		"\nThe full reference is served by every Willow server at /docs.\n"
}

// SecretKeyEnv names the environment variable that gives the secret key file
// to the program named prog: WILLOW_SECRET_KEY_FILE for willow.
func SecretKeyEnv(prog string) string { return strings.ToUpper(prog) + "_SECRET_KEY_FILE" }

var stdin = bufio.NewReader(os.Stdin)

// Main is the willow command.
func Main() {
	if len(os.Args) < 2 {
		fmt.Print(Usage())
		os.Exit(2)
	}
	switch os.Args[1] {
	case "--version", "version":
		fmt.Printf("willow version %s\n", version.Version)
		return
	case "help", "-h", "--help":
		fmt.Print(Usage())
		return
	}
	if err := Run(DefaultName, os.Args[1:]); err != nil {
		if errors.Is(err, ErrUnknownCommand) {
			fmt.Print(Usage())
		}
		fmt.Fprintln(os.Stderr, "willow:", err)
		os.Exit(1)
	}
}

// ErrUnknownCommand is what Run returns for a command it does not have.
var ErrUnknownCommand = errors.New("unknown command")

// Run runs one command as the program named prog: args are the command line
// after the program's name, such as {"user", "add", "--data", "/srv/willow"}.
// The name appears in messages and usage, and gives the environment variable
// that names the secret key file (see SecretKeyEnv).
func Run(prog string, args []string) error {
	if len(args) == 0 {
		return ErrUnknownCommand
	}
	cmd, args := args[0], args[1:]
	if (cmd == "user" || cmd == "area") && len(args) > 0 {
		cmd, args = cmd+" "+args[0], args[1:]
	}
	return run(prog, cmd, args)
}

// Open opens the existing repository in the data directory dir for the
// program named prog, with the secret key in keyFile (or, when that is
// empty, in dir). It never creates a repository: a mistyped directory, or an
// empty database file, must not become an empty repository that then
// "passes" verification.
func Open(prog, dir, keyFile string, opts ...store.Option) (*store.Store, error) {
	if st, err := os.Stat(filepath.Join(dir, "willow.db")); err != nil || st.Size() == 0 {
		return nil, noRepository(prog, dir)
	}
	if keyFile == "" {
		keyFile = filepath.Join(dir, store.SecretKeyName)
	}
	return store.OpenExisting(dir, append([]store.Option{store.SecretKeyFile(keyFile), store.CommandName(prog)}, opts...)...)
}

func noRepository(prog, dir string) error {
	return fmt.Errorf("no Willow repository in %s (create one with '%s init')", dir, prog)
}

// PublicURL checks a --public-url value, the address users reach the server
// at, and returns it without a trailing slash.
func PublicURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("--public-url must be a plain URL such as https://willow.example.com")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func password(prompt string, confirm bool) (string, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		l, err := stdin.ReadString('\n')
		if err != nil && l == "" {
			return "", errors.New("password required on stdin")
		}
		return strings.TrimRight(l, "\r\n"), nil
	}
	fmt.Fprint(os.Stderr, prompt)
	a, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil || !confirm {
		return string(a), err
	}
	fmt.Fprint(os.Stderr, "Repeat password: ")
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	if string(a) != string(b) {
		return "", errors.New("passwords do not match")
	}
	return string(a), nil
}

type anchors []string

func (a *anchors) String() string     { return strings.Join(*a, ",") }
func (a *anchors) Set(v string) error { *a = append(*a, v); return nil }

func run(prog, cmd string, args []string) error {
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	data := fs.String("data", "./data", "repository data directory")
	addr := fs.String("addr", ":8080", "listen address")
	username := fs.String("username", "", "user name")
	admin := fs.String("admin", "", "administrator user name")
	name := fs.String("name", "", "full name (printed on signatures)")
	email := fs.String("email", "", "email address")
	keyFile := fs.String("key", "", "SSH public key file (- for standard input)")
	role := fs.String("role", store.RoleProgrammer, "role")
	path := fs.String("path", "", "repository path")
	kind := fs.String("kind", "", "area kind")
	title := fs.String("title", "", "title")
	desc := fs.String("description", "", "description")
	members := fs.String("members", "", "comma separated user names")
	open := fs.Bool("open", false, "lift an area restriction")
	everyone := fs.String("everyone", "", "area access for non-members: contributor, reader or none")
	remove := fs.Bool("remove", false, "area member: remove the user from the area's members")
	publicURL := fs.String("public-url", "", "the address users reach the server at; wlw sign-ins must be signed for it")
	keyPath := fs.String("secret-key", os.Getenv(SecretKeyEnv(prog)), "the key file that encrypts two-factor secrets (default DIR/"+store.SecretKeyName+")")
	all := fs.Bool("all", false, "reset-2fa: remove every user's authenticator app")
	out := fs.String("out", "", "backup: the new directory to write the copy to")
	var anc, proxies anchors
	fs.Var(&anc, "anchor", "anchor JSON file from '"+prog+" checkpoint' (repeatable)")
	fs.Var(&proxies, "trusted-proxy", "reverse proxy address or CIDR prefix whose X-Forwarded-For names the client (repeatable, or comma separated)")
	fs.Parse(args)
	// Every argument belongs to a flag. One that does not would end the
	// flags there: "area restrict --path S/QC x --open" would restrict.
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q: every argument of %s %s is a flag or a flag's value", fs.Arg(0), prog, cmd)
	}

	st, statErr := os.Stat(filepath.Join(*data, "willow.db"))
	exists := statErr == nil && st.Size() > 0
	switch cmd {
	case "init":
		if statErr == nil {
			return fmt.Errorf("%s already contains a repository", *data)
		}
		if *admin == "" || *name == "" || *email == "" {
			return errors.New("usage: " + prog + " init --data DIR --admin USER --name \"Full Name\" --email E")
		}
	case "serve", "user add", "user add-key", "user set-password", "user set-email", "user set-role",
		"user deactivate", "user unlock", "user reset-2fa", "area add", "area restrict", "area access",
		"area member", "area members", "verify", "checkpoint", "backup":
		// Never create a repository by accident: a mistyped --data, or an
		// empty database file, must not become an empty repository that then
		// "passes" verification.
		if !exists {
			return noRepository(prog, *data)
		}
	default:
		return fmt.Errorf("%w %q", ErrUnknownCommand, cmd)
	}
	var initPassword string
	if cmd == "init" {
		// Ask before creating anything, so an abandoned prompt leaves nothing.
		pw, err := password("Administrator password: ", true)
		if err != nil {
			return err
		}
		initPassword = pw
	}
	_, objErr := os.Lstat(filepath.Join(*data, "objects"))
	if *keyPath == "" {
		*keyPath = filepath.Join(*data, store.SecretKeyName)
	}
	if cmd == "init" {
		// Claim the database file exclusively: if another init got there
		// while this one waited at the prompt, stop without touching it.
		// The repository is its owner's alone: the database holds
		// password hashes and e-mail addresses.
		if err := os.MkdirAll(*data, 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(filepath.Join(*data, "willow.db"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			if os.IsExist(err) {
				return fmt.Errorf("%s already contains a repository", *data)
			}
			return err
		}
		f.Close()
	}
	// abandonInit removes what this init created, so the corrected command
	// can run: willow.db is ours (claimed exclusively above) and so are its
	// sidecars, removed before it so the claim is held until they are gone;
	// objects is ours unless it was already there.
	abandonInit := func() {
		files := []string{"willow.db-wal", "willow.db-shm"}
		if objErr != nil {
			files = append(files, "objects")
		}
		for _, f := range append(files, "willow.db") {
			os.Remove(filepath.Join(*data, f))
		}
	}
	openRepo := store.Open
	if cmd != "init" {
		openRepo = store.OpenExisting // never create a repository by accident
	}
	opts := []store.Option{store.SecretKeyFile(*keyPath), store.CommandName(prog)}
	if cmd == "user reset-2fa" {
		// Deleting two-factor secrets needs no key, so this is the way back
		// from a lost one.
		opts = append(opts, store.WithoutSecretKey())
	}
	s, err := openRepo(*data, opts...)
	if err != nil {
		if cmd == "init" {
			abandonInit()
		}
		return err
	}
	defer s.Close()

	switch cmd {
	case "init":
		if _, err := s.CreateUser(nil, *admin, *name, *email, initPassword, store.RoleAdmin); err != nil {
			s.Close()
			abandonInit()
			return err
		}
		fmt.Printf("Initialised a Willow repository in %s with administrator %s\n", *data, *admin)
	case "serve":
		trusted, err := api.ParseTrustedProxies(proxies)
		if err != nil {
			return err
		}
		site, err := docs.Load()
		if err != nil {
			return err
		}
		apiServer := &api.Server{Store: s, TrustedProxies: trusted}
		if *publicURL != "" {
			if apiServer.PublicURL, err = PublicURL(*publicURL); err != nil {
				return err
			}
		} else {
			log.Printf("No --public-url: wlw can sign in only through localhost. Set it so other computers can.")
		}
		mux := http.NewServeMux()
		mux.Handle("/api/v1/", http.StripPrefix("/api/v1", apiServer.Handler()))
		mux.Handle("/docs/", site.Handler())
		mux.Handle("GET /docs", http.RedirectHandler("/docs/", http.StatusMovedPermanently))
		mux.Handle("GET /{$}", http.RedirectHandler("/docs/", http.StatusFound))
		ln, err := net.Listen("tcp", *addr)
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		log.Printf("Willow serving %s on %s", *data, *addr)
		return Serve(ctx, ln, logRequests(mux))
	case "user add":
		if *username == "" || *name == "" || *email == "" {
			return errors.New("usage: " + prog + " user add --username U --name \"Full Name\" --email E")
		}
		pw, err := password("Password for "+*username+": ", true)
		if err != nil {
			return err
		}
		u, err := s.CreateUser(nil, *username, *name, *email, pw, *role)
		if err != nil {
			return err
		}
		fmt.Printf("Added %s (%s), role %s\n", u.Username, u.FullName, u.Role)
	case "user add-key":
		if *username == "" || *keyFile == "" {
			return errors.New("usage: " + prog + " user add-key --username U --key FILE.pub")
		}
		var b []byte
		if *keyFile == "-" {
			b, err = io.ReadAll(stdin)
		} else {
			b, err = os.ReadFile(*keyFile)
		}
		if err != nil {
			return err
		}
		u, err := s.UserByName(*username)
		if err != nil {
			return err
		}
		k, err := s.AddSSHKey(store.System, u, *title, string(b))
		if err != nil {
			return err
		}
		fmt.Printf("Added SSH key %s (%s) to %s\n", k.Fingerprint, k.Title, u.Username)
	case "user set-password":
		if *username == "" {
			return errors.New("usage: " + prog + " user set-password --username U")
		}
		if _, err := s.UserByName(*username); err != nil {
			return fmt.Errorf("%s: %w", *username, err)
		}
		pw, err := password("New password for "+*username+": ", true)
		if err != nil {
			return err
		}
		if err := s.ResetPassword(store.System, *username, pw); err != nil {
			return err
		}
		fmt.Printf("Set a new password for %s and revoked their tokens\n", *username)
	case "user set-email":
		if *username == "" || *email == "" {
			return errors.New("usage: " + prog + " user set-email --username U --email E")
		}
		if err := s.SetEmail(store.System, *username, *email); err != nil {
			return err
		}
		fmt.Printf("Changed the email address of %s to %s\n", *username, *email)
	case "user set-role":
		if *username == "" || !flagSet(fs, "role") {
			return errors.New("usage: " + prog + " user set-role --username U --role admin|programmer|viewer")
		}
		if err := s.SetUserRole(store.System, *username, *role); err != nil {
			return err
		}
		fmt.Printf("%s is now %s\n", *username, map[string]string{store.RoleAdmin: "a site administrator",
			store.RoleProgrammer: "a programmer", store.RoleViewer: "a read-only user"}[*role])
	case "user deactivate":
		if err := s.SetUserActive(store.System, *username, false); err != nil {
			return err
		}
		fmt.Printf("Deactivated %s and revoked their tokens\n", *username)
	case "user unlock":
		if err := s.Unlock(store.System, *username); err != nil {
			return err
		}
		fmt.Printf("Unlocked %s: their failed password attempts are cleared\n", *username)
	case "user reset-2fa":
		if *all {
			if *username != "" {
				return errors.New("usage: " + prog + " user reset-2fa (--username U | --all)")
			}
			names, kept, err := s.ResetAllTwoFactor(store.System)
			if err != nil {
				return err
			}
			if len(kept) > 0 {
				fmt.Printf("Removed the authenticator app of %s; they keep two-factor authentication with their security keys\n", strings.Join(kept, ", "))
			}
			if len(names) == 1 {
				fmt.Print("Turned off two-factor authentication for 1 user")
			} else {
				fmt.Printf("Turned off two-factor authentication for %d users", len(names))
			}
			if len(names) > 0 {
				fmt.Printf(" (%s); they sign in with their password alone until they set it up again", strings.Join(names, ", "))
			}
			fmt.Println()
			return nil
		}
		if *username == "" {
			return errors.New("usage: " + prog + " user reset-2fa (--username U | --all)")
		}
		if err := s.ResetTwoFactor(store.System, *username); err != nil {
			return err
		}
		fmt.Printf("Turned off two-factor authentication for %s; they sign in with their password alone until they set it up again\n", *username)
	case "area add":
		if err := s.CreateArea(store.System, store.Area{Path: *path, Kind: *kind, Title: *title, Description: *desc}); err != nil {
			return err
		}
		fmt.Printf("Registered %s %s\n", *kind, *path)
	case "area restrict":
		var ms []string
		for _, m := range strings.Split(*members, ",") {
			if m = strings.TrimSpace(m); m != "" {
				ms = append(ms, m)
			}
		}
		if err := s.SetAreaAccess(store.System, *path, !*open, ms); err != nil {
			return err
		}
		fmt.Printf("Updated access to %s\n", *path)
	case "area access":
		if *path == "" || *everyone == "" {
			return errors.New("usage: " + prog + " area access --path P --everyone contributor|reader|none")
		}
		if err := s.SetAreaEveryone(store.System, *path, *everyone); err != nil {
			return err
		}
		fmt.Printf("Updated access to %s: everyone else is %s\n", *path, map[string]string{store.EveryoneContribute: "a contributor",
			store.EveryoneRead: "a reader", store.EveryoneNone: "kept out (members only)"}[*everyone])
	case "area member":
		r := *role
		if *remove {
			r = ""
		} else if !flagSet(fs, "role") {
			return errors.New("usage: " + prog + " area member --path P --username U (--role admin|contributor|reader | --remove)")
		}
		if err := s.SetAreaMember(store.System, *path, *username, r); err != nil {
			return err
		}
		if r == "" {
			fmt.Printf("Removed %s from the members of %s\n", *username, *path)
		} else {
			fmt.Printf("%s is now %s of %s\n", *username, map[string]string{store.ProjectAdmin: "an admin",
				store.ProjectContributor: "a contributor", store.ProjectReader: "a reader"}[r], *path)
		}
	case "area members":
		p, err := core.MustFilePath(*path)
		if err != nil {
			return err
		}
		ms, err := s.AreaMembers(p)
		if err != nil {
			return err
		}
		if len(ms) == 0 {
			fmt.Printf("%s has no members\n", p)
		}
		for _, m := range ms {
			fmt.Printf("%-12s %-20s %s\n", m.Role, m.Username, m.FullName)
		}
	case "verify":
		var as []store.Anchor
		for _, f := range anc {
			b, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			var a store.Anchor
			if err := json.Unmarshal(b, &a); err != nil {
				return fmt.Errorf("%s: %w", f, err)
			}
			as = append(as, a)
		}
		rep, err := s.Verify(as)
		if err != nil {
			return err
		}
		fmt.Printf("Checked %d revisions, %d blobs, %d audit events, %d signatures, %d reviews, %d two-factor secrets\n",
			rep.Changesets, rep.Blobs, rep.Audit, rep.Signatures, rep.Reviews, rep.TwoFactor)
		fmt.Printf("Head r%d %s, audit #%d %s\n", rep.Head.Rev, rep.Head.ChangesetID, rep.Head.AuditSeq, rep.Head.AuditHash)
		if len(rep.Problems) > 0 {
			for _, p := range rep.Problems {
				fmt.Println("PROBLEM:", p)
			}
			return fmt.Errorf("%d integrity problems found", len(rep.Problems))
		}
		fmt.Println("All integrity checks passed.")
	case "checkpoint":
		rep, err := s.Verify(nil)
		if err != nil {
			return err
		}
		if len(rep.Problems) > 0 {
			return fmt.Errorf("refusing to checkpoint a repository that fails verification (%d problems)", len(rep.Problems))
		}
		b, _ := json.MarshalIndent(rep.Head, "", "  ")
		fmt.Println(string(b))
	case "backup":
		if *out == "" {
			return errors.New("usage: " + prog + " backup --data DIR --out NEWDIR")
		}
		rev, n, err := s.Backup(*out)
		if err != nil {
			return err
		}
		fmt.Printf("Backed up %s at r%d to %s (%d objects; the secret key is not in it)\n", *data, rev, *out, n)
		fmt.Printf("Check it with '%s verify --data %s'.\n", prog, *out)
	}
	return nil
}

// How long the server waits on a connection. A request's headers must
// arrive promptly, and a whole request or response within the time wlw
// itself allows a transfer, so a client that stalls cannot hold a connection
// open for ever.
const (
	headerTimeout   = 10 * time.Second
	transferTimeout = 5 * time.Minute
	idleTimeout     = 2 * time.Minute
	shutdownGrace   = 30 * time.Second
)

// Serve serves h on ln until ctx is done (willow serve: until it is
// interrupted or told to terminate). It then stops accepting connections and
// lets the requests in progress finish, for up to half a minute, before it
// returns: a commit under way when the service is restarted is completed and
// answered, not cut off with the client left guessing whether it happened.
func Serve(ctx context.Context, ln net.Listener, h http.Handler) error {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: headerTimeout, ReadTimeout: transferTimeout,
		WriteTimeout: 2 * transferTimeout, IdleTimeout: idleTimeout}
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	log.Printf("Stopping: finishing the requests in progress")
	grace, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(grace); err != nil {
		srv.Close()
		return fmt.Errorf("stopped with requests still in progress: %w", err)
	}
	<-failed // Serve has returned, and closed the listener
	return nil
}

func logRequests(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		h.ServeHTTP(w, r)
		if !strings.HasPrefix(r.URL.Path, "/docs/assets/") {
			log.Printf("%s %s %s", r.Method, r.URL.Path, time.Since(start).Round(time.Millisecond))
		}
	})
}

// flagSet reports whether name was given on the command line.
func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}
