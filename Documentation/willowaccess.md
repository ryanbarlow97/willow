---
label: willowaccess
summary: Users, site and project roles, restricted areas and signing in
kind: guide
section: 7
---
## NAME

willowaccess - Users, site and project roles, restricted areas and signing in

## DESCRIPTION

As on GitLab and Gitea, access has two levels. Every user has a *site role*, and every
registered area (compound, study or deliverable) is a *project* that gives each user a *project
role* in it. Every record that refers to files is shown only to users who can access those
files.

## SITE ROLES

`admin` (site administrator)
:   Manage users and site roles; an admin of every project; read the full audit trail.

`programmer`
:   Works in projects with the role each one gives: a contributor unless a project says
    otherwise. The default.

`viewer` (read-only account)
:   A reader at most, in every project, whatever its memberships say. Viewers cannot upload,
    commit, lock, comment or sign.

Site roles are changed with `willow user set-role` ([willow-user(1)](/docs/willow-user)), or
through the API. The last active site administrator cannot be demoted. Users are deactivated,
never deleted. Deactivation revokes every token and refuses the user's SSH keys.

## PROJECT ROLES

`reader`
:   See and check out the project's files; follow its history, QC reviews, QC tracker and
    outputs.

`contributor`
:   Also commit, lock files, set a program's QC program and dependencies, request QC, be the QC
    reviewer, comment on reviews and record outputs.

`admin`
:   Also manage the project's members and who else can access it, register areas inside it,
    remove other users' locks and withdraw anyone's QC request.

A user's role at a path is decided, in order, by:

1. **Site administrators** are admins everywhere.
2. **Restricted areas**: under an area restricted to its members, a user who is not a direct
   member of that area has no access at all. Membership of an enclosing study does not open it.
3. **Membership**: the user's role in the nearest area around the path that lists them as a
   member. A study's members keep their role in its deliverables, unless a deliverable gives
   them another, higher or lower.
4. **Everyone else**: for users who are not members, the most limited *everyone else* setting
   of the areas around the path: `contributor` (the default, so every programmer may
   contribute) or `reader` (everyone may read; only members contribute).

Files outside every area are open to every programmer, and to viewers to read.

Every check is made by the server inside the change it guards, so `wlw`, the API and anything
built on them enforce the same rules. A file the user cannot see is reported as not found; one
they can see but not change is refused with the role they have. A QC reviewer must be a
contributor of the program under review. A member whose role is lowered can still release
their own locks and withdraw their own QC requests.

Members are managed with [willow-area(1)](/docs/willow-area), or by the project's admins
with the API ([willowapi(7)](/docs/willowapi)). Changes are recorded in the audit trail:
`area.member` (a member added or their role changed), `area.member_remove`, `area.access`
(who else may access an area), `area.register` and `user.role`.

## RESTRICTED AREAS

An area can be restricted to named members (its *everyone else* setting is `none`), for example
an unblinded data monitoring committee package. For everyone else (except site
administrators):

- nothing under the area is listed, shown, checked out or searchable, and it is reported as
  not found;
- content under it cannot be fetched by hash;
- outputs are only shown to users who can access every file they refer to;
- QC reviews are shown to users who can access the program and its dependencies, with a
  restricted QC program's row and diff hidden;
- audit events are hidden when their details mention a restricted area;
- links to restricted QC programs or dependencies are shown as "restricted";
- audit events are shown only for paths the user can access.

What is hidden is what a restricted area holds, not that it exists. Someone who guesses the
name of a restricted area can tell that it is one: a path in it is answered differently from
a path that was never there, so that a working copy never takes losing access for a deletion.
Do not put anything confidential in the name of an area.

Access checks ignore letter case and Unicode normalisation, as Willow's namespace does.

## CONTENT AND HASHES

Knowing a content hash is never enough to use the content. To reference stored bytes in a
commit or an output record, you must have uploaded those bytes yourself or be able to read a
file that holds them. The server's answer to "which objects are you missing?" is computed per
user, so it does not reveal whether someone else's content exists.

## SIGNING IN

As on a git host, programs sign in with a key and people sign records with a password:

- **wlw and the API**: an SSH key registered for the user. An administrator registers it with
  `willow user add-key` ([willow-user(1)](/docs/willow-user)); the user keeps the private key
  ([wlw-login(1)](/docs/wlw-login)). `wlw` signs a one-time challenge with the key and gets
  an API token that lasts 12 hours, then signs in again with the key by itself. The signature
  is bound to the server's host name, which the server checks against its `--public-url`
  ([willow-serve(1)](/docs/willow-serve)). A user can have up to 50 keys: Ed25519, ECDSA, FIDO
  security keys, or RSA of at least 2048 bits.
- **API tokens**: the API accepts bearer tokens only ([willowapi(7)](/docs/willowapi)). A
  token is a random value of which the server keeps only a hash. It stops working after 12
  hours, or at once when the user's password is reset, the user is deactivated or the key
  that obtained it is deleted.
- **Electronic signatures**: user name and password, re-entered at every signature
  ([willowsignatures(7)](/docs/willowsignatures)), whatever token is in use. `wlw` never
  sends the password for anything else.

