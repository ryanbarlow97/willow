[![Build status](https://github.com/ryanbarlow97/willow/workflows/CI/badge.svg)](https://github.com/ryanbarlow97/willow/actions?query=branch%3Amain+event%3Apush)

Willow - version control for clinical statistical programming
=============================================================

Willow is a version control system for the SAS, R, Python, shell and
Markdown programs that turn clinical trial data into CDISC SDTM and
ADaM datasets and tables, listings and figures. It records what that
work is audited on: who owns each program, whether it has been
independently checked, who signed for it, and which code produced
each output.

Willow is an Open Source project covered by the GNU General Public
License version 2 (some parts of it are under different licenses,
noted beside them). See the file [COPYING][].

Willow is a new system, not git or Subversion tooling. It takes ideas
from three systems and adds what pharma needs:

 - from Anthropic's Scion: the server is the source of truth and
   creates every commit, so there is nothing to push; history is
   changesets of content-addressed blobs; working copies are optional
   and sparse.
 - from Subversion: one global revision number (`r1042`) to cite in
   program headers and logs, and per-file locks, with files read-only
   until you lock them, because one programmer owns one program at a
   time.
 - from git: content hashing and a review workflow.
 - its own: a QC lifecycle for every program (development, in QC,
   validated), 21 CFR Part 11 style electronic signatures, enforced
   independent QC and double programming, delta QC, output
   provenance, and a hash-chained audit trail that can be re-checked
   at any time.

There are two commands. `wlw` is the client a programmer runs in a
working copy. `willow` runs on the server: it creates a repository,
serves it to `wlw` over a JSON API, administers its users and areas,
and verifies its integrity.

Please read the file [INSTALL][] for installation instructions.

See [Documentation/willowtutorial.md][] to get started, then see
[Documentation/wlw.md][] and [Documentation/willow.md][] for the two
commands, and `Documentation/wlw-<commandname>.md` or
`Documentation/willow-<commandname>.md` for documentation of each
command. The pages of the newest release, formatted and searchable,
are online at
<https://ryanbarlow97.github.io/willow/>. Every Willow server also
serves them at `/docs`, and `willow-docs serve` shows them without a
server.

Guides cover the QC lifecycle ([Documentation/willowqc.md][]),
electronic signatures ([Documentation/willowsignatures.md][]), output
provenance ([Documentation/willowprovenance.md][]), access control
([Documentation/willowaccess.md][]) and the HTTP API
([Documentation/willowapi.md][]). The design, and the reasoning behind
it, is in [Documentation/technical/design.md][].

The development of Willow takes place on GitHub -- everyone is welcome
to post bug reports and proposals as issues, questions in Discussions,
and patches as pull requests, at <https://github.com/ryanbarlow97/willow>
(read [Documentation/SubmittingPatches.md][] for instructions on patch
submission and [Documentation/CodingGuidelines.md][]).

Issues which are security relevant should be disclosed privately; see
[SECURITY.md][].

Willow is the version control system only. Grove, a web collaboration
platform built on Willow (project pages, a QC tracker, reviews in the
browser), is a separate product and is not part of this repository.

[COPYING]: COPYING
[INSTALL]: INSTALL
[SECURITY.md]: SECURITY.md
[Documentation/willowtutorial.md]: Documentation/willowtutorial.md
[Documentation/wlw.md]: Documentation/wlw.md
[Documentation/willow.md]: Documentation/willow.md
[Documentation/willowqc.md]: Documentation/willowqc.md
[Documentation/willowsignatures.md]: Documentation/willowsignatures.md
[Documentation/willowprovenance.md]: Documentation/willowprovenance.md
[Documentation/willowaccess.md]: Documentation/willowaccess.md
[Documentation/willowapi.md]: Documentation/willowapi.md
[Documentation/technical/design.md]: Documentation/technical/design.md
[Documentation/SubmittingPatches.md]: Documentation/SubmittingPatches.md
[Documentation/CodingGuidelines.md]: Documentation/CodingGuidelines.md
