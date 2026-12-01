# Security Policy

## Reporting a vulnerability

Please report vulnerabilities in Willow privately, through GitHub's
private vulnerability reporting: on
<https://github.com/ryanbarlow97/willow>, open the **Security** tab
and choose **Report a vulnerability**. The report goes to the
maintainers only.

Even when unsure whether the bug in question is an exploitable
vulnerability, it is recommended to send the report that way (and
obviously not to discuss the issue anywhere else, such as in a public
issue or pull request).

Vulnerabilities are expected to be discussed _only_ in that report,
and not in public, until a fixed release is announced.

Examples for details to include:

- Ideally a short description (or a script) to demonstrate an
  exploit.
- The affected commands and scenarios: the client (`wlw`), the server
  (`willow serve`) or an administration command, and which operating
  system and file system (the vulnerability might only affect working
  copies on case-insensitive file systems, for example).
- The name and affiliation of the security researchers who are
  involved in the discovery, if any.
- Whether the vulnerability has already been disclosed.
- How long an embargo would be required to be safe.

## What counts

Willow keeps records that are relied on in regulated work, so reports
about integrity are as welcome as reports about confidentiality.
Examples: reading or changing files in an area without the role for
it, including a restricted area; signing in or signing a record as
another user; a history, audit trail, signature or output record that
can be altered without `willow verify` detecting it; a `wlw` working
copy made to write outside its own directory; a lock taken, kept or
broken without the right to.

## Supported Versions

There are no "Long Term Support" versions of Willow. Fixes to
vulnerabilities are made for the most recent release and for the
development branch (`main`). The Willow project makes no formal
guarantee for any older release to receive updates.
