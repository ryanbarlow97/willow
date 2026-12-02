---
label: mv
summary: Rename a file, keeping its history
---
## NAME

wlw-mv - Rename a file, keeping its history

## SYNOPSIS

```synopsis
wlw mv <path> <new-path>
```

## DESCRIPTION

Renames a tracked file in the working copy and schedules the rename for the next
[wlw-commit(1)](/docs/wlw-commit). The new name can be in another directory, which is
created if needed; a directory that is a symbolic link is refused. [wlw-status(1)](/docs/wlw-status) shows the file as `R`, with the name it
had; you can edit it before you commit, and the commit records both.

As with `svn move`, the server records the rename explicitly: the new path is added as a copy
of the old one, which is deleted in the same revision. Nothing is guessed from the content, so
the history is kept however much the file changes. [wlw-log(1)](/docs/wlw-log),
[wlw-blame(1)](/docs/wlw-blame) and the diff of the revision all follow the file back through its old names. Someone who cannot see the area a file came
from sees its history start at the rename.

Committing a rename needs the lock on the old path, as deleting it does, and the new path must
be free: nobody else may hold a lock on it, and it may not collide with an existing name, even
in letter case or Unicode normalisation. A rename that changes only letter case
(`ADSL.sas` to `adsl.sas`) is allowed, and works on Windows and macOS too. You can take the lock
before or after renaming: [wlw-lock(1)](/docs/wlw-lock) on the new name locks the old path
until you commit. Your lock then moves to the new path, without its comment, unless you pass
`--release`.

A renamed program starts again in the QC lifecycle under its new path, in development, as a
new program does: validation is tied to the path it was signed for. Whoever wrote the program
under its old name is still its author, so they cannot QC it under the new one.

Until the rename is committed the old name stays taken: it cannot be added again or be the
target of another rename.

[wlw-revert(1)](/docs/wlw-revert) on the new path undoes an uncommitted rename and restores the
file under its old name. [wlw-rm(1)](/docs/wlw-rm) on the new path deletes the file. If the old
path changes on the server before you commit, [wlw-update(1)](/docs/wlw-update) stops and asks
you to rename the file back first.

A new name not in Unicode normalisation form C is converted to it, as
[wlw-add(1)](/docs/wlw-add) does.

## EXAMPLES

```
$ wlw lock adam/adsl_draft.sas
$ wlw mv adam/adsl_draft.sas adam/adsl.sas
R adam/adsl.sas (from adam/adsl_draft.sas)
$ wlw commit -m "Rename ADSL program to the SAP name"
$ wlw log adam/adsl.sas
r12    2026-11-30T10:02  alice      Rename ADSL program to the SAP name
          R CPD4417/STUDY201/CSR/adam/adsl.sas (from CPD4417/STUDY201/CSR/adam/adsl_draft.sas@r9)
r9     2026-11-28T15:40  alice      ADSL: derive TRT01P
          M CPD4417/STUDY201/CSR/adam/adsl_draft.sas
```

## SEE ALSO

[wlw-add(1)](/docs/wlw-add), [wlw-rm(1)](/docs/wlw-rm), [wlw-log(1)](/docs/wlw-log),
[wlw-blame(1)](/docs/wlw-blame)
