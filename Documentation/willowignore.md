---
label: willowignore
summary: Specifies untracked files to ignore
kind: guide
section: 5
---
## NAME

willowignore - Specifies untracked files to ignore

## SYNOPSIS

```synopsis
<workspace>/.willowignore
```

## DESCRIPTION

Ignored files are not listed as untracked by [wlw-status(1)](/docs/wlw-status) and are skipped
when [wlw-add(1)](/docs/wlw-add) adds a directory. Naming an ignored file explicitly still adds
it.

Datasets and rendered outputs do not belong in version control: they are tracked by hash
through provenance records instead ([willowprovenance(7)](/docs/willowprovenance)). Willow
therefore ignores these by default:

```
*.sas7bdat *.sas7bcat *.sas7bvew *.sas7bndx *.xpt *.rds *.rda *.RData *.parquet *.feather
*.log *.lst *.rtf *.docx~ .Rhistory .Rproj.user __pycache__ .ipynb_checkpoints
.DS_Store Thumbs.db ~$*
```

## PATTERN FORMAT

- One pattern per line. Blank lines and lines starting with `#` are ignored.
- A pattern without a slash matches a file or directory name at any depth, with shell
  wildcards (`*`, `?`, `[...]`).
- A pattern with a slash matches a path relative to the working copy root, and everything
  under it if it names a directory. A leading slash is optional.
- Matching ignores letter case, as git does on Windows and macOS: `*.sas7bdat` also ignores
  `ADSL.SAS7BDAT`. History cannot be rewritten, so a dataset committed by accident could never
  be removed again.
- Matching is the same on Windows, macOS and Linux: `/` separates directories everywhere.

## EXAMPLES

```
# scratch and personal files
scratch/
*_old.sas
# rendered figures
output/*.pdf
```

## SEE ALSO

[wlw-add(1)](/docs/wlw-add), [wlw-status(1)](/docs/wlw-status)
