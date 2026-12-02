---
label: willow
summary: the Willow server and its administration commands
---
## NAME

willow - the Willow server and its administration commands

## SYNOPSIS

```synopsis
willow <command> --data <dir> [<options>]
willow --version
```

## DESCRIPTION

`willow` creates, serves, administers and verifies a Willow repository on the computer that
holds it. [willow-serve(1)](/docs/willow-serve) serves the Willow JSON API (`/api/v1`, used by
[wlw(1)](/docs/wlw), editors and batch jobs) and this reference (`/docs`) from one process.
Every other command runs offline against the data directory.

A repository is a directory holding `willow.db` (SQLite metadata, changesets, locks, reviews,
signatures, outputs and the audit trail) and `objects/` (content-addressed file contents).
Back them up with [willow-backup(1)](/docs/willow-backup), which copies both as they are at
one moment, also while the server runs; a copy of the files of a running server can be
missing its newest revisions.

Commands other than `init` refuse to run on a directory without a repository, so a mistyped
`--data` can never create an empty one.

Administration commands are recorded in the audit trail as the user `system`. Passwords are
asked for at the terminal, or read from the first line of standard input when that is not a
terminal.

## WILLOW COMMANDS

[willow-init(1)](/docs/willow-init)
:   Create a repository and its first administrator.

[willow-serve(1)](/docs/willow-serve)
:   Serve the API and the documentation.

[willow-user(1)](/docs/willow-user)
:   Add, deactivate and unlock users, change site roles, reset passwords, change email
    addresses, and register SSH keys.

[willow-area(1)](/docs/willow-area)
:   Register compounds, studies and reporting efforts; manage their members and access.

[willow-verify(1)](/docs/willow-verify)
:   Re-check every hash chain, object, signature and output record.

[willow-checkpoint(1)](/docs/willow-checkpoint)
:   Print an anchor to keep outside the server.

[willow-backup(1)](/docs/willow-backup)
:   Copy a repository, also while it is being served.

## GROVE

Grove is a web platform built on Willow, and a separate product: it adds a web interface to
the same repository. Its command, `grove`, accepts every command above except `serve` as
`grove <command>` and runs the same code. Its own `grove serve` serves the same API and
reference with the web interface beside them. Nothing on these pages needs Grove.

Grove keeps its web sign-in in the repository, in tables of its own. A repository Grove has
used is run with `grove` from then on: `willow` refuses it and says so. Only
[willow-verify(1)](/docs/willow-verify) still works on it, as it only reads.

## OPTIONS

`--data` _&lt;dir&gt;_
:   The repository directory. Defaults to `./data`.

`--version`
:   Print the version and exit.

`--help`
:   Print a summary of the commands and exit.

## SEE ALSO

[willowtutorial(7)](/docs/willowtutorial), [willowaccess(7)](/docs/willowaccess),
[willowapi(7)](/docs/willowapi)
