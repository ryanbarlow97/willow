---
label: update
summary: Bring a working copy up to date
---
## NAME

wlw-update - Bring a working copy up to date

## SYNOPSIS

```synopsis
wlw update [--rev <n>]
```

## DESCRIPTION

Brings every file in the working copy to the latest revision, or to revision _&lt;n&gt;_.
Unchanged files are replaced, new files are downloaded, and files deleted on the server are
removed.

Local edits are never overwritten, and a file is checked again once its new version has been
downloaded, so a save made in the meantime is kept too. If a file changed both locally and on
the server (usually after a lock was handed over or broken), `update` keeps your bytes, stores
the server version under `.willow/conflicts/`, and marks the file as conflicted (`C`). A
conflicted file cannot be committed until you settle it with
[wlw-resolve(1)](/docs/wlw-resolve). The conflict kinds are:

`modify`
:   The file changed on both sides, or you scheduled a removal of a file that has since
    changed on the server, if only in its executable flag.

`delete`
:   The file was deleted on the server while you changed it.

`add`
:   A new server file has the same path as an untracked local file with different content.

Update only deletes a local file when the server confirms that the file is absent at the new
revision. If you removed the file yourself with [wlw-rm(1)](/docs/wlw-rm) and have since
written a file at its name, that file stays, untracked. Files you have lost access to (for
example because an area was restricted) are left
in place, and directories emptied by deletions are cleared away. A revision newer than the
server's head is refused.

A file whose executable flag alone changed on the server gets the new flag, unless you changed
the flag yourself. Files are written with the repository's line-ending policy as of the new
revision ([willowattributes(5)](/docs/willowattributes)).

A file you renamed but have not committed ([wlw-mv(1)](/docs/wlw-mv)) stays renamed. If its old
path changed on the server, or someone added a file at its new path, `update` stops before
changing anything and asks you to rename it back first.

On Windows and macOS `ADSL.sas` and `adsl.sas` are one file. When someone renames a file to
another spelling of its name, your copy is renamed too and keeps the changes you have not
committed.

Finally, every clean tracked file is made writable if you hold its lock and read-only if you
do not, so a lock taken elsewhere (from another working copy, or through the API), or broken
by an administrator, is reflected on disk.

## OPTIONS

`--rev` _&lt;n&gt;_
:   Update to revision _&lt;n&gt;_ instead of the latest.

## EXAMPLES

```
$ wlw update
U adam/adae.sas
A qc/qc_adae.sas
C specs/adam_spec.md (server version saved under .willow/conflicts; run 'wlw resolve')
At r12
```

## SEE ALSO

[wlw-resolve(1)](/docs/wlw-resolve), [wlw-checkout(1)](/docs/wlw-checkout), [wlw-lock(1)](/docs/wlw-lock)
