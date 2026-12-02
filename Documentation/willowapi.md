---
label: willowapi
summary: The Willow HTTP API
kind: guide
section: 7
---
## NAME

willowapi - The Willow HTTP API

## SYNOPSIS

```synopsis
<server>/api/v1/<endpoint>
Authorization: Bearer <token>
```

## DESCRIPTION

Everything [wlw(1)](/docs/wlw) does goes through this API, and so can editors, CI jobs and
batch runners. Requests and responses are JSON (`Content-Type: application/json` is required on
request bodies), except blob content, which is raw bytes.

Obtain a token by signing a challenge with an SSH key registered for the user (see
AUTHENTICATION; [willow-user(1)](/docs/willow-user) `add-key` registers one). The API accepts
bearer tokens only and ignores cookies, so it needs no CSRF protection.

Errors are `{"error": "<code>", "message": "<text>"}` with these codes and statuses:
`bad_request` 400, `unauthorized` 401, `auth_required` 401 (the token is missing, invalid or
expired: sign in again), `unknown_key` 401 (the SSH key is not registered), `forbidden` 403,
`not_found` 404, `out_of_date` 409, `invalid_state` 409, `gone` 410, `too_large` 413 (a JSON
body over 16 MiB, or over 64 KiB for a request that needs no token), `locked` 423,
`rate_limited` 429 (too many failed sign-ins from this client address or its IPv6 /48 network: wait 15 minutes; or, from
`POST /auth/challenge`, too many sign-ins in progress from its network: wait a minute or two),
`busy` 503 (too many sign-ins in progress on the server: wait a minute). Retry a
request after signing in again only on `auth_required`; other 401s, such as a rejected signing
password, must not be repeated. Paths you cannot access answer `not_found`.

## AUTHENTICATION

`POST /auth/challenge`
:   No body needed (send `{}`). Returns `{"challenge","expires_in"}`: a one-time challenge,
    valid for 120 seconds. A challenge stays outstanding until it is used for a sign-in or
    expires. One client address (an IPv4 address or an IPv6 /64) may hold 20 outstanding
    challenges, an IPv4 /24 or IPv6 /48 100, and an IPv4 /16 or IPv6 /32 1,000; past a limit,
    requests answer `rate_limited` until some of those challenges are used or expire, so no
    one network can take every challenge the server will hand out.