Every user has a password, set when the account is made (`willow init`, `willow user add`) and
replaced with `willow user set-password`, which also revokes the user's tokens. Passwords are
8 to 1024 characters and may not be one of the 10,000 most common (a list built into Willow,
checked without any network call, in any mix of upper and lower case) or the user's own user
name, name or email address. Only a salted scrypt hash is stored.

Every user also has a unique email address, matched ignoring case in any script (so
`ÉLODIE@exemple.fr` is `élodie@exemple.fr`). An administrator changes it with
`willow user set-email`.

Grove, the web platform built on Willow, adds a web sign-in to the same accounts: browser
sessions, two-factor authentication, security keys and passkeys, and Google and Microsoft
accounts. That is described in Grove's own reference, not here. Nothing on this page needs
Grove.

## FAILED ATTEMPTS

Five failed signatures by one user within 15 minutes lock that account out of signing for the
rest of that window. A wrong user name counts like a wrong password. The user's tokens keep
working, so `wlw` can still commit, lock and read; only signing is refused. Lockouts are
stored in the repository, so restarting the server does not lift them; an administrator can
lift one with `willow user unlock` ([willow-user(1)](/docs/willow-user)), or the user can
wait for the window to end. `willow user set-password` lifts it too.

Each client address (an IPv4 address, or an IPv6 /64 network) also has an allowance of 20
failed sign-ins in 15 minutes, across all accounts: for `wlw`, SSH signatures that do not
verify. After that its sign-ins are refused for the rest of the window (`rate_limited`),
without being checked against any account. An IPv6 /64 also counts against its /48 network,
which has an allowance of 100: one site holds 65,536 /64s, and would otherwise get as many
allowances. Offering a key that is not registered is not a failure, so `wlw` can try each key
the user has. Behind a reverse proxy, set `--trusted-proxy`
([willow-serve(1)](/docs/willow-serve)) so Willow sees the real client address; otherwise all
users share the proxy's allowance.

Willow tracks at most 10,000 client addresses and 10,000 networks at a time. Older entries
expire after 15 minutes. When a list is full, a new entry takes the place of the least used
of 256 entries picked at random: entries that are not locked out go before locked ones, and
among those, fewer failures before more and older before newer. So filling the list pushes
out barely used entries, mostly the attacker's own, and an attacker can end a lockout early
only by first locking out nearly the whole list themselves. Refusing new entries instead
would let anyone with enough addresses stop everyone from signing in.

A `wlw` sign-in holds a one-time challenge from the server until it signs in or the challenge
expires two minutes later. Each client address may hold 20 at once, each IPv4 /24 or IPv6 /48
100, and each IPv4 /16 or IPv6 /32 1,000, so a client flooding the server with sign-ins, even
from many addresses in one network, is refused (`rate_limited`) without using up the sign-ins
the server holds for everyone else. Others in the flooding network are refused with it until
its challenges expire.

The audit trail records every failed signature (`signature.auth_failure`), signing lockouts
(`auth.lockout`) and unlocks (`auth.unlock`), SSH signatures that do not verify
(`auth.key_failure`, with the client address) from a client still within its allowance, and
client and network lockouts (`auth.client_lockout`). Attempts refused by a lockout are not
recorded, so one client writes at most 20 failure events, and a few lockout events, per 15
minutes. Key registrations (`sshkey.add`), sign-ins (`token.issue`), password resets
(`user.password_reset`), email changes (`user.email`) and deactivations (`user.active`) are
recorded too.

## THE SECRET KEY

A repository can hold two-factor secrets: Grove's web sign-in stores each user's
authenticator secret there. They are encrypted in the repository database (AES-256-GCM, each
bound to its user) with Willow's secret key, which is kept outside the database: by default
in `secret.key` in the data directory, made when the repository is first opened, or wherever
`--secret-key` names ([willow(1)](/docs/willow)). A copy of the database alone, such as a
leaked file or a database backup, therefore gives away no working second factor. Back the key
up apart from the database, and keep it where the database's backups are not: anyone with
both can read the secrets.

A repository that only `willow` has ever served holds no such secrets, and a lost key is then
simply made again. Once any user has set two-factor up, every `willow` command refuses to run
when the key that encrypted the secrets is missing or another key is given, rather than
treating two-factor as off. The message names the key file and the key's id. Restore the key
file, or name it with `--secret-key`. If it is lost for good, `willow user reset-2fa --all`
([willow-user(1)](/docs/willow-user)) works without it: it removes everyone's authenticator
app (users with a security key keep it, and their recovery codes), and the next command makes
a new key. `willow user reset-2fa --username` turns two-factor off for one user who has lost
every second factor.

Repositories from before encryption are upgraded when first opened: the key is made and each
secret is encrypted, recorded in the audit trail as `user.2fa_secret_encrypt`. Backups made
before the upgrade still hold the secrets in clear: protect or destroy them, or have users
set two-factor up again.
[willow-verify(1)](/docs/willow-verify) checks that every secret is encrypted and opens with
the key.

## SEE ALSO

[willow-user(1)](/docs/willow-user), [willow-area(1)](/docs/willow-area),
[willowsignatures(7)](/docs/willowsignatures), [wlw-login(1)](/docs/wlw-login)
