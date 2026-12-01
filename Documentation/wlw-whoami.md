---
label: whoami
summary: Show the signed-in user
---
## NAME

wlw-whoami - Show the signed-in user

## SYNOPSIS

```synopsis
wlw whoami [--server <url>]
```

## DESCRIPTION

Prints the user name, printed full name, server and role (`admin`, `programmer` or `viewer`)
of the token in use. The printed full name is the one that appears on your electronic
signatures.

## EXAMPLES

```
$ wlw whoami
alice (Alice Brennan) on https://willow.example.com, role programmer
```

## SEE ALSO

[wlw-login(1)](/docs/wlw-login), [willowaccess(7)](/docs/willowaccess)
