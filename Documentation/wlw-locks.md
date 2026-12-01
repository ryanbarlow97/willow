---
label: locks
summary: List locks
---
## NAME

wlw-locks - List locks

## SYNOPSIS

```synopsis
wlw locks [<path>]
```

## DESCRIPTION

Lists the locks at or under a path: the holder, when it was taken, the file and the comment.
Inside a working copy the default path is the working copy's root; outside, it is the whole
repository. Locks in areas you cannot access are not listed.

## EXAMPLES

```
$ wlw locks
dev          2026-11-30T19:10  CPD4417/STUDY201/CSR/tlf/f_14_2_1_pasi.R  working on it
alice        2026-11-30T19:44  CPD4417/STUDY201/CSR/adam/adsl.sas  derive AGEGR1
```

## SEE ALSO

[wlw-lock(1)](/docs/wlw-lock), [wlw-unlock(1)](/docs/wlw-unlock)
