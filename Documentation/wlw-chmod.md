---
label: chmod
summary: Set or clear the executable flag
---
## NAME

wlw-chmod - Set or clear the executable flag

## SYNOPSIS

```synopsis
wlw chmod +x|-x <path>...
```

## DESCRIPTION

Willow versions one permission per file, as git and SVN (`svn:executable`) do: whether it is
executable. A working copy on Linux or macOS checks an executable file out with execute
permission wherever it has read permission, so a run-all script such as `run_all.sh` can be
run straight from a checkout. The flag is shown in the diff of the revision that changes it.

On Linux and macOS the file's own owner execute bit is the flag: `chmod +x run_all.sh` and
`wlw chmod +x run_all.sh` do the same thing, and [wlw-add(1)](/docs/wlw-add) picks the flag up
from the file. Windows has no execute bit, and some network shares cannot keep one (wlw checks
when it first writes to a working copy, as git does). There, `wlw chmod` records the flag for
the next [wlw-commit(1)](/docs/wlw-commit) instead, and files keep the flag they were checked
out with until you change it.

The change shows as `M` in [wlw-status(1)](/docs/wlw-status), and committing it needs the
lock, like any change to an existing file.

## EXAMPLES

```
$ wlw lock run_all.sh
$ wlw chmod +x run_all.sh
+x run_all.sh
$ wlw commit -m "Make the run-all script executable"
```

## SEE ALSO

[wlw-add(1)](/docs/wlw-add), [wlw-checkout(1)](/docs/wlw-checkout), [wlw-diff(1)](/docs/wlw-diff)
