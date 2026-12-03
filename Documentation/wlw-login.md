---
label: login
summary: Sign in to a Willow server with an SSH key
---
## NAME

wlw-login - Sign in to a Willow server with an SSH key

## SYNOPSIS

```synopsis
wlw login <server> [-i <keyfile>]
```

## DESCRIPTION

`wlw` signs in with an SSH key, the way git signs in to a git host. Your password signs QC
records; `wlw` never sends it anywhere else.

Before the first sign-in, a key must be registered for your account on the server. Make a key
pair if you have none (`ssh-keygen -t ed25519`) and give the public half (the contents of
`~/.ssh/id_ed25519.pub`) to an administrator, who registers it with
[willow-user(1)](/docs/willow-user) `add-key`. The private key never leaves your computer.

Where the server runs Grove, the web platform built on Willow, you can also register a key
yourself under **Settings, SSH keys** (`<server>/settings/keys`): paste a public key, or have
Grove generate a key pair and save the private key it shows you once as
`~/.ssh/willow_ed25519`.

`wlw login` asks the server for a one-time challenge and signs it with the key, bound to the
server's host name, so the signature cannot be replayed, and the server refuses signatures
made for any other server: it checks them against its `--public-url`
([willow-serve(1)](/docs/willow-serve)), and without one accepts sign-ins only through
`localhost`. The server answers with an API token that lasts 12 hours. When the token expires, or
is revoked, `wlw` signs in again with the same key, as the same user, before the next command,
so you do not run `wlw login` again until you change keys. It never switches to another key:
if that key is no longer registered or no longer available, run `wlw login` again. The server
becomes the default for commands run outside a working copy.

Without `-i`, `wlw` tries, in order, the keys in your SSH agent and the files
`willow_ed25519`, `id_ed25519`, `id_ecdsa` and `id_rsa` in `~/.ssh`, and uses the first one
registered for an account. Keys in files protected by a passphrase are tried last, and `wlw` asks
for a passphrase only when it reaches one; from a script, load such a key into the agent
instead. On Windows `wlw` uses the OpenSSH Authentication Agent service when it is running.

The server accepts Ed25519, ECDSA, FIDO security keys (`sk-ssh-ed25519@openssh.com` and
`sk-ecdsa-sha2-nistp256@openssh.com`, through the agent) and RSA keys of at least 3072 bits;
an RSA key of at least 2048 bits that is already registered still signs in.
When a key is deleted from an account, every `wlw` that used it is signed out.

The server also accepts post-quantum keys: the ML-DSA and Ed25519 pair of OpenSSH 10.6
(`ssh-keygen -t mldsa44-ed25519`), and plain ML-DSA keys (`ssh-mldsa-44`, `ssh-mldsa-65` and
`ssh-mldsa-87`). `wlw` cannot read an OpenSSH 10.6 key from its file yet: load it into the
agent with `ssh-add` and run `wlw login` without `-i`.

The server limits the sign-ins in progress from each client address and network. If something on
your network floods it with sign-ins, `wlw` stops with `cannot sign in to <server>: too many
sign-ins in progress from your network`; try again a minute or two later. The same applies when
`wlw` signs in again on its own before another command.

## OPTIONS

_&lt;server&gt;_
:   The Willow server, such as `https://willow.example.com`. A name without `http://` or
    `https://` is taken as `https://`, except `localhost`, and a server you are already
    signed in to over `http://`. Over `http://` your sign-in and your signing password cross
    the network unencrypted.

`-i`, `--identity` _&lt;keyfile&gt;_
:   The private key file to sign in with; no other key is tried. If the same key is loaded
    in ssh-agent, `wlw` uses the agent's copy and asks no passphrase.

## EXAMPLES

Sign in with the key in your agent or `~/.ssh`:

```
$ wlw login https://willow.example.com
Signed in to https://willow.example.com as akhan (Ali Khan) with SSH key SHA256:Qp4u…Jw (ssh-agent)
```

With a particular key, for example a key that a batch account uses:

```
$ wlw login https://willow.example.com -i ~/.ssh/willow_batch
```

When no registered key is found, `wlw` says which keys it tried:

```
$ wlw login https://willow.example.com
wlw: none of your SSH keys is registered on https://willow.example.com. An administrator registers one with 'willow user add-key'; if the server runs Grove, add one yourself at https://willow.example.com/settings/keys. Then run 'wlw login' again.
Tried:
  SHA256:8hTx…0c (/home/akhan/.ssh/id_ed25519)
```

## FILES

`credentials.json` in `WILLOW_CONFIG_DIR`
:   For each server: your user name, the current API token and its expiry, the fingerprint of
    the key that signed in and, when it is a file, the file's path. Readable by its owner
    only. Private keys are never copied into it.

## SEE ALSO

[wlw-whoami(1)](/docs/wlw-whoami), [wlw(1)](/docs/wlw), [willowaccess(7)](/docs/willowaccess),
[willow-user(1)](/docs/willow-user)
