---
label: willowtutorial
summary: A tutorial introduction to Willow
kind: guide
section: 7
---
## NAME

willowtutorial - A tutorial introduction to Willow

## SYNOPSIS

```synopsis
willow *
wlw *
```

## DESCRIPTION

This tutorial sets up a Willow server and walks through one program's life: adding it,
locking and changing it, committing, requesting independent QC, approving it with an
electronic signature, and recording the output it produces. Everything runs on one computer,
so you can follow it on your own machine. It needs two users, because nobody may QC their own
program: Alice writes the program and Bob reviews it.

## INSTALLING

Willow needs Go 1.27 or later to build. There is no cgo, so the binaries cross-compile.

```
$ git clone https://github.com/ryanbarlow97/willow && cd willow
$ go build -o bin/ ./cmd/...          # bin/wlw, bin/willow, bin/willow-docs
$ GOOS=windows GOARCH=amd64 go build -o bin/ ./cmd/wlw    # wlw.exe for SAS desktops
```

Put `bin/wlw` and `bin/willow` on your `PATH`.

## CREATING A REPOSITORY

[willow-init(1)](/docs/willow-init) creates the repository and its first user, a site
administrator. It asks for her password, which she will use to sign records:

```
$ willow init --data demo-data --admin alice --name "Alice Brennan" --email alice@example.org
Administrator password:
Repeat password:
Initialised a Willow repository in demo-data with administrator alice
```

Add the second programmer ([willow-user(1)](/docs/willow-user)):

```
$ willow user add --data demo-data --username bob --name "Bob Okafor" --email bob@example.org
Password for bob:
Repeat password:
Added bob (Bob Okafor), role programmer
```

Register the directories the work will live in: a compound, a study in it, and the study's
CSR reporting effort ([willow-area(1)](/docs/willow-area)):

```
$ willow area add --data demo-data --path CPD4417 --kind compound --title "CPD-4417"
Registered compound CPD4417
$ willow area add --data demo-data --path CPD4417/STUDY201 --kind study --title "Study 201"
Registered study CPD4417/STUDY201
$ willow area add --data demo-data --path CPD4417/STUDY201/CSR --kind effort --title "Study 201 CSR"
Registered effort CPD4417/STUDY201/CSR
```

## REGISTERING SSH KEYS

`wlw` signs in with an SSH key rather than the password, as git does with a git host. Make a
key pair for each user and register the public halves. On a real server each user makes
their own key and sends the administrator only the `.pub` file.

```
$ ssh-keygen -t ed25519 -C alice -f ~/.ssh/willow_ed25519
$ ssh-keygen -t ed25519 -C bob -f ~/.ssh/willow_bob
$ willow user add-key --data demo-data --username alice --key ~/.ssh/willow_ed25519.pub
Added SSH key SHA256:u7hn…M1o (alice) to alice
$ willow user add-key --data demo-data --username bob --key ~/.ssh/willow_bob.pub
Added SSH key SHA256:AA4Z…YfI (bob) to bob
```

## STARTING THE SERVER

```
$ willow serve --data demo-data
No --public-url: wlw can sign in only through localhost. Set it so other computers can.
Willow serving demo-data on :8080
```

Leave it running and open another terminal. `http://localhost:8080/docs` is this reference.
[willow-serve(1)](/docs/willow-serve) describes serving a team.

## CHECKING OUT A REPORTING EFFORT

As Alice:

```
$ wlw login localhost:8080
Signed in to http://localhost:8080 as alice (Alice Brennan) with SSH key SHA256:u7hn…M1o (/home/alice/.ssh/willow_ed25519)
$ wlw checkout CPD4417/STUDY201/CSR
Checked out //CPD4417/STUDY201/CSR at r0 into CSR (0 files)
$ cd CSR
```

The reporting effort is empty: nothing has been committed yet.

## ADDING A PROGRAM

Write `adam/adsl.sas`, then schedule it to be added and commit it. Every commit needs a
reason:

```
$ mkdir adam
$ $EDITOR adam/adsl.sas
$ wlw add adam/adsl.sas
A adam/adsl.sas
$ wlw commit -m "ADSL: first version"
A CPD4417/STUDY201/CSR/adam/adsl.sas
Committed r1
$ ls -l adam/adsl.sas
-r--r--r--  1 alice  staff  79 Dec  1 19:10 adam/adsl.sas
```

There was nothing to push: the server made revision 1. The file is now read-only, because
you have not locked it.

## CHANGING A PROGRAM

