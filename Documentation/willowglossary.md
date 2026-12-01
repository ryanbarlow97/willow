---
label: willowglossary
summary: A Willow glossary
kind: guide
section: 7
---
## NAME

willowglossary - A Willow glossary

## DESCRIPTION

area
:   A registered repository directory with a meaning: a *compound*, a *study* or a *reporting
    effort*. Areas can be restricted to members. See [willow-area(1)](/docs/willow-area).

audit trail
:   The append-only record of every action: who, what, when and why. Each entry's hash covers
    the previous entry's hash, so changing or removing an entry breaks the chain.

blob
:   The content of one file version, stored compressed and named by the SHA-256 hash of its
    bytes. Blobs never change.

changeset
:   One revision: its number, id, parent id, author, message, server time, and the list of
    files it added, modified or deleted. Created only by the server.

changeset id
:   The SHA-256 hash of a changeset's canonical encoding, including its parent's id.

conflict
:   A file that changed both locally and on the server. Your bytes are kept and the server
    version is saved under `.willow/conflicts/`. See [wlw-resolve(1)](/docs/wlw-resolve).

delta QC
:   QC of only what changed since the last validation: the program since its validated
    revision, and its QC program and dependencies since the versions last approved.

dependency
:   A file a program declares it uses: a `%include`d macro, a format catalogue, a
    specification. Changing it revokes the program's validation.

double programming
:   Independent QC in which a second programmer writes a separate QC program and compares
    results. Willow links the two and requires their authors to be different people.

electronic signature
:   A signed record of a user's printed name, the meaning of the signature, the server time,
    and the hash of exactly what was signed. See [willowsignatures(7)](/docs/willowsignatures).

head
:   The latest revision.

lock
:   Exclusive ownership of a file. Only the holder can commit changes to it.

output
:   A dataset, table, listing or figure produced by a program run, recorded by hash with its
    provenance. See [willowprovenance(7)](/docs/willowprovenance).

program
:   A controlled file (`.sas`, `.r`, `.rmd`, `.qmd`, `.py`, `.sh`, `.sql`) with a QC lifecycle.

QC program
:   A double-programmed program linked to a production program. It has the *qc* role.

reporting effort
:   A deliverable within a study: an interim analysis, the CSR, a DSUR, a DMC package. Usually
    the directory you check out.

revision
:   A global, increasing number (`r42`) identifying a changeset.

review
:   A QC review: a request that a reviewer check a program, with its pinned scope, comments,
    signatures and outcome.

scope
:   Everything a QC approval covers: the program, its QC program and its dependencies, each
    pinned to a revision and content hash, plus the baseline revision.

stale
:   Describes an output whose program, dependencies or upstream outputs changed after it was
    produced.

validated
:   The state of a program whose current content, QC program and dependencies are exactly
    what an independent reviewer approved and signed.

working copy
:   A local directory mapping one repository directory, created by
    [wlw-checkout(1)](/docs/wlw-checkout). Optional: every
    command that does not edit files works without one.

## SEE ALSO

[willowtutorial(7)](/docs/willowtutorial), [wlw(1)](/docs/wlw)
