---
label: status
summary: Show the working copy status
---
## NAME

wlw-status - Show the working copy status

## SYNOPSIS

```synopsis
wlw status
```

## DESCRIPTION

Lists files that differ from the server version they are based on, and the files you hold
locks on. Each line starts with a status code and a lock column:

| Code | Meaning |
|---|---|
| `M` | Modified locally |
| `A` | Scheduled for addition ([wlw-add(1)](/docs/wlw-add)) |
| `D` | Scheduled for removal ([wlw-rm(1)](/docs/wlw-rm)) |
| `R` | Renamed ([wlw-mv(1)](/docs/wlw-mv)), shown with the name it had; it may also be edited |
| `!` | Tracked but missing from disk |
| `?` | Not tracked and not ignored |
| `C` | In conflict ([wlw-resolve(1)](/docs/wlw-resolve)) |

A `K` in the second column means you hold the file's lock.

A file counts as modified if its content or its executable flag
([wlw-chmod(1)](/docs/wlw-chmod)) differs from the server version. Under a line-ending policy
([willowattributes(5)](/docs/willowattributes)), content is compared as the repository would
store it, so a file saved with the other line endings is not modified.

To stay fast on large working copies, `status` trusts a file's size and modification time
unless the timestamp is too close to the last update to be reliable (common on network
shares), in which case it hashes the content. As in git, a file edited within the same
timestamp tick as it was recorded is caught the next time the working copy is saved and
hashed from then on, so a quick edit is never reported as unchanged. [wlw-commit(1)](/docs/wlw-commit),
[wlw-update(1)](/docs/wlw-update) and [wlw-revert(1)](/docs/wlw-revert) always hash.

## OUTPUT

With `--json`, prints an object with `rev`, `root`, `files` (each with `path`, `code`,
`locked` and, for a renamed file, `from`) and `locked` (the paths you hold locks on).

## EXAMPLES

```
$ wlw status
Workspace //CPD4417/STUDY201/CSR at r10
M K adam/adae.sas
R   adam/adsl.sas (from adam/adsl_draft.sas)
?   scratch.sas
A   tlf/l_16_2_1_ae.sas
Locked by you: adam/adae.sas, adam/adsl_draft.sas
```

## SEE ALSO

[wlw-diff(1)](/docs/wlw-diff), [wlw-commit(1)](/docs/wlw-commit), [willowignore(5)](/docs/willowignore)
