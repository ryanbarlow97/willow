# Willow: design

Willow is a version control system for clinical statistical programming
(SAS, R, Python, shell and Markdown code that produces CDISC SDTM and ADaM
datasets and tables, listings and figures). This document describes its engine, its
API, the `wlw` client and the `willow` server command. Grove, the web platform built on
Willow in the way GitHub or Azure DevOps sit on git, is a separate product with its own
design document; nothing here depends on it.

Willow is not a git or SVN wrapper. It takes specific ideas from three systems:

| Idea | From | Why it suits stats programming |
|---|---|---|
| The server is the single source of truth. Commits, history, blame and diffs are computed on the server; there is nothing to push | Scion (Anthropic) | One audit trail in one place, which is what 21 CFR Part 11 inspections want |
| A changeset records only the files it changed, with content addressed pointers to immutable blobs | Scion | Tamper evident storage; cost scales with the size of the change, not the repository |
| History, blame and path history are *derived data*, each defined recursively from its parent and cached | Scion (after Mononoke) | Fast queries without storing full trees per revision |
| The working copy is optional and sparse; tools can read and write through the API | Scion | A programmer checks out one reporting effort; batch runners and web front ends need no checkout |
| One global, monotonically increasing revision number (`r1042`) | SVN | Program headers, logs and outputs can cite a single short number |
| Per-file locks, required to modify an existing file, and read-only files until locked | SVN (`svn:needs-lock`) | One programmer owns a program at a time, which is how teams already work; no merge conflicts |
| Content hashing and review objects | git / GitHub | A familiar review workflow |

On top of these, Willow adds things neither git nor SVN has, because pharma needs them.
Each is described in detail below.

* A **program lifecycle** (`development` → `in_qc` → `validated`) tied to exact content.
* **Electronic signatures** that bind to everything a QC approval covers.
* **Independent QC and double programming** rules enforced by the server.
* **Delta QC**: reviewers see exactly what changed since the last validation.
* **Output provenance**: which code and inputs produced each dataset or table, and whether it is still current.
* A **hash-chained audit trail**, re-checkable at any time with `willow verify`.

## Non-goals

* Offline commits, distributed clones, push and pull. Clients are expected to be online.
  This is the main thing Willow gives up compared with git.
* General branching. Scion discourages refs other than main and release branches, and
  single-owner programs make branches unnecessary for day to day work. Reporting efforts
  (an interim analysis, the CSR, a DSUR) are directories, which is how teams already
  organise study folders. Copying a reporting effort to start a new one is planned as a
  server-side operation; copy commits will not count as authorship for QC independence.
* Storing data. Datasets (`.sas7bdat`, `.xpt`, `.parquet`, `.rds`) and rendered outputs are
  ignored by default; outputs are tracked by hash through provenance records instead.
* Multi-server scale-out. Scion's tiered caches exist for 25 million checkouts a day. A
  pharma statistical programming group is a few hundred people; one server process with
  SQLite and a blob directory is plenty, and keeps validation of the system itself simple.
  The data model does not rule out moving to Postgres and object storage later.

## Data model

```
blob          sha256 of the raw bytes → zlib compressed file on disk (immutable, fsynced)
changeset     rev (global int), id (sha256), parent id, author, message, server timestamp,
              list of (path, action A|M|D, blob, executable flag, copied-from path and rev)
              sorted by path
lock          path → owner, comment, time
program       path → role (production | qc), state, state rev, validated rev,
              linked QC program, declared dependencies
review (QC)   program, scope (pinned files), scope hash, requester, reviewer, state
signature     signer, printed name, meaning, scope (JSON) and scope hash, comment, server time, hash
output        output path and hash, program pin, dependency pins, inputs (hash + location),
              log blob, environment, run by, time (append only)
audit event   seq, time, user, action, target, detail, prev hash, hash
area          path → kind (compound, study, effort), title, restricted flag,
              access for everyone else (contributor | reader), members with a project role
              (admin | contributor | reader)
user          user name, printed full name, site role (admin | programmer | viewer), active
```

A changeset id is `sha256(canonical JSON of {v, rev, parent, author, message, time, changes})`.
Version 2 added each change's executable flag and copy source; changesets made before it keep
version 1 and verify as they always did.
Because it includes the parent id, rewriting any historical changeset breaks every later id.
There is no rebase, amend or history rewrite in Willow, by design: an audit trail is
append only.

