---
label: add
summary: Schedule new files for addition
---
## NAME

wlw-add - Schedule new files for addition

## SYNOPSIS

```synopsis
wlw add <path>...
```

## DESCRIPTION

Schedules files that are not yet tracked to be added by the next
[wlw-commit(1)](/docs/wlw-commit). As in SVN, new files must be added explicitly, so scratch
programs and temporary files are never committed by accident.

A directory is added recursively, skipping ignored files (datasets, logs, listings and the
patterns in [willowignore(5)](/docs/willowignore)). A file named explicitly is added even if
it matches an ignore pattern.

Adding a file you removed with [wlw-rm(1)](/docs/wlw-rm) cancels its scheduled removal, as
`git add` does after `git rm`: the file is tracked as before, and a change to it is committed
like any other edit.

Adding a new file needs no lock, but the path must be free: nobody else may hold a lock on it,
and it must not collide with an existing file or directory, even in letter case (for any
alphabet) or in Unicode normalisation (`é` written as one character or as `e` and an accent),
because Windows and macOS would open the same file for both.

Willow stores new names in Unicode normalisation form C, the form keyboards type. Some Linux
tools, and files copied from a Mac, name files in the decomposed form; `wlw add` renames such a
file to its NFC name, and says so. A directory with a decomposed name must be renamed by hand
first. On macOS, where both forms already name the same file, nothing is renamed.

On Linux and macOS a file that has its owner execute bit set is added executable; see
[wlw-chmod(1)](/docs/wlw-chmod).

## EXAMPLES

```
$ wlw add tlf/l_16_2_1_ae.sas
A tlf/l_16_2_1_ae.sas
$ wlw add qc
A qc/qc_adae.sas
A qc/qc_adlb.sas
```

## SEE ALSO

[wlw-rm(1)](/docs/wlw-rm), [wlw-commit(1)](/docs/wlw-commit), [willowignore(5)](/docs/willowignore)
