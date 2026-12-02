---
label: willow backup
summary: Copy a repository, also while it is being served
---
## NAME

willow-backup - Copy a repository, also while it is being served

## SYNOPSIS

```synopsis
willow backup --data <dir> --out <new-dir>
```

## DESCRIPTION

Writes a complete copy of the repository in _&lt;dir&gt;_ to _&lt;new-dir&gt;_: the database as
one consistent snapshot, and every object it names, each checked against its hash. It prints
the revision the copy is at. It can run while [willow-serve(1)](/docs/willow-serve)
is serving the repository, and nobody has to stop working.

Use this command, not a copy of the files, to back up a running server. The newest
revisions are in a file beside `willow.db` until the database folds them in, so a copy of
`willow.db` and `objects/` alone can be missing them and still pass
[willow-verify(1)](/docs/willow-verify). Copying the files is safe only while no `willow`
command is running.

The copy is a repository: to restore it, put it where the server's `--data` points, or check
it where it is with `willow verify --data` _&lt;new-dir&gt;_. Record an anchor with
[willow-checkpoint(1)](/docs/willow-checkpoint) before you take a backup, and verify the
restored copy against it.

The secret key that encrypts two-factor secrets (`secret.key`) is not copied. Keep a copy of
it somewhere else: a backup that holds both the database and the key lets anyone who has it
read the secrets. A restored repository that has two-factor secrets needs the key beside it
(or `--secret-key`) before any command will run.

## OPTIONS

`--data` _&lt;dir&gt;_
:   The repository to copy.

`--out` _&lt;new-dir&gt;_
:   Where to write the copy. It must not exist yet, or be empty: a backup never overwrites
    another.

## EXAMPLES

```
$ willow backup --data /srv/willow --out /backup/willow-2026-12-02
Backed up /srv/willow at r12 to /backup/willow-2026-12-02 (18 objects; the secret key is not in it)
Check it with 'willow verify --data /backup/willow-2026-12-02'.
```

## SEE ALSO

[willow-verify(1)](/docs/willow-verify), [willow-checkpoint(1)](/docs/willow-checkpoint)
