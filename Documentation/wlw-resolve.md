---
label: resolve
summary: Settle a conflict
---
## NAME

wlw-resolve - Settle a conflict

## SYNOPSIS

```synopsis
wlw resolve (--mine | --theirs) <path>...
```

## DESCRIPTION

Settles conflicts recorded by [wlw-update(1)](/docs/wlw-update). Compare the two versions first:
your file is in place, and the server's version is in `.willow/conflicts/<path>.r<rev>`.

With Willow's single-owner locking, conflicts are rare: they mean two people changed the same
file, so talk to the other author before choosing.

## OPTIONS

`--theirs`
:   Take the server version. Your local changes are discarded, and any scheduled addition or
    removal of the file is cancelled. A file you removed is not brought back while another
    file has its name in another letter case: one you renamed or added, or, on Windows and
    macOS, any file written in its place. Rename that file or move it away first.

`--mine`
:   Keep your local file and base it on the server version, so it shows as modified and your
    next commit replaces the server version (you will need the lock). For a file deleted on
    the server, `--mine` schedules your file to be added again.

## EXAMPLES

```
$ diff specs/adam_spec.md .willow/conflicts/specs/adam_spec.md.r12
$ wlw resolve --theirs specs/adam_spec.md
Resolved specs/adam_spec.md (kept theirs)
```

## SEE ALSO

[wlw-update(1)](/docs/wlw-update), [wlw-status(1)](/docs/wlw-status)
