---
label: show
summary: Show one revision and its changes
---
## NAME

wlw-show - Show one revision and its changes

## SYNOPSIS

```synopsis
wlw show <rev>
```

## DESCRIPTION

Prints a revision's number, author, server timestamp, changeset id and message, followed by a
unified diff of every file it changed that you can access. _&lt;rev&gt;_ may be written as
`12` or `r12`.

The changeset id is a SHA-256 hash covering the revision, its parent's id, the author, the
message, the time and the changes, so any later alteration of history is detectable with
[willow-verify(1)](/docs/willow-verify). See [willowformats(5)](/docs/willowformats).

## EXAMPLES

```
$ wlw show r8
r8  alice  2026-11-30T19:10:22.512Z
id d0b02d5e18...

    Protocol amendment 2: map rescue-therapy arm to TRT01A 'Placebo/Rescue'

--- CPD4417/STUDY201/CSR/macros/m_trtvars.sas@r1
+++ CPD4417/STUDY201/CSR/macros/m_trtvars.sas@r8
```

## SEE ALSO

[wlw-log(1)](/docs/wlw-log), [wlw-diff(1)](/docs/wlw-diff)
