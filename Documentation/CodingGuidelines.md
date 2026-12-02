Coding Guidelines
=================

Like other projects, we also have some guidelines for our code. For
Willow in general, a few rough rules are:

 - Most importantly, we never say "it's in the language standard, or
   everyone does it, so it's fine". Willow keeps records people rely
   on in regulated work, on Windows desktops and Linux servers alike;
   a change is right when it is right for them.

 - Make your code readable and sensible, and don't try to be clever.

 - Read the code around the place you are changing and write yours the
   same way. Fixing the style of code you are not otherwise changing
   belongs in its own commit, if anywhere.

As for more concrete guidelines, they follow. When in doubt, look at
how the existing code does it.

## What must not change

Some properties are the point of the system. A patch that weakens one
needs a very good reason, and is discussed in an issue first.

 - History is append only. There is no amend, rebase or delete, and
   no "administrator override" that edits a changeset, a signature, an
   output record or an audit event.

 - Every hashed record is a frozen struct with a `"v"` version field.
   Changing what is hashed means adding a new version and keeping the
   code that verifies the old one; never edit a version that has
   shipped. `willow verify` must keep verifying every repository an
   earlier release wrote.

 - Rules are enforced by the server, inside the write's transaction,
   in the `store` package. The API and the commands call the store;
   they never re-implement a rule, and nothing that reaches the
   repository goes around the store.

 - What only a server built on Willow needs is that server's code. It
   keeps its tables in the repository as a `store.Extension` and
   changes them only through `Update`, with the audit event in the
   same transaction. It never writes Willow's tables, but for keys of
   its own in `meta`, and Willow never names its tables.

 - Every change to a repository appends an audit event, including the
   refusals that matter (a failed sign-in, a failed signature).

 - The client never trusts a timestamp to decide what to commit, never
   overwrites a local edit, and never writes outside its workspace.

## Go

 - The code is formatted with `gofmt` and passes `go vet`; `make
   style` runs both, and so does the `check-style` workflow.

 - No cgo. Every program must cross compile from any platform to
   Windows, Linux and macOS, on amd64 and arm64; CI builds them all.
   Code that differs by operating system goes in the `compat`
   package, in `_unix.go`, `_windows.go` and `_other.go` files with
   the same functions, as `compat/flock_*.go` does, not behind
   `runtime.GOOS` checks scattered through the logic.

 - Think twice before adding a dependency. The standard library is
   preferred, then `golang.org/x`; anything else needs a reason in the
   commit message, a license compatible with the GPLv2, and no cgo.

 - Packages have one job, named in the package comment:
   `core` (hashing, path rules, errors), `blob` (the object store),
   `diff`, `sshauth`, `store` (the repository engine), `api` (the JSON
   API, server and request types), `admin` (the `willow` command),
   `builtin` (the `wlw` command), `client` (working copies and the
   API client), `compat` (what each operating system does its own
   way) and `Documentation` (the reference and its renderer).
   Dependencies run one way: `store` does not import `api`, and
   nothing imports a `cmd`.

 - Each `wlw` command is the file in `builtin` named after it, as its
   page is: `wlw commit` is `builtin/commit.go` and
   `Documentation/wlw-commit.md`. `cmd/wlw` only starts it.

 - `store`, `api`, `core`, `diff`, `sshauth`, `admin` and
   `Documentation` are imported by other programs built on Willow.
   Treat their exported names as an interface: do not rename or remove
   one in passing, and say so in the commit message when a change to
   one is intended.

 - An error a user will see is a `*core.Error` with a stable `Code`
   and an HTTP status, made with the helpers in `core` (`BadRequest`,
   `NotFound`, `StateError`, ...). Programs switch on the code, people
   read the message.

 - Comments say why, not what. Write them for the reader who knows Go
   but not this code: what the function promises, what it must never
   do, and which case made the odd-looking line necessary. A comment
   that names the bug it prevents is worth more than one that repeats
   the code. Do not leave commented-out code.

 - Do not paper over an error. Return it with enough context to act
   on; a `_ =` on an error needs a comment that says why losing it is
   safe.

 - A test is named for the behaviour it protects and starts with a
   comment that states it. Tests use real repositories in
   `t.TempDir()` and real HTTP servers from `net/http/httptest`, not
   mocks of the store. A test that depends on timing, the network or
   the order of a map is a bug.

 - The test of a package is beside it. A test that runs a program as
   its user does, and checks what it prints and how it exits, is in
   `t`.

## Paths, files and platforms

 - Repository paths are checked by `core` (`core.MustFilePath` and
   friends). Never build one by joining strings, and never use
   `path/filepath` on a repository path or `path` on a local one.

 - Assume a case-insensitive, case-preserving file system, a network
   share with coarse timestamps and no locking, CRLF line endings and
   a virus scanner holding files open: all of them are normal on the
   desktops `wlw` runs on.

 - Writing a file a user would miss is done by writing a temporary
   file beside it and renaming it into place.

## Messages and output

 - Error messages say what is wrong and, when there is one, what to
   run to fix it: `out of date; run 'wlw update'`. They name commands
   the way a user types them.

 - Do not blame the user, and do not hide the reason. "not found" is
   used for things the caller may not know exist; say more when saying
   more gives nothing away.

 - Every `wlw` command accepts `--json`, and editors are built on that
   output. A field, once shipped, keeps its name and meaning; add
   fields, do not change them.

 - A command that changes something says what it did in one line.

## Documentation

 - Every command has a page, `Documentation/wlw-<command>.md` or
   `Documentation/willow-<command>.md`, in the layout of a manual
   page: NAME, SYNOPSIS, DESCRIPTION, OPTIONS, EXAMPLES, SEE ALSO.
   Guides are `Documentation/willow<topic>.md`. A change to behaviour
   changes the page in the same pull request.

 - The synopsis uses the notation of the existing pages: `<placeholder>`
   for a value, `[optional]`, `a|b` for alternatives and `...` for a
   repeat. Options are a definition list, one entry per option.

 - Examples are things a reader can run, with the output the command
   really prints.

 - Write plain sentences for someone who programs in SAS or R and has
   not used a version control system. Say what a command does before
   how it does it, and define a term on the page that first uses it or
   in `Documentation/willowglossary.md`.

 - The reference is written in British English ("initialise",
   "licence" as a noun in prose), except for names taken from
   elsewhere, such as the GNU General Public License.

## Web assets

The reference's style sheet, script and icon font are built from
`web/` into `Documentation/assets` and committed, so that building
Willow needs only Go. Edit the sources (`web/src`, `web/scripts`, and
`Documentation/assets/docs.css`, which is written by hand), never the
generated files, and commit the rebuilt assets with the change that
needed them.
