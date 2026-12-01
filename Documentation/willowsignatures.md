---
label: willowsignatures
summary: Electronic signatures and 21 CFR Part 11
kind: guide
section: 7
---
## NAME

willowsignatures - Electronic signatures and 21 CFR Part 11

## DESCRIPTION

Two actions in Willow are electronic signatures: an author requesting QC ("Author: program is
ready for QC") and a reviewer approving it ("QC reviewer: program validated"). This page
describes what a signature records, how it is made and how it is verified. It maps the
behaviour to the relevant parts of 21 CFR Part 11; your organisation's validation of Willow
remains your responsibility.

## THE SIGNING CEREMONY

Whatever session or token is in use, the signer re-enters both identification components, user
name and password, at the moment of signing (§11.200(a)). `wlw` first shows the meaning of the
signature and, for an approval, every file it covers ([wlw-qc(1)](/docs/wlw-qc)). `wlw` signs
in with an SSH key, so the password is used for nothing else.

Five failed signatures within 15 minutes lock the account out of signing for the rest of that
window; failures and lockouts are recorded in the audit trail (§11.300(d)). See
[willowaccess(7)](/docs/willowaccess).

Viewers (read-only users) cannot sign.

## WHAT IS RECORDED

Each signature records (§11.50):

- the signer's user name and printed full name;
- the meaning of the signature;
- the server's date and time;
- the review it belongs to and an optional comment (the reviewer's conclusion);
- the complete *scope* that was signed: the program, the QC program and every dependency, each
  as path, revision and content hash, plus the baseline revision;
- the scope hash, and the signature hash computed over all of the above.

## BINDING SIGNATURES TO RECORDS

A signature cannot be moved to other content (§11.70):

- It covers the scope hash, which covers the exact content of every file in scope.
- The approval must carry the scope hash the reviewer was shown. If anything in scope
  changed in the meantime, the server refuses the signature.
- The signature hash is written into the hash-chained audit trail, so a signature row cannot
  be deleted or altered without [willow-verify(1)](/docs/willow-verify) reporting it.
- A program is only *validated* while its current program, QC program and dependencies are
  exactly what its latest approval signed. `willow verify` checks this for every validated
  program.

## SEE ALSO

[willowqc(7)](/docs/willowqc), [willow-verify(1)](/docs/willow-verify),
[willowformats(5)](/docs/willowformats), [willowaccess(7)](/docs/willowaccess)
