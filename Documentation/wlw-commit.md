---
label: commit
summary: Record changes on the server
---
## NAME

wlw-commit - Record changes on the server

## SYNOPSIS

```synopsis
wlw commit -m <reason> [--release] [<path>...]
```

## DESCRIPTION

Sends your local changes to the Willow server, which records them as one new revision. There is
no local commit and nothing to push: the revision exists on the server, with a global number
(`r42`), as soon as the command returns.

The commit carries, for every file, the operation (add, modify or delete), the new content,
and the server version you based your edit on. The server checks everything in one
transaction and rejects the whole commit if any file fails:

- A reason for change is required (21 CFR Part 11 audit trail).
- You must hold the lock on every existing file you modify or delete, and nobody else may
  hold a lock on a file you add (see [wlw-lock(1)](/docs/wlw-lock)).
- No file may have changed on the server since the version you edited. Otherwise the commit
  fails with `out_of_date`; run [wlw-update(1)](/docs/wlw-update) first.
- New paths must be portable and must not collide, even in letter case, with existing files,
  directories, or other files in the same commit.
- You must be a contributor (or admin) of the project each file is in
  ([willowaccess(7)](/docs/willowaccess)); readers and read-only users cannot commit.

Files are always hashed before committing; timestamps are never trusted.

After a successful commit:

- Changing a controlled program, or a file a program declares as a dependency, returns that
  program to *development* if it was in QC or validated. Changing a linked QC program revokes
  a completed validation. The command prints every program whose validation was revoked.
- Your locks are kept, since you usually commit several times while developing a program;
  `--release` gives them back.
- Committed files stay writable only while you hold their lock.

## OPTIONS

`-m` _&lt;reason&gt;_
:   The reason for change. Required. Write it for an inspector: what changed and why, with
    the SAP, specification or protocol reference.

`--release`
:   Release your locks on the committed files.

_&lt;path&gt;_...
:   Commit only changes at or under these paths. By default, every change in the working copy
    is committed.

## EXAMPLES

```
$ wlw commit -m "ADSL: derive AGEGR1 per SAP section 6.2"
M CPD4417/STUDY201/CSR/adam/adsl.sas
Committed r11
  validation revoked: CPD4417/STUDY201/CSR/adam/adsl.sas is back in development
```

Commit one program and hand its lock back:

```
$ wlw commit -m "T14.3.1: add severity breakdown (SAP 9.4)" --release tlf/t_14_3_1_teae.sas
```

## SEE ALSO

[wlw-status(1)](/docs/wlw-status), [wlw-lock(1)](/docs/wlw-lock), [wlw-update(1)](/docs/wlw-update),
[willowqc(7)](/docs/willowqc), [willowformats(5)](/docs/willowformats)
