---
label: unlock
summary: Release locks
---
## NAME

wlw-unlock - Release locks

## SYNOPSIS

```synopsis
wlw unlock <path>...
wlw unlock --force --reason <reason> <path>...
```

## DESCRIPTION

Releases your locks, so someone else can change the files. Released files become read-only in
your working copy; uncommitted edits stay on disk.

An admin of the project ([willowaccess(7)](/docs/willowaccess)) can release another user's lock with `--force`, for example when a
programmer has left the study. A reason is required and recorded in the audit trail. The
former holder's uncommitted edits are not lost: their next [wlw-update(1)](/docs/wlw-update)
keeps them as a conflict if the file has changed.

You can also release a lock with [wlw-commit(1)](/docs/wlw-commit) `--release`.

Willow 0.1.0 locked a name as it was typed. A lock it left under another spelling of a file's
name (`ADAM/adsl.sas` for `adam/adsl.sas`) is released by typing that spelling. If the file's
own name is locked as well, that lock goes first.

## OPTIONS

`--force`
:   Admins of the project only: release a lock held by someone else.

`--reason` _&lt;reason&gt;_
:   Why the lock is being broken. Required with `--force`.

## EXAMPLES

```
$ wlw unlock adam/adsl.sas
Unlocked adam/adsl.sas
$ wlw unlock --force --reason "Programmer reassigned to study 305" tlf/f_14_2_1_pasi.R
```

## SEE ALSO

[wlw-lock(1)](/docs/wlw-lock), [wlw-locks(1)](/docs/wlw-locks)
