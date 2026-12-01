---
label: willow user
summary: Add, deactivate and unlock users, change site roles, reset passwords and two-factor sign-in, change email addresses, and register SSH keys
---
## NAME

willow-user - Add, deactivate and unlock users, change site roles, reset passwords and two-factor sign-in, change email addresses, and register SSH keys

## SYNOPSIS

```synopsis
willow user add --data <dir> --username <user> --name <full-name> --email <email>
                [--role (programmer|viewer|admin)]
willow user add-key --data <dir> --username <user> --key <file.pub> [--title <title>]
willow user set-password --data <dir> --username <user>
willow user set-email --data <dir> --username <user> --email <email>
willow user set-role --data <dir> --username <user> --role (programmer|viewer|admin)
willow user deactivate --data <dir> --username <user>
willow user unlock --data <dir> --username <user>
willow user reset-2fa --data <dir> --username <user>
willow user reset-2fa --data <dir> --all
```

## DESCRIPTION

`add` creates a user and asks for an initial password: 8 to 1024 characters, not one of the
most common passwords, and not the user's own user name, name or email address. The user
re-enters the password at every electronic signature
([willowsignatures(7)](/docs/willowsignatures)); it never signs `wlw` in. The email
address is required and must be unique. Addresses match ignoring case in any script and
Unicode normalisation form, and an internationalised domain matches its `xn--` form, so
`ÉLODIE@Exemple.fr` and `élodie@exemple.fr`, or `jörg@bücher.de` and `jörg@xn--bcher-kva.de`,
are one address. Willow keeps the address as it was typed.

Upgrading a repository made before Willow matched non-ASCII case can find two accounts whose
addresses are now the same address. The oldest account keeps it; each other account loses its
address, with a `user.email` event in the audit trail. Willow reports each one when it opens
the repository; give those users a new address with `set-email`.

`add-key` registers an SSH public key (an `id_*.pub` file, or `-` for standard input) so the
user can sign in with [wlw-login(1)](/docs/wlw-login). The user makes the key pair
(`ssh-keygen -t ed25519`) and gives the administrator the public half; the private key never
leaves their computer. Without `--title`, the key is listed under its own comment. A user can
have up to 50 keys. `willow` has no command that removes a single key: to stop a user's keys
being accepted, deactivate the account. Where the repository is served by Grove, the web
platform built on Willow, users can also add and delete their own keys there, under
**Settings, SSH keys**.

`set-password` sets a new password for a user who has forgotten theirs, or who wants to change
it, so they can sign records again. It asks for the new password (or reads it from standard
input when that is not a terminal; the same rules as for `add` apply), revokes all of the
user's tokens, and is recorded in the audit trail as `user.password_reset`. Their SSH keys
stay registered, so `wlw` signs in again by itself. It does not reactivate a deactivated
user. It also lifts any lockout after failed password attempts, as `unlock` does.

`set-email` changes a user's email address at once. Check the address first: it must not
belong to someone else. It is recorded in the audit trail as `user.email`.

`set-role` changes a user's site role. The last active site administrator cannot be demoted.
A read-only user (`viewer`) is a reader at most in every project they are a member of; their
project roles are kept, and apply again if they are given back a programmer account. The
change is recorded in the audit trail as `user.role`.

`deactivate` blocks a user from signing in, refuses their SSH keys and revokes all of their
tokens. Users are never deleted, so every audit entry and signature keeps resolving to a real
person.

`unlock` lifts a lockout after failed password attempts ([willowaccess(7)](/docs/willowaccess))
before its 15 minutes are up, and records it in the audit trail. It works while the server is
running. Lockouts of client addresses and networks are not lifted; they end with their window.

`reset-2fa` turns off a user's two-factor authentication and deletes their security keys,
authenticator app and recovery codes. Two-factor authentication belongs to Grove's web
sign-in, but its secrets are kept in the repository, so the command that resets them is
here. It is for a user who has lost their keys, their app and
their recovery codes. Confirm who is asking before you run it. The user then signs in to
Grove with their password alone until they set two-factor up again. The reset is recorded in
the audit trail as `user.2fa_reset`.

`reset-2fa --all` removes every user's authenticator app, and discards set-ups not yet
confirmed. It is for a lost secret key ([willow(1)](/docs/willow)): without the key no
authenticator secret can be read, so once any user has set two-factor up, every `willow`
command refuses to open the repository until the key is restored or two-factor is reset. It
runs without the key, and records a `user.2fa_reset` for each user who had the app on.
Security keys need no secret key, so users who also have one keep it, and their recovery
codes, and stay protected; for everyone else two-factor is off. Willow makes a new key the
next time it opens the repository; tell the users to set their app up again.

## ROLES

These are site roles. What a user may do in each study or deliverable also depends on their
project role there ([willowaccess(7)](/docs/willowaccess), [willow-area(1)](/docs/willow-area)).

`programmer`
:   Works in projects with the role each gives: a contributor (commit, lock, request and
    perform QC, record outputs) unless a project says otherwise. The default.

`viewer`
:   A read-only account, a reader at most in every project: statisticians, data managers,
    auditors and sponsor reviewers.

`admin`
:   Site administrator: an admin of every project, plus managing users and site roles.

## OPTIONS

`--username` _&lt;user&gt;_
:   The user the command acts on.

`--name` _&lt;full-name&gt;_
:   The user's full name, printed on every electronic signature they make.

`--email` _&lt;email&gt;_
:   The user's email address.

`--role` _&lt;role&gt;_
:   `programmer`, `viewer` or `admin`. For `add` it defaults to `programmer`; `set-role`
    requires it.

`--key` _&lt;file.pub&gt;_
:   The SSH public key file, or `-` to read the key from standard input.

`--title` _&lt;title&gt;_
:   A name for the key, such as the computer it is on.

`--all`
:   With `reset-2fa`: every user, instead of `--username`.

## EXAMPLES

```
$ willow user add --data /srv/willow --username akhan --name "Ali Khan" --email akhan@example.org
Password for akhan:
Repeat password:
Added akhan (Ali Khan), role programmer
$ willow user add-key --data /srv/willow --username akhan --key akhan.pub --title "SAS desktop"
Added SSH key SHA256:Qp4u…Jw (SAS desktop) to akhan
$ willow user set-password --data /srv/willow --username akhan
New password for akhan:
Repeat password:
Set a new password for akhan and revoked their tokens
$ willow user set-email --data /srv/willow --username akhan --email ali.khan@example.org
Changed the email address of akhan to ali.khan@example.org
$ willow user reset-2fa --data /srv/willow --username akhan
Turned off two-factor authentication for akhan; they sign in with their password alone until they set it up again
$ willow user reset-2fa --data /srv/willow --all
Removed the authenticator app of mlopez; they keep two-factor authentication with their security keys
Turned off two-factor authentication for 2 users (akhan, jsmith); they sign in with their password alone until they set it up again
$ willow user set-role --data /srv/willow --username akhan --role admin
akhan is now a site administrator
$ willow user deactivate --data /srv/willow --username akhan
Deactivated akhan and revoked their tokens
$ willow user unlock --data /srv/willow --username akhan
Unlocked akhan: their failed password attempts are cleared
```

## SEE ALSO

[willowaccess(7)](/docs/willowaccess), [wlw-login(1)](/docs/wlw-login),
[willow-area(1)](/docs/willow-area)