`POST /auth/ssh`
:   `{"challenge","host","public_key","signature","label"}` returns
    `{"token","expires_at","user","key"}`. Tokens last 12 hours. `public_key` is the key in
    `authorized_keys` form. `host` is the host and port the client connected to, exactly as in
    its `Host` header. `signature` is the base64 SSH wire encoding of an
    [SSHSIG](https://github.com/openssh/openssh-portable/blob/master/PROTOCOL.sshsig) signature,
    namespace `willow-login@v1`, hash `sha512`, of the message
    `willow-login\nhost <host, lower case>\nchallenge <challenge>\n`. RSA keys must sign with
    `rsa-sha2-256` or `rsa-sha2-512`. The server verifies the signature against its
    `--public-url` host. Without one, it accepts sign-ins only on a loopback host, verified
    against the `Host` the request arrived on.

`POST /auth/token`
:   Retired password sign-in: always answers `gone`. Passwords sign records, not API
    sessions.

`GET /me`
:   The token's user.

## READING

`GET /head`
:   `{"rev"}`, the latest revision.

`GET /tree?path=&rev=`
:   Every file at or under a path: `{"rev","entries":[{path,blob,size,rev,exec}],"incomplete"}`.
    `exec` (left out when false) is the executable flag.
    `incomplete` is true when entries were withheld for access reasons; do not treat missing
    entries as deletions then.

`POST /presence`
:   `{"paths":[...],"rev"}` returns `{"<path>":"present|absent|unknown"}` for up to 10,000
    paths. `unknown` means you cannot access the path; treat only `absent` as a deletion.

`GET /list?path=&rev=`
:   One directory level: `{"rev","path","dirs","files"}`.

`GET /stat?path=&rev=`, `GET /file?path=&rev=`
:   A file's entry, or its raw content.

`GET /blobs/{hash}`
:   Raw object content, if you can read a file that holds it. Immutable and cacheable.

`GET /log?path=&limit=&before=`, `GET /changesets/{rev}`, `GET /changesets/{rev}/diff`
:   History and diffs. A change that is the add half of a rename carries `from` and
    `from_rev`; its diff carries `from` and is against that file, and the delete half is left
    out. Both are omitted where you cannot access the old path.

`GET /diff?path=&from=&to=`, `GET /history?path=`, `GET /blame?path=&rev=`
:   One file's diff between revisions, versions and line attribution. The log of a file,
    its history and its blame follow renames, except into areas you cannot access.

## WRITING

`POST /blobs/missing`
:   `{"hashes":[...]}` returns `{"missing":[...]}`: the objects you must upload. Computed per
    user.

`PUT /blobs/{hash}`
:   Upload raw content; the server checks the hash. Writers only. Up to 256 MiB.

`POST /commit`
:   `{"message","release_locks","changes":[{"path","op":"add|modify|delete|move","blob",
    "base_rev","base_blob","exec","from"}]}` returns `{"changeset","invalidated"}`. See
    [wlw-commit(1)](/docs/wlw-commit). `move` renames `from` to `path`, keeping its history
    ([wlw-mv(1)](/docs/wlw-mv)); `base_rev` and `base_blob` then describe `from`. `exec` sets
    the executable flag; left out, a modify or move keeps the file's flag and an add is not
    executable. New paths must be in Unicode normalisation form C, and text files under the
    repository's line-ending policy must be sent with LF line endings
    ([willowattributes(5)](/docs/willowattributes)).

`GET /locks?path=`, `POST /locks`, `POST /locks/release`
:   List, acquire and release locks. Acquire takes `{"paths","bases":{path: blob},
    "comment"}`, or `"head": true` for callers without a working copy. Release takes
    `{"paths"}`, or `{"paths","force":true,"reason"}` for administrators.

## QC

`GET /programs?path=`, `GET /program?path=`
:   The QC tracker rows, or one program. A tracker row adds `changed_at` (the file's last
    change), `last_review` (the state of its latest review that was not superseded, so
    `changes_requested` marks a program sent back), `last_review_by` (its reviewer) and
    `validated_at` to the program.

`POST /program/links`
:   `{"path","qc_path","deps"}`. Omit a field to leave it; `"deps":[]` clears dependencies.

`GET /reviews?path=&state=&reviewer=&limit=&before=`, `GET /reviews/{id}`, `GET /reviews/{id}/diff`
:   Reviews, one review, and its delta diff. The list is newest first, at most `limit`
    reviews (default 100, at most 500); for the next page, pass the last id returned as
    `before`. When the review's QC program is in an area you
    cannot access, `scope.qc` is omitted, `qc_restricted` is `true`, its diff is left out,
    and comments that mention it are masked.

`POST /reviews`
:   Request QC: `{"path","reviewer","title","expected_blob","username","password"}`.

`GET /reviews/{id}/approval-scope`
:   `{"scope","scope_hash"}`: what approving would sign now.

`POST /reviews/{id}/approve`
:   `{"comment","expected_scope_hash","username","password"}`.

`POST /reviews/{id}/reject`, `/withdraw`, `/comments`
:   `{"comment"}` (findings), nothing, or `{"comment","line"}`.

## PROVENANCE

`POST /outputs`
:   Record a run; see [wlw-output(1)](/docs/wlw-output) for the fields.

`GET /outputs?path=`, `GET /outputs?program=`, `GET /outputs?history=`, `GET /outputs/{id}`
:   Latest outputs under a path or of a program, every run of one output, or one record.

## ADMINISTRATION

`GET /audit?target=&user=&before=&limit=`
:   Audit events, newest first. Non-administrators receive only path events for paths they
    can access. As in `GET /log`, what the caller may not see does not count towards
    `limit`: a page shorter than `limit` is the last.

`GET /areas`, `POST /areas`, `POST /areas/access`, `GET /users`, `POST /users`
:   Areas and users. `GET /areas` lists the areas the caller can see, each with `everyone`
    (`contributor`, `reader` or `none`) and the caller's `role` in it. Site administrators
    register areas anywhere and add users; a project admin registers areas inside their
    project. `POST /areas/access` takes `path`, `restricted` and `members` (a list of user
    names that replaces the members; those already listed keep their role, new ones become
    contributors). `GET /users` gives an administrator every account in full, and anyone
    else the user names, full names and whether each account is active.

`POST /areas/everyone`
:   `{"path", "everyone"}`: what users who are not members may do in an area: `contributor`,
    `reader`, or `none` (restricted to members). For admins of the area.

`GET /areas/members?path=`, `POST /areas/members`
:   An area's members (`username`, `full_name`, `role`, `account`, `active`), for anyone who can
    see it. `POST` takes `{"path", "username", "role"}` with role `admin`, `contributor` or
    `reader`, or an empty role to remove the member; for admins of the area.

`POST /users/role`
:   `{"username", "role"}`: change a site role (`admin`, `programmer` or `viewer`). For site
    administrators; the last active site administrator cannot be demoted.

## SEE ALSO

[willowformats(5)](/docs/willowformats), [willowaccess(7)](/docs/willowaccess), [wlw(1)](/docs/wlw)
