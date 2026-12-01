---
label: willow area
summary: Register studies and reporting efforts, and manage their members and access
---
## NAME

willow-area - Register studies and reporting efforts, and manage their members and access

## SYNOPSIS

```synopsis
willow area add --data <dir> --path <path> --kind (compound|study|effort)
                --title <title> [--description <text>]
willow area restrict --data <dir> --path <path> (--members <user>[,<user>...] | --open)
willow area access --data <dir> --path <path> --everyone (contributor|reader|none)
willow area member --data <dir> --path <path> --username <user>
                   (--role (admin|contributor|reader) | --remove)
willow area members --data <dir> --path <path>
```

## DESCRIPTION

Areas give repository directories a meaning: a *compound*, a *study* within it, and the
*reporting efforts* of a study (an interim analysis, the CSR, a DSUR, a DMC package). QC is
tracked per reporting effort (deliverable): [wlw-qc(1)](/docs/wlw-qc) `status` lists a
reporting effort's programs and their states, and a working copy is usually one reporting
effort ([wlw-checkout(1)](/docs/wlw-checkout)).

`add` registers a directory as an area. The directory need not hold any files yet. Running it
again for a path that is already registered changes its kind, title and description.

`restrict` limits an area to its members and administrators: nobody else can see, check out,
change or fetch anything under it, including by content hash, and the area is reported as not
found to them. Use it for unblinded work such as a data monitoring committee's outputs.
`--open` lifts the restriction. Members already listed keep their role; new ones become
contributors (readers, for read-only accounts).

Every area is a project with members, each with a project role: `reader`, `contributor` or
`admin` ([willowaccess(7)](/docs/willowaccess)). `member` adds a user to an area with a role,
changes their role, or with `--remove` takes them off the members. A role given in a study
applies in its deliverables, unless a deliverable gives the user another. `members` lists an
area's members.

`access` sets what users who are not members may do in the area: `contributor` (the default:
every programmer may contribute), `reader` (everyone may read; only members contribute) or
`none` (members only: the same as `restrict`). An area inside another can be more limited than
the one around it, never less: non-members get the most limited setting on the way.

Project admins can do the same for their own project through the API
([willowapi(7)](/docs/willowapi)), and register areas inside it. Where the repository is
served by Grove, the web platform built on Willow, they do it on the project's **Members**
tab.

## OPTIONS

`--path` _&lt;path&gt;_
:   The repository directory.

`--kind` _&lt;kind&gt;_
:   `compound`, `study` or `effort`.

`--title` _&lt;title&gt;_, `--description` _&lt;text&gt;_
:   The area's title and description, as the API lists them.

`--members` _&lt;user&gt;_,...
:   The users who may access a restricted area. Replaces the previous list.

`--everyone` _&lt;access&gt;_
:   `contributor`, `reader` or `none`.

`--username` _&lt;user&gt;_, `--role` _&lt;role&gt;_
:   The member and their project role: `admin`, `contributor` or `reader`. A read-only account
    can only be a reader.

`--remove`
:   Take the user off the area's members.

`--open`
:   Remove the restriction.

## EXAMPLES

```
$ willow area add --data /srv/willow --path CPD4417/STUDY201/CSR --kind effort --title "Study 201 CSR"
Registered effort CPD4417/STUDY201/CSR
$ willow area add --data /srv/willow --path CPD4417/STUDY201/DMC --kind effort --title "Study 201 DMC (unblinded)"
Registered effort CPD4417/STUDY201/DMC
$ willow area restrict --data /srv/willow --path CPD4417/STUDY201/DMC --members carol,ikumar
Updated access to CPD4417/STUDY201/DMC
$ willow area access --data /srv/willow --path CPD4417/STUDY201 --everyone reader
Updated access to CPD4417/STUDY201: everyone else is a reader
$ willow area member --data /srv/willow --path CPD4417/STUDY201 --username akhan --role admin
akhan is now an admin of CPD4417/STUDY201
$ willow area member --data /srv/willow --path CPD4417/STUDY201/CSR --username jsmith --role contributor
jsmith is now a contributor of CPD4417/STUDY201/CSR
$ willow area members --data /srv/willow --path CPD4417/STUDY201
admin        akhan                Ali Khan
```

## SEE ALSO

[willowaccess(7)](/docs/willowaccess), [willow-user(1)](/docs/willow-user)
