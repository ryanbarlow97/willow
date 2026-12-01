---
label: willow checkpoint
summary: Print an anchor to keep outside the server
---
## NAME

willow-checkpoint - Print an anchor to keep outside the server

## SYNOPSIS

```synopsis
willow checkpoint --data <dir>
```

## DESCRIPTION

Verifies the repository (as [willow-verify(1)](/docs/willow-verify) does) and prints an anchor:
the head revision and its changeset id, and the latest audit sequence and hash, as JSON.
Refuses to checkpoint a repository that fails verification.

Store anchors somewhere the Willow server cannot change: a validation record, a change ticket
or write-once storage. Passing them to `willow verify --anchor` later proves that history has
not been rolled back or rewritten since.

## EXAMPLES

```
$ willow checkpoint --data /srv/willow > /validated/willow-anchor-2026-11.json
$ cat /validated/willow-anchor-2026-11.json
{
  "rev": 12,
  "changeset_id": "e4384b44742344b16d9e81a02807293ced0819e0c25577eb800b506994f24fe4",
  "audit_seq": 74,
  "audit_hash": "6144c7d890227966dcfdfdb779115a9b021f04269f6c6cdaa17d199fcc23b13f"
}
```

## SEE ALSO

[willow-verify(1)](/docs/willow-verify)
