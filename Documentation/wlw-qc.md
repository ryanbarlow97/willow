---
label: qc
summary: Request, perform and track independent QC of programs
---
## NAME

wlw-qc - Request, perform and track independent QC of programs

## SYNOPSIS

```synopsis
wlw qc status [<path>]
wlw qc request <program> --reviewer <user> [--title <title>]
wlw qc approve <id> [-m <conclusion>]
wlw qc reject <id> -m <findings>
wlw qc withdraw <id>
wlw qc comment <id> [--line <n>] -m <text>
wlw qc show <id>
wlw qc list [--mine] [--state <state>]
wlw qc link <program> (--qc <qc-program> | --unlink)
wlw qc deps <program> (<dependency>... | --clear)
```

## DESCRIPTION

Every controlled program (`.sas`, `.r`, `.rmd`, `.qmd`, `.py`, `.sh`, `.sql`) has a QC state:
*development*, *in QC* or *validated*. Validation is tied to exact content: any commit to the
program or to a file it declares as a dependency returns it to development, and so does a
change to its linked QC program after it has been validated. See [willowqc(7)](/docs/willowqc)
for the full workflow.

Requesting QC and approving QC are electronic signatures (see
[willowsignatures(7)](/docs/willowsignatures)). `wlw` shows what you are signing, then asks
for your user name and password; when standard input is not a terminal, it reads the password
from the first line and uses your signed-in user name.

## COMMANDS

`status` [_&lt;path&gt;_]
:   The QC tracker: every production program under the path with its state, head revision,
    validated revision, last author, QC reviewer and lock holder. Defaults to the working
    copy's root. Also available as `tracker`.

`request` _&lt;program&gt;_ `--reviewer` _&lt;user&gt;_
:   Sign that the program is ready for QC and open a review assigned to _&lt;user&gt;_. You
    must be an author of the changes under review or of the program, and a contributor of its
    project. The reviewer must be an active contributor of the program's project
    who can access every file in scope and who authored none of the production changes under
    review. If the program is checked out, its local copy must match the server version; the
    signature is for exactly that content.

`approve` _&lt;id&gt;_
:   Sign the approval. `wlw` first fetches and prints the approval scope (the program, the
    linked QC program as it stands now, and every dependency, each with revision and content
    id) and sends its hash with the signature. If anything in scope changes before the
    signature reaches the server, it is refused and you must look again. Only the assigned
    reviewer can approve.

`reject` _&lt;id&gt;_ `-m` _&lt;findings&gt;_
:   Request changes. The program returns to development and the findings are recorded on the
    review. Not a signature.

`withdraw` _&lt;id&gt;_
:   Cancel your own request (or any request, for an admin of the project).

`comment` _&lt;id&gt;_ `-m` _&lt;text&gt;_
:   Add a comment to the review discussion, optionally on a program line with `--line`.

`show` _&lt;id&gt;_
:   The review's scope, state, signatures and comments, followed by the delta diff the
    reviewer should check: the program since its last validation, and the QC program and
    dependencies since the versions the previous approval pinned.

`list`
:   Reviews under the working copy's root (or everywhere). `--mine` shows reviews assigned
    to you; `--state` filters by `open`, `approved`, `changes_requested`, `superseded` or
    `withdrawn`.

`link` _&lt;program&gt;_ `--qc` _&lt;qc-program&gt;_
:   Link an independent, double-programmed QC program. The QC program takes the *qc* role: it
    does not appear in the tracker on its own and cannot be submitted for QC itself. While the
    production program is in QC, the QC programmer can keep committing the QC program; its
    version is pinned when the review is approved. `--unlink` removes the link.

`deps` _&lt;program&gt;_ _&lt;dependency&gt;_...
:   Declare the files the program `%include`s or `source()`s: shared macros, format catalogues,
    specifications. Dependencies are pinned in every review and shown in its delta diff, and a
    change to any of them revokes validation. `--clear` removes all dependencies. Declaring
    the same list again changes nothing.

Changing the QC link or the dependencies of a program in QC or validated returns it to
development.

## OPTIONS

`--reviewer` _&lt;user&gt;_
:   The independent QC reviewer.

`--title` _&lt;title&gt;_
:   A title for the review. Defaults to "QC _&lt;program&gt;_ at r<em>&lt;n&gt;</em>".

`-m` _&lt;text&gt;_
:   The conclusion (approve), findings (reject) or comment text.

`--line` _&lt;n&gt;_
:   The program line a comment refers to.

`--mine`
:   Only reviews assigned to you.

`--state` _&lt;state&gt;_
:   Only reviews in this state.

`--qc` _&lt;qc-program&gt;_, `--unlink`
:   Set or remove the linked QC program.

`--clear`
:   Remove all declared dependencies.

## EXAMPLES

Declare a macro dependency and link the QC program, then request QC:

```
$ wlw qc deps adam/adsl.sas macros/m_trtvars.sas
$ wlw qc link adam/adsl.sas --qc qc/qc_adsl.sas
$ wlw qc request adam/adsl.sas --reviewer bob
Electronic signature
  Meaning: Author: program is ready for QC (CPD4417/STUDY201/CSR/adam/adsl.sas)
  Signer:  alice
By entering your password you sign this record.
User name: alice
Password:
Opened QC review #8 for CPD4417/STUDY201/CSR/adam/adsl.sas at r11, assigned to bob
```

As the reviewer:

```
$ wlw qc list --mine
$ wlw qc show 8
$ wlw qc approve 8 -m "QC program matches; PROC COMPARE shows no unequal values"
You are signing review #8, which covers:
  program     CPD4417/STUDY201/CSR/adam/adsl.sas at r11 (a047f1ee5e33)
  QC program  CPD4417/STUDY201/CSR/qc/qc_adsl.sas at r3 (6018f7fbd8a1)
  dependency  CPD4417/STUDY201/CSR/macros/m_trtvars.sas at r8 (9b47683e635c)
```

## SEE ALSO

[willowqc(7)](/docs/willowqc), [willowsignatures(7)](/docs/willowsignatures),
[wlw-output(1)](/docs/wlw-output)
