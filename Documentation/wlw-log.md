---
label: log
summary: Show the revisions that touched a path
---
## NAME

wlw-log - Show the revisions that touched a path

## SYNOPSIS

```synopsis
wlw log [-n <count>] [<path>]
```

## DESCRIPTION

Lists revisions that changed files at or under a path, newest first, with the revision, time,
author, the first line of the message, and the files changed. History is computed on the
server; no local history is kept or needed.

Inside a working copy the default path is the working copy's root. Changes to files you cannot
access are left out, and revisions that touched only such files are not shown.

The log of a file follows it through renames ([wlw-mv(1)](/docs/wlw-mv)), as `svn log` does:
each revision shows the file under the path it had then, and the rename is shown as `R` with
the path and revision it came from. The history stops at a rename from an area you cannot
access. The log of a deleted file follows it in the same way.

## OPTIONS

`-n` _&lt;count&gt;_
:   Show at most _&lt;count&gt;_ revisions. Defaults to 20.

## EXAMPLES

```
$ wlw log -n 2 adam
r11     2026-11-30T19:44  alice      ADSL: derive AGEGR1 per SAP section 6.2
          M CPD4417/STUDY201/CSR/adam/adsl.sas
r4      2026-11-30T19:10  carol      ADAE: adverse events analysis dataset
          A CPD4417/STUDY201/CSR/adam/adae.sas
```

## SEE ALSO

[wlw-show(1)](/docs/wlw-show), [wlw-blame(1)](/docs/wlw-blame)
