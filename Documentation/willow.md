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
missing its newest revisions. Willow's secret key, which encrypts two-factor secrets
([willowaccess(7)](/docs/willowaccess)), is in `secret.key` there unless `--secret-key` names
another file. Back it up separately, leaving it out of the repository's backups: a backup
that holds both the database and the key lets anyone who has it read the secrets.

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
`grove <command>` and runs the same code, so `grove init` and `willow init` do the same
thing. Its own `grove serve` serves the same API and reference with the web interface beside
them. Nothing on these pages needs Grove.

## OPTIONS

`--data` _&lt;dir&gt;_
:   The repository directory. Defaults to `./data`.

`--secret-key` _&lt;file&gt;_
:   The secret key file, for every command. Defaults to `secret.key` in the data directory.
    If it does not exist and nothing is encrypted yet, it is made: 32 random bytes,
    base64-encoded on one line. On Unix it is made readable only by its owner, and Willow
    refuses a key file that other users can read (`chmod 600` or `400` it). On Windows, file
    modes do not apply: restrict the folder that holds the key with its access list before
    Willow makes it. To keep the key apart from the data, make it with
    `willow init --secret-key` (or move it there and pass the option from then on).

`--version`
:   Print the version and exit.

`--help`
:   Print a summary of the commands and exit.

## ENVIRONMENT

`WILLOW_SECRET_KEY_FILE`
:   The secret key file, when `--secret-key` is not given.

## SEE ALSO

[willowtutorial(7)](/docs/willowtutorial), [willowaccess(7)](/docs/willowaccess),
[willowapi(7)](/docs/willowapi)
