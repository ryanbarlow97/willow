---
label: lock
summary: Take the lock on files before editing them
---
## NAME

wlw-lock - Take the lock on files before editing them

## SYNOPSIS

```synopsis
wlw lock [-m <comment>] <path>...
```

## DESCRIPTION

A lock gives you exclusive ownership of a file: only the lock holder can commit changes to it
or delete it. This matches how statistical programming teams already work, with one
programmer per program, and means changes to the same file never need merging.

Taking a lock makes the file writable in your working copy. Files you do not hold the lock on
are kept read-only.

A lock request states which version of each file you have. The server refuses the lock if
your copy is out of date, so you never start editing an old version after someone hands a
program over; run [wlw-update(1)](/docs/wlw-update) and lock again.

You can also lock a path that does not exist yet, to reserve it for a new program. The name
must be one a commit could add: a name that differs from an existing file's only in letter
case is refused. In a working copy, a name typed in another letter case than the file is
tracked under is a lock on that file.

Locks are all or nothing: if any file cannot be locked, none are. Every lock is recorded in
the audit trail with its comment.

## OPTIONS

`-m` _&lt;comment&gt;_
:   Say what you are changing. Shown to others by [wlw-locks(1)](/docs/wlw-locks).

## EXAMPLES

```
$ wlw lock -m "derive AGEGR1" adam/adsl.sas
Locked CPD4417/STUDY201/CSR/adam/adsl.sas
$ wlw lock tlf/t_14_3_1_teae.sas
wlw: CPD4417/STUDY201/CSR/tlf/t_14_3_1_teae.sas is already locked by dev
```

## SEE ALSO

[wlw-unlock(1)](/docs/wlw-unlock), [wlw-locks(1)](/docs/wlw-locks), [wlw-commit(1)](/docs/wlw-commit)
