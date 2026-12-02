---
label: revert
summary: Discard local changes
---
## NAME

wlw-revert - Discard local changes

## SYNOPSIS

```synopsis
wlw revert <path>...
```

## DESCRIPTION

Restores files to the server version they are based on, including their executable flag, and
cancels scheduled additions and removals. Reverting a renamed file
([wlw-mv(1)](/docs/wlw-mv)) undoes the rename: the file goes back to its old name, as it was.
Restored files are writable only if you hold their lock.

A file you removed is not restored while another file has its name in another letter case:
one you renamed or added, or, on Windows and macOS, any file written in its place. Rename
that file, revert it or move it away first.

A file in conflict is refused, as `git checkout` refuses an unmerged path: settle it with
[wlw-resolve(1)](/docs/wlw-resolve) instead. `wlw resolve --theirs` discards your version.

Revert does not contact other users or change anything on the server; it only discards your
uncommitted work, which cannot be recovered afterwards.

## EXAMPLES

```
$ wlw revert adam/adsl.sas
Reverted adam/adsl.sas
```

## SEE ALSO

[wlw-status(1)](/docs/wlw-status), [wlw-diff(1)](/docs/wlw-diff)
