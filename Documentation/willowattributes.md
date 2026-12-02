---
label: willowattributes
summary: Line-ending policy for a repository
kind: guide
section: 5
---
## NAME

willowattributes - Line-ending policy for a repository

## SYNOPSIS

```synopsis
//.willowattributes
```

## DESCRIPTION

A team that shares code between Windows SAS desktops and Linux compute servers saves the same
program with CRLF line endings on one and LF on the other. Without a policy, Willow stores
files byte for byte, so that flip changes every line: delta QC and
[wlw-diff(1)](/docs/wlw-diff) show the whole file as changed.

`.willowattributes` at the repository root sets a policy for every path in the repository, as
a `.gitattributes` file or `svn:auto-props` on an SVN repository root does. Text files under
the policy are stored with LF line endings. [wlw-commit(1)](/docs/wlw-commit) converts CRLF to
LF as it sends a file, and [wlw-checkout(1)](/docs/wlw-checkout) and
[wlw-update(1)](/docs/wlw-update) write files with the line endings the policy asks for. Saving
a file with the other line endings is then not a change at all.

The server refuses a commit that would store a text file under the policy with CRLF line
endings, so the policy also holds for other API clients, and it refuses a `.willowattributes`
it cannot read. Only the file at the repository root counts. Like any file, it is versioned,
needs the lock to change, and has a history; a working copy uses the version from its last
update, or the one it last committed. A commit that changes the policy is itself checked
against the policy before it.

## FORMAT

- One rule per line: a pattern, then one or more attributes, separated by spaces. Blank lines
  and lines starting with `#` are ignored.
- Patterns are matched as in [willowignore(5)](/docs/willowignore): without a slash, against a
  file name at any depth; with a slash, against the repository path from the root. Matching
  ignores letter case.
- When several lines match a path, later lines override earlier ones, attribute by attribute,
  as in git.

## ATTRIBUTES

`text`
:   The file is text: stored with LF line endings.

`text=auto`
:   The file is stored with LF line endings if all of it looks like text, and byte for byte
    otherwise. Content is not text if it has a NUL byte, a carriage return that is not part
    of a CRLF, or more than a few control characters, which is the test git makes.

`-text`, `binary`
:   Stored byte for byte, never converted.

`eol=lf`, `eol=crlf`
:   The line endings a working copy gets. Without `eol`, a working copy gets its system's own:
    CRLF on Windows and LF elsewhere. Setting `eol` makes a path `text` unless a rule says
    otherwise.

## EXISTING FILES

Adding a policy changes nothing in the repository. A file committed with CRLF line endings
before the policy is checked out as it is and is not reported as changed. When it is next
edited, or renamed from a path the policy does not cover to one it does, the commit stores it
with LF; the diff of that revision notes the line-ending change.

When the policy changes, the next [wlw-update(1)](/docs/wlw-update) (or the commit that changes
it, in the working copy it is made from) rewrites the files whose content you have not changed
with their new line endings, so they do not turn into local changes. Files you have edited
keep their bytes.

## EXAMPLES

```
# Text files are stored with LF; each system checks them out its own way.
* text=auto
# SAS programs get LF in every working copy.
*.sas eol=lf
# Windows batch files need CRLF.
*.bat eol=crlf
# Never convert transport files, even if they look like text.
*.xpt binary
```

## SEE ALSO

[wlw-diff(1)](/docs/wlw-diff), [wlw-commit(1)](/docs/wlw-commit), [willowignore(5)](/docs/willowignore)
