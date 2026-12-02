---
label: willow init
summary: Create a repository and its first administrator
---
## NAME

willow-init - Create a repository and its first administrator

## SYNOPSIS

```synopsis
willow init --data <dir> --admin <user> --name <full-name> --email <email>
```

## DESCRIPTION

Creates an empty repository in _&lt;dir&gt;_ and an administrator account. Asks for the
administrator's password twice (or reads it from the first line of standard input when that
is not a terminal) before it creates anything. Refuses to run if _&lt;dir&gt;_ already holds
a repository.

Also makes Willow's secret key, which encrypts two-factor secrets, in `secret.key` in
_&lt;dir&gt;_, or in the file `--secret-key` names ([willow(1)](/docs/willow)). Back it up
apart from the database ([willowaccess(7)](/docs/willowaccess)). A directory `init` makes,
the database and the objects are readable by their owner only.

The full name is printed on every electronic signature the user makes, so use the person's
legal name.

The new administrator has a password, which signs records, but no SSH key yet. Register one
with [willow-user(1)](/docs/willow-user) `add-key` so they can sign in with
[wlw-login(1)](/docs/wlw-login).

## OPTIONS

`--admin` _&lt;user&gt;_
:   The administrator's user name.

`--name` _&lt;full-name&gt;_
:   The administrator's printed full name.

`--email` _&lt;email&gt;_
:   The administrator's email address, required. No two users may have the same address.

## EXAMPLES

```
$ willow init --data /srv/willow --admin jsmith --name "Jane Smith" --email jsmith@example.org
Administrator password:
Repeat password:
Initialised a Willow repository in /srv/willow with administrator jsmith
```

## SEE ALSO

[willow-user(1)](/docs/willow-user), [willow-area(1)](/docs/willow-area),
[willow-serve(1)](/docs/willow-serve)
