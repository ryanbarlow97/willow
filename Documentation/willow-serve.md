---
label: willow serve
summary: Serve the API and documentation
---
## NAME

willow-serve - Serve the API and documentation

## SYNOPSIS

```synopsis
willow serve --data <dir> [--addr <host:port>] [--public-url <url>]
             [--trusted-proxy <address-or-cidr>]...
```

## DESCRIPTION

Serves, on one port:

- `/api/v1/`, the Willow JSON API ([willowapi(7)](/docs/willowapi)), authenticated with bearer
  tokens only, which `wlw` obtains with an SSH key;
- `/docs/`, this reference, which needs no sign-in.

`/` redirects to `/docs/`. There is no web interface: people work through
[wlw(1)](/docs/wlw) and the API, and an administrator manages users, SSH keys and areas with
[willow-user(1)](/docs/willow-user) and [willow-area(1)](/docs/willow-area), which work while
the server is running. Grove, a web platform built on Willow and a separate product, serves
the same API and reference with a web interface beside them.

In production, put Willow behind a reverse proxy that terminates TLS, and pass `--public-url`
with the `https://` address users reach it at. `wlw` signs each SSH sign-in for the host it
connects to, and Willow accepts only signatures for its public URL, so a server that a user
signs in to cannot pass their signature on to this one. Without `--public-url`, `wlw` can
sign in only through `localhost` (for trying Willow out on one computer), and Willow logs a
reminder.
Have the proxy offer the post-quantum key exchange `X25519MLKEM768`, which `wlw` asks for
first.
Pass the proxy's address with `--trusted-proxy`, and have the proxy append the client's
address to `X-Forwarded-For` (with nginx,
`proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;`), so failed sign-ins, and `wlw`
sign-ins in progress, are limited per client rather than for everyone at once
([willowaccess(7)](/docs/willowaccess)).

Willow logs each request with its method, path and the time it took.

To stop the server, interrupt it or send it SIGTERM, as a service manager does. It stops
accepting connections and finishes the requests in progress, for up to 30 seconds, so a
commit under way is completed and answered. A connection that sends nothing is closed: one
that has not sent its request headers within 10 seconds, a request that takes more than
5 minutes to arrive, and an idle connection after 2 minutes.

## OPTIONS

`--addr` _&lt;host:port&gt;_
:   The listen address. Defaults to `:8080`.

`--public-url` _&lt;url&gt;_
:   The address `wlw` reaches Willow at, such as `https://willow.example.com`: a plain
    `http://` or `https://` URL, with no user name, query or fragment. `wlw` sign-ins signed
    for any other host are refused. Without it, `wlw` can sign in only through `localhost`,
    `127.0.0.1` or `::1`.

`--trusted-proxy` _&lt;address-or-cidr&gt;_
:   A reverse proxy in front of Willow, as an IP address or CIDR prefix such as `10.0.0.0/8`.
    Repeat it, or separate values with commas, for several. Willow limits failed sign-ins, and
    `wlw` sign-ins in progress, per client address (failed sign-ins also per IPv6 /48
    network), which it normally takes from the connection. For connections from a trusted
    proxy, it takes the address from `X-Forwarded-For` instead: the rightmost address that is
    not itself a trusted proxy. `X-Forwarded-For` from any other connection is ignored, since a
    client could send whatever it liked.

`--data` is described in [willow(1)](/docs/willow).

## EXAMPLES

On one computer, to try Willow out:

```
$ willow serve --data demo-data
No --public-url: wlw can sign in only through localhost. Set it so other computers can.
Willow serving demo-data on :8080
```

Behind a reverse proxy on the same computer:

```
$ willow serve --data /srv/willow --addr 127.0.0.1:8080 --public-url https://willow.example.com \
    --trusted-proxy 127.0.0.1
Willow serving /srv/willow on 127.0.0.1:8080
```

## SEE ALSO

[willow(1)](/docs/willow), [willowapi(7)](/docs/willowapi), [willowaccess(7)](/docs/willowaccess)
