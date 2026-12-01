---
label: cat
summary: Print a file as it is on the server
---
## NAME

wlw-cat - Print a file as it is on the server

## SYNOPSIS

```synopsis
wlw cat [--rev <n>] <path>
```

## DESCRIPTION

Prints a file's content from the server, at the latest revision or at revision _&lt;n&gt;_. It
needs no working copy, which makes it useful for batch jobs that only need one program.

With `--json`, prints an object with `path`, `rev`, `blob` (the content hash) and `size`, and
the content as `text`, or as `base64` for binary files.

## OPTIONS

`--rev` _&lt;n&gt;_
:   Print the file as it was at revision _&lt;n&gt;_.

## EXAMPLES

```
$ wlw cat --rev 2 //CPD4417/STUDY201/CSR/adam/adsl.sas > adsl_r2.sas
```

## SEE ALSO

[wlw-show(1)](/docs/wlw-show), [wlw-checkout(1)](/docs/wlw-checkout)
