---
label: willowformats
summary: Repository storage, hashing and the audit chain
kind: guide
section: 5
---
## NAME

willowformats - Repository storage, hashing and the audit chain

## DESCRIPTION

This page describes what a Willow repository stores and how its integrity is checked. It is
for administrators validating Willow and for tools that read its records.

## STORAGE

A repository directory contains `willow.db`, an SQLite database in WAL mode with full
synchronous writes, and `objects/`, the blob store. Blobs are zlib-compressed files named by
the SHA-256 of their uncompressed bytes, under a two-level fan-out (`objects/ab/cd/abcd...`).
A blob is written to a temporary file, flushed to disk, renamed into place and its directory
flushed, before any database row may refer to it.

`secret.key` (or the file `--secret-key` names) holds Willow's secret key: 32 random bytes,
base64-encoded. Two-factor secrets are stored as `aead1:` and the base64 (no padding) of a
12-byte nonce followed by AES-256-GCM ciphertext and tag, under the key
HKDF-SHA256(secret key, info `willow two-factor secrets v1`), with associated data
`willow-two-factor:<user id>`. The `meta` row `secret_key_id` holds the first 8 bytes, in hex,
of HMAC-SHA256(secret key, `willow secret key id`), so a wrong key is recognised without
revealing the right one.

## CANONICAL ENCODING

Every hashed record is encoded as JSON with no insignificant whitespace, map keys sorted,
struct fields in a fixed order, and no HTML escaping (so a SAS `&macro` reference hashes as
its literal bytes). Every hashed record carries a version field `"v"`; changing a record's
fields means adding a new version, never editing an old one.

## CHANGESETS

A changeset id is the SHA-256 of:

```
{"v":2,"rev":<n>,"parent":"<parent id>","author":"<user>","message":"<text>",
 "created_at":"<server time>","changes":[{"path":...,"action":"A|M|D","blob":...,"size":...,
 "exec":true|false,"from":"<path>","from_rev":<n>}]}
```

with changes sorted by path. `exec` is the file's executable flag. `from` and `from_rev` are
set on the add half of a rename: the path the file was renamed from and the revision of its
last version there (`""` and `0` otherwise); the other half is a delete of `from` in the same
changeset. Every field is always present.

Changesets made before executable flags and renames are version 1, whose changes are only
`{"path","action","blob","size"}`; verification computes each changeset's id with the version
it was made with, and refuses a version 1 changeset that records an executable flag or a
rename.

The first revision's parent is 64 zeros. Because each id covers its parent's id, rewriting
any revision changes every later id. Willow has no rebase, amend or history rewrite.

The tree at revision R is derived, not stored: for each path, the latest change at or before
R, unless it is a deletion. A file's history and blame follow `from` back through renames.

## AUDIT CHAIN

Each audit event's hash is the SHA-256 of
`{"v":1,"seq","at","username","action","target","detail","prev_hash"}`. The first event's
previous hash is 64 zeros. Signature events carry the signature hash, and output events carry
a digest of the whole output record, so those records are bound into the chain.

## SIGNATURES AND SCOPES

A review scope is `{"v":1,"program":{path,rev,blob},"qc":{...},"deps":[...],"since_rev"}`.
A signature hash covers `{"v":1,"signer","signer_name","meaning","review_id","scope_hash",
"comment","signed_at"}`. See [willowsignatures(7)](/docs/willowsignatures).

## ANCHORS

An anchor is `{"rev","changeset_id","audit_seq","audit_hash"}`, printed by
[willow-checkpoint(1)](/docs/willow-checkpoint) and checked by
[willow-verify(1)](/docs/willow-verify).

## SEE ALSO

[willow-verify(1)](/docs/willow-verify), [willowapi(7)](/docs/willowapi)