Every hashed record is a frozen struct with a `"v"` version field, encoded as JSON with
sorted map keys and no HTML escaping (so a SAS `&macro` reference hashes as its literal bytes
and any external JSON tool can re-verify it). Changing a hashed record means adding a new
version, never editing an old one.

The tree at revision R for prefix P is derived: for each path under P, the latest change at
or before R, excluding deletes. With an index on (path, rev) this is one SQL query; at pharma
repository sizes (tens of thousands of files) it does not need Scion's skip lists.

Blame is derived recursively: blame(path, r) = attribute(blame(path, previous version), diff).
Results are cached in a `derived` table and can always be rebuilt.

A rename is recorded as SVN records `svn move`, not guessed from content as git does: the new
path is an add whose change names the path and revision it was copied from, and the old path
is deleted in the same changeset. History, log, blame, QC authorship and the revision's diff
follow the copy source. They stop at a source the reader cannot access, so a file renamed out
of a restricted area reveals nothing of its past there; the blame cache key names where its
chain starts, so readers with different access never share an attribution.

Each file also carries one permission, its executable flag (git's `100755`, SVN's
`svn:executable`), so a run-all script checks out runnable. No other permission is
versioned: working copies take theirs from the umask.

### Paths

Every path segment must be portable to Windows, macOS and Linux, because a team usually mixes
Windows SAS desktops with Linux compute servers. Willow rejects `..`, `.willow` (reserved for
working copy metadata) and its 8.3 short names (`WILLOW~1`, the hole git closed for `git~1`),
`<>:"|?*` and control characters, the invisible characters HFS+ ignores when comparing names
(zero-width and bidirectional marks, the list in git's `utf8.c`), invalid UTF-8, names ending in
a dot or space, and Windows device names (`CON`, `AUX`, `COM1`, `COM¹`, `CONIN$` and so on, with
or without an extension). A new path must be in Unicode normalisation form C, the form
keyboards type; `wlw add` renames a decomposed file name rather than store a second spelling
of it, as git and SVN would. A new file may not differ only in letter case (Unicode case
folding, not just ASCII) or Unicode normalisation from an existing file or directory, may not
sit under an existing file, and may not replace a directory. A commit that deletes or renames
a path frees its name, so a rename may change only letter case.

## Commits

A commit is one API call carrying the message and, per file, the operation (`add`, `modify`,
`delete` or `move`), the new blob and executable flag, and what the client based its edit on:
the revision and, for modify, delete and move, the blob it expects to replace (for a move, the
old path's). Blobs are uploaded first (the client asks
which hashes the server lacks). The server then, in one write transaction:

1. Rejects a viewer, and an empty message (the reason for change is mandatory).
2. For each file: rejects a base revision that does not exist yet; rejects the change if the
   path changed after the base revision or the server's current blob is not the stated base
   blob (`out_of_date`, fixed with `wlw update`); rejects an `add` of a path that exists and a
   `modify` or `delete` of one that does not; applies the path rules; drops unchanged files.
3. Requires the committer to hold the lock on every existing file they modify, delete or
   rename, and rejects adding a path someone else has locked.
4. Rejects a text file with CRLF line endings where the repository's line-ending policy says
   it is stored with LF, and a `.willowattributes` it cannot parse.
5. Rejects a commit with nothing left to change. Assigns `rev = head + 1`, computes the
   changeset id and stores it.
6. Applies lifecycle effects (see below). A rename retires the program at the old path and
   starts a new one at the new path, since validation is bound to a path.
7. Optionally releases the committer's locks on the committed paths; otherwise moves the
   committer's lock on a renamed file to its new path.
8. Appends an audit event.

This is SVN's commit model with Scion's "the server does the work" property: the client never
builds a tree or a commit object. Locks are kept after commit by default, since a programmer
usually commits many times while developing a program; `--release` hands them back.

## Locks

Locking a file from a working copy must state which version the client has; the server
refuses the lock if that copy is out of date, so nobody starts editing an old version after a
handover. Callers with no working copy (a web front end, a batch job) lock the head version
explicitly. In the working copy, tracked files are read-only unless you hold their lock, so SAS, RStudio and VS
Code warn before you edit a program someone else owns. An admin of the project can break a lock; a
reason is required and audited.

## Program lifecycle and QC

Every controlled program (`.sas .r .rmd .qmd .py .sh .sql`) has a lifecycle state:

```
development ──request QC (signed by author)──▶ in_qc ──approve (signed by reviewer)──▶ validated
     ▲                                           │
     └──── reject (findings), withdraw ──────────┘
     ▲
     └──── any commit to the program or a declared dependency (from in_qc or validated)
     └──── a commit to the linked QC program, or a change to the links (from validated)
```

* **Dependencies.** A program declares the files it `%include`s or `source()`s (shared macros,
  format catalogues). They are pinned in the review scope, shown in the delta diff, and a
  change to any of them revokes validation.
* **Double programming.** A production program can be linked to its independent QC program,
  which then has the `qc` role: it is shown with its production program rather than as a
  separate tracker row, and cannot be submitted for QC itself. While a program is in QC, the
  QC programmer can keep committing the QC program; its version is pinned when the review is
  approved.
* **Independence.** The requester cannot review their own request. The reviewer must not have
  authored any production change under review: everything since the last validated revision
  for a delta review, or the whole history for a first validation (dependencies included).
  For double programming, nobody who authored those production changes may have written any
  revision of the QC program.
* **Delta QC.** A review shows the program's diff from its last validated revision, and the QC
  program's and dependencies' diffs from the versions pinned by the previous approval.

## Electronic signatures

Requesting QC and approving QC are electronic signatures (21 CFR Part 11 §11.50, §11.70,
§11.200). At the moment of signing the user re-enters both user name and password, whatever
token they are using. The server records the signer's printed name, the meaning,
an optional comment and the server time, and binds the signature to the hash of the review
scope: the program, QC program and every dependency, each as path, revision and content hash,
plus the baseline revision. The scope is stored with the signature.

The approval transaction re-checks that the program and dependencies are exactly what the
review was opened on; otherwise the review must be re-requested. Each signature's hash is also
written into the audit chain, so deleting a signature row is detected.

## Output provenance

`wlw output record` registers an output with its content hash, the program and each declared
dependency pinned to committed content (the client refuses uncommitted changes and the server
re-checks every pin), the hashes and locations of its inputs, the log, and the environment.
Records are append only. The server derives a status each time an output is listed:

* `stale`: the program or a dependency changed since the run, or an input that is itself a
  recorded output (ADSL feeding ADAE) has since been regenerated or is itself stale.
* `unvalidated`: the code is current but not validated at that revision, or an upstream
  output is unvalidated.
* `validated`: produced by exactly the validated program and dependencies from validated
  upstream outputs.

Raw data delivered from outside Willow (EDC extracts, external SDTM) is identified only by
hash and location, so a changed external file is not detected until something records it.
Retaining the data itself, and an inspection export bundling it with the audit trail, are
planned.

## Integrity and the audit trail

Five failed signatures within 15 minutes lock the account out of signing for the rest of
that window (audited). Every mutating action, including failed sign-ins and failed
signatures, appends an audit event
whose hash covers the previous event's hash. `willow verify` re-checks:

* the changeset chain and every referenced blob;
* the audit chain;
* every signature hash, its scope hash, and its presence in the audit chain (both ways);
* that every approved review carries a matching approval signature;
* every review's program, requester, reviewer and state, every user's site role and active flag, and
  every comment, against what the audit chain recorded of them, so a row edited or removed
  in the database itself is noticed although it has no hash of its own;
* that each signature's program columns match the scope it signed, and that approvals were
  made by the review's assigned reviewer;
* that every validated program's current program, QC program and dependencies are exactly
  what its latest approval signed;
* every output record against a digest written into the audit chain, and every output log.

Both chains are internally consistent, so restoring an older copy of the whole database would
still verify. `willow checkpoint` prints an anchor (head revision and changeset id, audit
sequence and hash) to record outside the server: in a validation record, a ticket, or WORM
storage. `willow verify --anchor` then fails if either chain no longer contains it.

## Access control

Access has two levels, as on GitLab and Gitea. Every account has a *site role*: `admin` (site
administrator: users, every project, breaking locks), `programmer`, or `viewer` (a read-only
account, for statisticians, auditors and sponsors). Every registered area is a project, and gives
each user a *project role* there: `reader` (see and check out), `contributor` (also commit, lock,
request and perform QC, comment, record outputs) or `admin` (also manage the project's members
and access, register areas inside it, break locks and withdraw any QC request). A user's role at
a path is, in order: admin for site administrators; nothing under a restricted area they are not
a direct member of; their membership of the nearest area that lists them, so a study's members
carry their role into its reporting efforts unless an effort gives them another; and otherwise
the most limited "everyone else" setting of the areas around the path (contributor, or reader
when an area lets non-members only read). A viewer account is a reader at most. The store
checks the role inside each write's transaction, so the API, `wlw` and anything built on
them enforce the same rules. Users are deactivated, never deleted, so every audit entry
and signature keeps resolving to a person. An area can be restricted, for example an
unblinded DMC reporting effort: only its members and site administrators can see or change anything
under it (membership of an enclosing study does not open it), including fetching content by hash, and it is reported as not found to everyone
else. Outputs are only shown to users who can access every file they refer to. QC reviews are
shown to users who can access the program and its dependencies; a QC program in an area the
viewer cannot access is redacted from the review (its row, diff, and any comment or
conclusion that mentions it), so a production programmer kept from the QC code can still
see, discuss and withdraw their own request. Approving requires access to every file in
scope, checked again at the moment of signing. Non-administrators see only audit events for
paths they can access whose details mention no restricted area.
Referencing stored content in a commit or output requires having uploaded those bytes or
being able to read a file that holds them; knowing a hash is never enough.

Authentication follows git hosting: programs sign in with a key, and a password only ever
signs records. Every user has a unique email address (compared by a stored key: the local
part Unicode case-folded and NFC-normalised, the domain in lower-case IDNA A-label form, as
SQLite's `NOCASE` folds ASCII only) and a password, stored as a salted scrypt hash, which
they re-enter at each electronic signature. `wlw` never handles the password for anything
else: it signs in with an SSH key that an administrator registers for the user
(`willow user add-key`). Sign-in is challenge and response: the
server issues a one-time challenge, the client signs it in OpenSSH's SSHSIG format under the
namespace `willow-login@v1`, bound to the host it connected to, and the server checks it
against its configured public URL (`willow serve --public-url`; without one, only loopback
sign-ins are accepted), so a signature can be neither replayed nor relayed by another server
to this one. The resulting API token lasts 12 hours
and `wlw` silently renews it with the same key and user (the agent's key, or a key file),
never another; deleting the key revokes its tokens. The API accepts bearer tokens only.
An administrator resets a forgotten password with `willow user set-password`, which revokes
all of the user's tokens and is audited as `user.password_reset`.

A web sign-in (two-factor codes, security keys, trusted browsers, linked accounts) is not
the engine's. Grove, the web platform built on Willow, keeps its own in tables of its own
in the same database, as an extension (`store.Extension`): its changes run in the engine's
write transactions (`Update`), so they commit with the session they end or the audit event
that records them, and the engine calls it in the transactions that change a password,
deactivate a user or set an email address. What stays the engine's is what the limits and
the audit trail depend on: checking a password, counting every wrong guess, whatever is
being guessed at (`Attempt`), and issuing and revoking tokens. A repository an extension
has opened is marked as its own, and `willow` then refuses it rather than change a
password without the rest. `willow verify` still checks what is the engine's in it, and
only reads.

## Working copies (`wlw`)

```
<workspace>/.willow/config.json      server URL, repository root it maps to, sparse includes, rev, whether files have an execute bit
<workspace>/.willow/manifest.json    path → blob, rev, size, mtime, executable flag (base version of each file)
<workspace>/.willow/pending.json     explicit adds, removes and renames; flags set where there is no execute bit
<workspace>/.willow/attributes       the repository's line-ending policy as of the last update
<workspace>/.willow/conflicts/       server versions of conflicted files
<user cache dir>/willow/objects      shared blob cache (immutable, so safe to share)
<user config dir>/willow/            per server: API token, expiry, SSH key fingerprint and file (owner-only permissions)
```

A workspace maps one repository directory (usually a reporting effort, such as
`CPD4417/STUDY201/CSR`) onto a local directory. Sparse includes narrow it further. Files are
fetched by walking the tree and downloading blobs the cache lacks; every fetch names an
immutable object, so it is cacheable and resumable. Revisions can be mixed per file, as in SVN.

`wlw status` uses size and modification time as a hint, rehashing any file whose timestamp is
close to when the manifest was written (coarse timestamps on network shares). That time is read
from the file system's own clock (the modification time of a file created there as the save
begins), as git takes its index's from the index file, so both timestamps come from the same
clock, and an edit made during a slow save stays racy. As git does for
its index ("racy git"), every save of the manifest first hashes the entries that were racy at
the previous save, and smudges any whose content changed, so a same-tick edit is never hidden
once the window has passed. Commit, update and revert always hash content and never trust
timestamps. New files must be added explicitly (`wlw add`), as in SVN, so scratch files are
never committed by accident. Datasets, logs and listings are ignored by default, and
`.willowignore` can extend the list; matching ignores letter case, because history cannot be
rewritten and a dataset committed as `ADSL.SAS7BDAT` could never be purged. Only regular files
are tracked: a symbolic link is refused rather than followed, so nothing outside the workspace
is committed through one.

Every `wlw` command takes an operating system lock on `.willow/lock` before reading the
workspace state, the equivalent of git's `index.lock` and SVN's working copy lock, so an
editor polling `wlw status` cannot interleave with an update and lose its manifest changes.
Commands that never save release it once the state is read. Unlike a lock file, the system
releases it when the process dies, so no cleanup step is ever needed; on a file system
without locking (some network shares), commands run unlocked. `wlw update` saves the files it has already changed if a later step fails, and only
moves the workspace revision when it completes. `wlw rm` refuses files with uncommitted
changes unless `--force` is given, as `git rm` and `svn delete` do.

Checked-out files and directories get the permissions the umask allows, found as SVN finds
them (by creating a file and reading its mode back), less the write bits until the file is
locked; locking adds back only the write bits the umask allows. An executable file also gets
execute permission wherever it has read permission. Where the owner execute bit is real, it
is the file's executable flag, as in git; wlw checks once whether a bit can be set and
cleared and keeps the answer in the workspace configuration, as git does with
`core.fileMode`, and on Windows and shares that cannot keep one, `wlw chmod` records the flag
instead. `wlw mv` renames a file and records the rename for the next commit;
an update keeps it unless the old path changed on the server, when it stops and asks for the
rename to be undone first. On macOS, names read from the file system are composed to NFC, as
git's `core.precomposeUnicode` does.

If `wlw update` finds a file changed both locally and on the server (for example after a lock
handover), it never touches the local bytes: it stores the server version under
`.willow/conflicts`, records whether the conflict is a modify, delete or add, and blocks
committing that file until `wlw resolve --mine` or `--theirs`.

Every `wlw` command accepts `--json` so editors (VS Code first) can drive it as a backend.

## Diffs

Diffs compare raw lines: a carriage return stays part of its line, so converting a file
between LF and CRLF shows up as a change, as it changes the file's hash. Diffs also carry notes
for line-ending changes, an added or removed final newline, and executable flag changes. A
renamed file is diffed against the file it was renamed from.

To keep line endings from changing at all, a repository can have a line-ending policy:
`.willowattributes` at its root, a subset of git's `.gitattributes` (`text`, `text=auto`,
`-text`/`binary`, `eol=lf|crlf`), inherited by every path as `svn:auto-props` on a root is.
Text under the policy is stored with LF. `wlw` converts CRLF to LF when it commits and writes
the policy's line endings when it checks out, and compares the stored form, so a file saved
with the other line endings is unchanged. The server refuses CRLF text under the policy from
any client. Content committed with CRLF before the policy stays as it is until next edited,
so adding a policy changes nothing by itself. Identical content never
produces a diff, binary or not. The Myers diff is capped at an edit distance of 2,000 lines;
beyond that a change is shown as a full replacement, never as "no change".

## Stack

Go, a single static binary for each of `wlw` (the client) and `willow` (the server and its
administration commands), cross compiled for Windows, Linux and macOS. SQLite via the pure
Go `modernc.org/sqlite` driver (no cgo), blobs on the local file system. `willow serve`
serves the JSON API under `/api/v1` and the reference documentation under `/docs`, and
nothing else. The documentation is server rendered `html/template` pages with a little
plain JavaScript; its styles, script and icon font are built from `web/` and embedded in the
binary, so `go build` does not need Node. `willow-docs` writes the same pages as a static
site.
