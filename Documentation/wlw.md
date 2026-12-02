---
label: wlw
summary: the Willow version control client
---
## NAME

wlw - the Willow version control client

## SYNOPSIS

```synopsis
wlw [--json] [--server <url>] [--version] [--help]
    <command> [<args>]
```

## DESCRIPTION

Willow is a version control system for clinical statistical programming: the SAS, R, Python,
shell and Markdown code that turns trial data into CDISC SDTM and ADaM datasets and tables,
listings and figures. `wlw` is its command-line client.

Willow is *server-authoritative*. A Willow server ([willow(1)](/docs/willow)) holds the only repository. Commits, history,
blame and diffs are computed on the server, so there is nothing to push or pull, and every
change lands in one audit trail. A working copy (see [wlw-checkout(1)](/docs/wlw-checkout))
is optional and usually sparse: you check out one reporting effort, not the whole repository.

Every change is identified by one global, increasing revision number (`r1042`), which you can
cite in program headers and logs. A file can only be changed by the person holding its lock
(see [wlw-lock(1)](/docs/wlw-lock)); files you have not locked stay read-only in your working
copy.

On top of version control, Willow tracks each program's QC lifecycle, records electronic
signatures for QC, and records which program produced which output. See
[willowqc(7)](/docs/willowqc), [willowsignatures(7)](/docs/willowsignatures) and
[willowprovenance(7)](/docs/willowprovenance).

New users should start with [willowtutorial(7)](/docs/willowtutorial).

## OPTIONS

`--json`
:   Print machine-readable JSON instead of text, for editors, IDE extensions and scripts.
    Errors are printed as `{"error": "<code>", "message": "<text>"}` on standard output, and
    the exit status is non-zero. Supported by every command.

`--server` _&lt;url&gt;_
:   Talk to this Willow server instead of the one the current working copy uses, or the
    default set by [wlw-login(1)](/docs/wlw-login). A bare host such as `willow.example:8443`
    implies `https://`; see [wlw-login(1)](/docs/wlw-login).

`--version`
:   Print the version of `wlw` and exit.

`--help`
:   Print a summary of the commands and exit.

## WLW COMMANDS

### Working copy

[wlw-login(1)](/docs/wlw-login)
:   Sign in to a Willow server with an SSH key.

[wlw-checkout(1)](/docs/wlw-checkout)
:   Create a working copy of a repository directory.

[wlw-status(1)](/docs/wlw-status)
:   Show changed, added, removed, renamed, missing, untracked and conflicted files.

[wlw-update(1)](/docs/wlw-update)
:   Bring a working copy up to date with the server.

[wlw-add(1)](/docs/wlw-add)
:   Schedule new files to be added.

[wlw-rm(1)](/docs/wlw-rm)
:   Delete files and schedule their removal.

[wlw-mv(1)](/docs/wlw-mv)
:   Rename a file, keeping its history.

[wlw-chmod(1)](/docs/wlw-chmod)
:   Set or clear the executable flag.

[wlw-revert(1)](/docs/wlw-revert)
:   Discard local changes.

[wlw-diff(1)](/docs/wlw-diff)
:   Show local changes, or the changes between two revisions.

[wlw-commit(1)](/docs/wlw-commit)
:   Send changes to the server, which records a new revision.

[wlw-resolve(1)](/docs/wlw-resolve)
:   Settle a conflict found by an update.

### Locking

[wlw-lock(1)](/docs/wlw-lock)
:   Take the lock on files before editing them.

[wlw-unlock(1)](/docs/wlw-unlock)
:   Release locks.

[wlw-locks(1)](/docs/wlw-locks)
:   List locks.

### History

[wlw-log(1)](/docs/wlw-log)
:   Show the revisions that touched a path.

[wlw-show(1)](/docs/wlw-show)
:   Show one revision and its changes.

[wlw-blame(1)](/docs/wlw-blame)
:   Show who last changed each line of a file.

[wlw-cat(1)](/docs/wlw-cat)
:   Print a file as it is on the server.

### QC and provenance

[wlw-qc(1)](/docs/wlw-qc)
:   The QC lifecycle: request, approve, reject, link QC programs, declare dependencies.

[wlw-output(1)](/docs/wlw-output)
:   Record which program and inputs produced an output, and check whether it is current.

### Other

[wlw-whoami(1)](/docs/wlw-whoami)
:   Show the signed-in user.

## REPOSITORY PATHS

Repository paths use forward slashes and are relative to the repository root, for example
`CPD4417/STUDY201/CSR/adam/adsl.sas`. Inside a working copy, commands take paths relative
to the current directory; prefix a path with `//` to mean a repository path instead
(`wlw log //CPD4417/STUDY201`). Outside a working copy, paths are repository paths.

Every path segment must be portable to Windows, macOS and Linux: no `..`, no `.willow` (nor
its Windows short name, such as `WILLOW~1`), none of `<>:"|?*`, no control characters or
invisible formatting characters (zero-width and right-to-left marks), no name ending in a dot
or a space, no Windows device name such as `CON` or `AUX`, and valid UTF-8. New names are
stored in Unicode normalisation form C ([wlw-add(1)](/docs/wlw-add) converts them), and a new
file may not differ from an existing one only in letter case or Unicode normalisation, since
Windows and macOS would open the same file for both. Willow tracks regular files only:
symbolic links are refused, as they do not work on the Windows desktops a team shares code with.

## ENVIRONMENT

`WILLOW_CONFIG_DIR`
:   Where API tokens and the SSH key to renew them are recorded. Defaults to the operating system's user configuration
    directory plus `willow` (for example `~/.config/willow` on Linux and
    `%AppData%\willow` on Windows).

`WILLOW_CACHE_DIR`
:   The shared, content-addressed object cache. Defaults to the user cache directory plus
    `willow/objects`. Objects never change, so the cache never needs clearing; it is created
    readable by its owner only.

## FILES

`.willow/config.json`
:   The server, the repository directory the working copy maps, sparse includes, the last
    updated revision, and whether the file system keeps an executable bit (found when the
    working copy is first written to, as git finds `core.fileMode`).

`.willow/manifest.json`
:   The server version (content hash, revision and executable flag) each file is based on.

`.willow/pending.json`
:   Scheduled additions, removals and renames, and executable flags set with
    [wlw-chmod(1)](/docs/wlw-chmod) where the file system has no executable bit.

`.willow/attributes`
:   The repository's line-ending policy as of the last update; see
    [willowattributes(5)](/docs/willowattributes).

`.willow/conflicts.json`, `.willow/conflicts/`
:   Conflicts and the server versions of conflicted files.

`.willow/lock`
:   Locked by each `wlw` command that changes the working copy while it runs, so two commands
    (a terminal and an editor, say) never rewrite its state at once; the second waits up to 30
    seconds. Commands that only read it, such as `status`, `diff` and `log`, let go as soon as
    they have read it. The operating system releases the lock when a command exits, even if it
    crashes, so there is never a stale lock to remove. On a file system without locking (some
    network shares), commands run unlocked.

`.willowignore`
:   Extra ignore patterns; see [willowignore(5)](/docs/willowignore).

## EXIT STATUS

`wlw` exits with status 0 on success and 1 on any error. With `--json`, the error is
also printed as a JSON object.

## SEE ALSO

[willowtutorial(7)](/docs/willowtutorial), [willowglossary(7)](/docs/willowglossary),
[willow(1)](/docs/willow), [willowapi(7)](/docs/willowapi)