```
$ wlw lock -m "derive AGEGR1" adam/adsl.sas
Locked CPD4417/STUDY201/CSR/adam/adsl.sas
$ $EDITOR adam/adsl.sas
$ wlw status
Workspace //CPD4417/STUDY201/CSR at r0
M K adam/adsl.sas
Locked by you: adam/adsl.sas
$ wlw diff
$ wlw commit -m "ADSL: derive AGEGR1 per SAP section 6.2"
M CPD4417/STUDY201/CSR/adam/adsl.sas
Committed r2
```

While Alice holds the lock, nobody else can change ADSL. She keeps it after the commit;
`wlw commit --release` or [wlw-unlock(1)](/docs/wlw-unlock) gives it back.

## REQUESTING QC

Bob is the independent QC programmer. Request QC; `wlw` asks you to sign with your user name
and password:

```
$ wlw qc request adam/adsl.sas --reviewer bob
Electronic signature
  Meaning: Author: program is ready for QC (CPD4417/STUDY201/CSR/adam/adsl.sas)
  Signer:  alice
By entering your password you sign this record.
User name: alice
Password:
Opened QC review #1 for CPD4417/STUDY201/CSR/adam/adsl.sas at r2, assigned to bob
```

## APPROVING

Bob works in a third terminal. `wlw` remembers one sign-in per server, so on a computer that
Alice also uses, Bob keeps his in a directory of his own:

```
$ export WILLOW_CONFIG_DIR=~/.config/willow-bob
$ wlw login localhost:8080 -i ~/.ssh/willow_bob
Signed in to http://localhost:8080 as bob (Bob Okafor) with SSH key SHA256:AA4Z…YfI (/home/alice/.ssh/willow_bob)
$ wlw qc list --mine
#1     open               CPD4417/STUDY201/CSR/adam/adsl.sas           r2     alice -> bob
$ wlw qc show 1
```

`wlw qc show` prints exactly what he must check: the program since its last validation,
which for a first review is all of it. Bob reruns his double-programmed QC program, compares,
and signs:

```
$ wlw qc approve 1 -m "QC program matches; PROC COMPARE shows no unequal values"
You are signing review #1, which covers:
  program     CPD4417/STUDY201/CSR/adam/adsl.sas at r2 (16f3c20b9e8d)
Electronic signature
  Meaning: QC reviewer: program validated (review #1)
  Signer:  bob
By entering your password you sign this record.
User name: bob
Password:
Review #1 (CPD4417/STUDY201/CSR/adam/adsl.sas) is approved
$ wlw qc status CPD4417/STUDY201/CSR
PROGRAM                                      STATE        HEAD   VALIDATED AUTHOR     QC BY      LOCK
CPD4417/STUDY201/CSR/adam/adsl.sas           validated    r2     r2        alice      bob        alice
```

ADSL is validated at r2, and the signature binds the exact content of the program. Any later
commit to it returns it to development, because validation always belongs to exact content;
the next review then shows only what changed since r2.

## RECORDING THE OUTPUT

Back in Alice's working copy, run the program and record what it produced:

```
$ sas adam/adsl.sas
$ wlw output record data/adam/adsl.xpt --program adam/adsl.sas --log logs/adsl.log
Recorded CPD4417/STUDY201/CSR/data/adam/adsl.xpt from CPD4417/STUDY201/CSR/adam/adsl.sas@r2: validated
$ wlw output list
validated    CPD4417/STUDY201/CSR/data/adam/adsl.xpt      CPD4417/STUDY201/CSR/adam/adsl.sas@r2
```

The dataset itself is not stored, only its hash. If ADSL is changed again, this output is
listed as stale until the program is rerun and the output recorded again.

## CHECKING THE REPOSITORY

On the server, [willow-verify(1)](/docs/willow-verify) re-checks every revision, object,
signature and audit entry:

```
$ willow verify --data demo-data
Checked 2 revisions, 3 blobs, 18 audit events, 2 signatures, 1 reviews, 0 two-factor secrets
Head r2 55a0eeb312..., audit #18 f7ed5673f6...
All integrity checks passed.
```

## WHERE TO GO NEXT

- [willowqc(7)](/docs/willowqc): the QC lifecycle in detail.
- [willowsignatures(7)](/docs/willowsignatures): what a signature records and how it is verified.
- [willowprovenance(7)](/docs/willowprovenance): output statuses.
- [willowaccess(7)](/docs/willowaccess): roles, restricted areas and signing in.
- [wlw(1)](/docs/wlw) and [willow(1)](/docs/willow): every command.

Grove, a web platform built on Willow and a separate product, adds a web interface to the
same repository: the study tree, QC trackers, reviews and diffs in a browser.

## SEE ALSO

[willowglossary(7)](/docs/willowglossary), [willow(1)](/docs/willow), [wlw(1)](/docs/wlw)
