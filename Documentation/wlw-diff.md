---
label: diff
summary: Show local changes or changes between revisions
---
## NAME

wlw-diff - Show local changes or changes between revisions

## SYNOPSIS

```synopsis
wlw diff [<path>...]
wlw diff --from <n> [--to <m>] <path>
```

## DESCRIPTION

The first form shows your uncommitted changes as unified diffs against the server versions
they are based on. The second form asks the server for the difference of one file between
two revisions; it needs no working copy.

Diffs compare raw lines, so a change of line endings (for example a file re-saved with
Windows CRLF line endings by a SAS desktop session) shows as a change, as it changes the
file's content hash and therefore its validation. Such changes, and an added or removed
newline at the end of the file, are also called out on a `#` note line under the header.
A repository can prevent such changes with a line-ending policy
([willowattributes(5)](/docs/willowattributes)): text files are then stored with LF and
compared that way, so re-saving a file with the other line endings is no change at all.

A local diff also notes a rename ([wlw-mv(1)](/docs/wlw-mv)), diffing the file against the
version it was renamed from, and a change of the executable flag
([wlw-chmod(1)](/docs/wlw-chmod)) on `#` lines above the header.

Very large rewrites (an edit distance over 2,000 lines) are shown as a full replacement.

## OPTIONS

`--from` _&lt;n&gt;_
:   The older revision. `0` means "before the file existed".

`--to` _&lt;m&gt;_
:   The newer revision. Defaults to the latest.

## EXAMPLES

```
$ wlw diff adam/adsl.sas
--- adam/adsl.sas (r10)
+++ adam/adsl.sas (working copy)
# Windows (CRLF) and Unix (LF) line endings are now mixed in this file
@@ -10,3 +10,4 @@
   SAFFL = ifc(not missing(TRTSDT), 'Y', 'N');
   ITTFL = 'Y';
 run;
+AGEGR1 = ifc(AGE < 65, "<65", ">=65");
```

Compare a program between two revisions:

```
$ wlw diff --from 2 --to 11 //CPD4417/STUDY201/CSR/adam/adsl.sas
```

## SEE ALSO

[wlw-show(1)](/docs/wlw-show), [wlw-status(1)](/docs/wlw-status), [wlw-blame(1)](/docs/wlw-blame)
