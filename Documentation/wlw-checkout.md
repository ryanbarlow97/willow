---
label: checkout
summary: Create a working copy of a repository directory
---
## NAME

wlw-checkout - Create a working copy of a repository directory

## SYNOPSIS

```synopsis
wlw checkout [--rev <n>] [--include <dir>[,<dir>...]] <repo-path> [<directory>]
```

## DESCRIPTION

Creates a working copy that maps one repository directory, usually a reporting effort such as
`CPD4417/STUDY201/CSR`, onto a local directory, and downloads its files.

Downloads are content-addressed: every object is named by its SHA-256 hash and is never
changed, so objects already in your cache (see `WILLOW_CACHE_DIR` in [wlw(1)](/docs/wlw)) are
not downloaded again, even for another working copy.

Tracked files are created **read-only**. Lock a file with [wlw-lock(1)](/docs/wlw-lock) to
make it writable. This keeps editors such as SAS, RStudio and VS Code from letting you edit a
program someone else owns.

Files and directories get the permissions your umask allows, as git and SVN create them, less
the write permission until you hold the lock: with a umask of `027`, a file is `r--r-----`
and becomes `rw-r-----` when you lock it. A file the repository marks executable
([wlw-chmod(1)](/docs/wlw-chmod)) also gets execute permission wherever it has read permission,
so `run_all.sh` checks out as `r-xr-x---` with that umask. Under a line-ending policy
([willowattributes(5)](/docs/willowattributes)), text files are written with the line endings
the policy gives your system.

## OPTIONS

_&lt;repo-path&gt;_
:   The repository directory to check out.

_&lt;directory&gt;_
:   The local directory to create. Defaults to the last segment of _&lt;repo-path&gt;_.
    It must not already be a working copy.

`--rev` _&lt;n&gt;_
:   Check out revision _&lt;n&gt;_ instead of the latest one.

`--include` _&lt;dir&gt;_[,_&lt;dir&gt;_...]
:   A sparse checkout: only these subdirectories (relative to _&lt;repo-path&gt;_) are
    materialised and updated. Useful when a reporting effort holds hundreds of TLF programs
    and you work on a few.

## EXAMPLES

Check out a reporting effort:

```
$ wlw checkout CPD4417/STUDY201/CSR
Checked out //CPD4417/STUDY201/CSR at r10 into CSR (12 files)
```

Check out only the ADaM programs and macros:

```
$ wlw checkout CPD4417/STUDY201/CSR csr-adam --include adam,macros
```

## SEE ALSO

[wlw-update(1)](/docs/wlw-update), [wlw-lock(1)](/docs/wlw-lock), [willowignore(5)](/docs/willowignore),
[willowattributes(5)](/docs/willowattributes)
