---
label: rm
summary: Delete files and schedule their removal
---
## NAME

wlw-rm - Delete files and schedule their removal

## SYNOPSIS

```synopsis
wlw rm [--force] <path>...
```

## DESCRIPTION

Deletes tracked files from the working copy and schedules their removal for the next
[wlw-commit(1)](/docs/wlw-commit). On a file that was only scheduled for addition, it cancels
the addition and leaves the file alone.

Like `git rm` and `svn delete`, it refuses to delete a file with uncommitted changes, so a slip
of the keyboard cannot throw away work that exists nowhere else. It checks every path first and
deletes nothing if any of them would lose changes. Commit or revert the changes first, or pass
`--force` to delete the files anyway. A file in conflict is never removed this way: settle it
with [wlw-resolve(1)](/docs/wlw-resolve) first. A name that is now a directory is refused, with
`--force` too.

Committing a deletion requires the lock, like any change to an existing file. Deleting a
controlled program retires it from the QC lifecycle and supersedes any open review. A file
added at its path later is a new program ([willowqc(7)](/docs/willowqc)).

If the file changes on the server before you commit, [wlw-update(1)](/docs/wlw-update)
reports a conflict instead of silently deleting the newer version.

## OPTIONS

`--force`
:   Delete the files even if they have uncommitted changes. The changes are lost.

## EXAMPLES

```
$ wlw lock tlf/t_old_listing.sas
$ wlw rm tlf/t_old_listing.sas
D tlf/t_old_listing.sas
$ wlw commit -m "Remove listing dropped from SAP v3"
```

## SEE ALSO

[wlw-add(1)](/docs/wlw-add), [wlw-revert(1)](/docs/wlw-revert)
