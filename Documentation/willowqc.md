---
label: willowqc
summary: The QC lifecycle, independent QC and double programming
kind: guide
section: 7
---
## NAME

willowqc - The QC lifecycle, independent QC and double programming

## SYNOPSIS

```synopsis
development -> in QC -> validated
```

## DESCRIPTION

Statistical programming deliverables are only usable once every program has been
independently checked. Willow builds that check into version control, so a program's QC
state is always tied to its exact content.

## THE LIFECYCLE

Every controlled program starts in *development*.

1. An author signs that the program is ready and requests QC from an independent reviewer
   ([wlw-qc(1)](/docs/wlw-qc) `request`). The program is now *in QC*.
2. The reviewer checks the delta, typically by running a double-programmed QC program and
   comparing results, then either signs the approval (*validated*) or requests changes with
   findings (back to *development*).
3. The requester can withdraw the request (back to *development*).

A validated program returns to development when:

- the program itself is changed, deleted or renamed;
- a declared dependency is changed;
- its linked QC program is changed (only after validation: while the program is in QC, the
  QC programmer is expected to keep working on the QC program);
- its QC link or dependency list is changed.

The same changes made while a program is in QC supersede the open review, except changes to
the QC program. A superseded review cannot be approved; the author requests QC again.

A rename ([wlw-mv(1)](/docs/wlw-mv)) retires the program under its old path and starts it
again in *development* under the new one, with no QC link or dependencies, because a
validation and its signatures are tied to the path they cover. Its history goes with it, so
everyone who wrote it under an earlier name is still one of its authors.

A file added where a program was deleted is a new program as well: in *development*, with no
QC link or dependencies, whatever the deleted program had. Earlier changes at that path still
count when it is first validated: whoever made them cannot be its reviewer.

## WHAT A REVIEW COVERS

A review pins its *scope*: the program and every declared dependency at their current
revisions and content hashes, and the baseline (the revision last validated, or nothing for a
first validation). The linked QC program is pinned when the reviewer approves, because that is
when the QC work is complete.

The reviewer sees a *delta*: the program since its last validation, and the QC program and
each dependency since the versions the previous approval pinned. A dependency declared for the
first time is shown in full.

## INDEPENDENCE

Willow enforces independence rather than trusting a checklist:

- The requester must be an author of the production changes under review or of any version
  of the program itself (so the program's author can request revalidation after a colleague
  changes a shared macro, or after a change to only the QC program).
- The requester and the reviewer must be contributors (or admins) of the program's project
  ([willowaccess(7)](/docs/willowaccess)), checked again when the reviewer signs.
- Authorship follows renames: a change made to a file under an earlier name counts as a
  change to it.
- The reviewer must be an active programmer, cannot be the requester, and must not have
  authored any production change under review (the program since its baseline, and every
  dependency since the version last approved, or ever, for a new dependency).
- For double programming, nobody who authored those production changes may have written any
  revision of the QC program.
- The reviewer must be able to access every file in scope.

## BLINDED QC PROGRAMS

A QC program can live in a restricted area that the production programmer cannot access. The
production programmer can still request QC, see the review, comment on it and withdraw it;
the QC program's row and diff are hidden from them. Approving requires access to every file in
scope, including the QC program, so only an eligible reviewer can sign.

## DOUBLE PROGRAMMING

Link a QC program with `wlw qc link <program> --qc <qc-program>`. The QC program takes the
*qc* role: it is shown with its production program, not as a separate tracker row, and cannot
be submitted for QC itself. A production program that is itself in QC or validated cannot
become another program's QC program.

## THE TRACKER

QC is tracked per deliverable: a reporting effort, such as a CSR or a DMC package.
`wlw qc status` ([wlw-qc(1)](/docs/wlw-qc)) is its tracker: one row per production program, with its
lifecycle state, head and validated revisions, last author, QC reviewer and lock holder. In a
working copy it lists the reporting effort checked out there; given a path, the programs
under that path.

The API gives the same rows with more detail ([willowapi(7)](/docs/willowapi),
`GET /programs`): each program's QC program and dependencies, when it last changed and was
validated, and the state of its latest review, so a program sent back by its reviewer shows
as *changes requested* until it is sent for QC again.

The tracker is computed from the repository each time it is asked for. It replaces the
spreadsheet most teams maintain by hand, and it can never disagree with the code.

Grove, the web platform built on Willow, shows the same tracker as a page for each reporting
effort, with progress by output type and a workbook export.

## SEE ALSO

[wlw-qc(1)](/docs/wlw-qc), [willowsignatures(7)](/docs/willowsignatures),
[willowprovenance(7)](/docs/willowprovenance)
