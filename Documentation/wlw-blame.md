---
label: blame
summary: Show who last changed each line of a file
---
## NAME

wlw-blame - Show who last changed each line of a file

## SYNOPSIS

```synopsis
wlw blame [--rev <n>] <path>
```

## DESCRIPTION

Prints every line of a file with the revision and author that last changed it.

Blame follows a file through renames ([wlw-mv(1)](/docs/wlw-mv)), so lines written before a
rename keep their original revision and author, unless the file came from an area you cannot
access.

Blame is *derived data*: the server computes each version's attribution from the previous
version's attribution and caches it, so blaming a long-lived program costs work only for its
newest revisions. Binary files cannot be blamed. A file that was binary once is attributed from
the first text version after that.

## OPTIONS

`--rev` _&lt;n&gt;_
:   Blame the file as it was at revision _&lt;n&gt;_.

## EXAMPLES

```
$ wlw blame adam/adsl.sas
r2     alice        11    ITTFL = 'Y';
r2     alice        12  run;
r11    alice        13  AGEGR1 = ifc(AGE < 65, "<65", ">=65");
```

## SEE ALSO

[wlw-log(1)](/docs/wlw-log), [wlw-show(1)](/docs/wlw-show)
