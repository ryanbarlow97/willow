---
label: willow verify
summary: Re-check every hash chain, object and signature
---
## NAME

willow-verify - Re-check every hash chain, object and signature

## SYNOPSIS

```synopsis
willow verify --data <dir> [--anchor <file>]...
```

## DESCRIPTION

Re-checks, in one consistent snapshot of the database (the server keeps working while it runs;
what is committed meanwhile is not in the snapshot):

- the changeset chain: revision numbering, each revision's parent, and each changeset id
  recomputed from its content;
- every object referenced by a revision or an output log, re-hashed;
- the audit chain: sequence, previous-hash links and each entry's hash;
- every signature: its hash, its scope hash, that its program columns are the signed program,
  that it is recorded in the audit chain (and every signature in the audit chain still
  exists), and that approvals were made by the review's assigned reviewer;
- every review's scope hash, and that approved reviews carry an approval signature;
- every review's program, requester, reviewer and state, every user's site role and whether
  the account is active, and every review comment, against what the audit chain recorded
  when they were made or last changed (of comments made by Willow 0.1.0 the chain holds no
  hash, so only their number is checked);
- that every program marked validated has exactly the program, QC program and dependencies
  its latest approval signed;
- every output record against the digest written into the audit chain;
- that every two-factor secret is encrypted and opens with the secret key, for its own user
  ([willowaccess(7)](/docs/willowaccess)).

Like every `willow` command, it refuses to run without the secret key that encrypted the
two-factor secrets, and says how to restore or replace it.

Prints the head revision and audit position, every problem found, and exits non-zero if
there are any.

Both chains are self-consistent, so restoring an entire older copy of the database would
still verify. To detect that, record anchors outside the server with
[willow-checkpoint(1)](/docs/willow-checkpoint) and pass them with `--anchor`: verification then
fails unless both chains still contain them.

## OPTIONS

`--anchor` _&lt;file&gt;_
:   An anchor written by [willow-checkpoint(1)](/docs/willow-checkpoint). Repeat for several.

## EXAMPLES

```
$ willow verify --data /srv/willow --anchor /validated/willow-anchor-2026-11.json
Checked 12 revisions, 18 blobs, 74 audit events, 14 signatures, 8 reviews, 3 two-factor secrets
Head r12 e4384b4474..., audit #74 6144c7d890...
All integrity checks passed.
```

## EXIT STATUS

0 if every check passed, 1 if any problem was found.

## SEE ALSO

[willow-checkpoint(1)](/docs/willow-checkpoint), [willowformats(5)](/docs/willowformats),
[willowsignatures(7)](/docs/willowsignatures)
