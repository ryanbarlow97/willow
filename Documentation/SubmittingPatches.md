Submitting Patches
==================

Here are some guidelines for contributing back to this project. There
is also [a short summary](../.github/CONTRIBUTING.md) and a guide to
how the code is written, [CodingGuidelines](CodingGuidelines.md).

Willow takes changes as pull requests on GitHub, at
<https://github.com/ryanbarlow97/willow>. Bug reports and proposals
are issues there, and questions about using Willow are asked in its
[Discussions](https://github.com/ryanbarlow97/willow/discussions). A
problem with security is reported privately instead; see
[SECURITY.md](../SECURITY.md).

## Open an issue before a large change

An issue is opened from a form, one for a bug report and one for a
proposal. Issues and discussions are public and stay public: leave out
study data, program code and the names of clients, compounds, studies,
servers and people. Made-up names describe a problem just as well.

For anything larger than a fix, open a proposal first and say what you
want to change and why. Willow keeps records that are relied on in
regulated work, and it never rewrites them: a stored format, a hashed
record or an audit event that ships has to be supported for good. It
is much cheaper to agree on the shape of a change before the code
exists. A small fix needs no issue: open the pull request.

A maintainer answers every issue, and its labels say where it stands:

 - `needs-triage`: the issue is new, and no maintainer has looked at
   it yet;
 - `needs-info`: a question to whoever opened it is waiting for an
   answer;
 - `accepted`: a maintainer agrees that the bug is a bug, or that the
   proposal should be built. A pull request for it is welcome. Say in
   the issue that you are working on it, so that nobody else starts
   the same work.

A proposal that is declined is closed with the reason. The labels
`wlw`, `willow`, `store`, `doc` and `build` name the part of Willow an
issue is about.

## Decide what to base your work on

Base your work on `main`. It is the only long-lived branch: fixes and
new features both start there, and releases are tagged on it.

## Make one pull request for one logical change

A pull request is merged as a single commit on `main`: its commits are
squashed, and history there is linear, one commit for each pull
request. So give each pull request one purpose. A bug fix and the
refactoring that made it easy are two pull requests; so are a new
option and an unrelated clean-up you noticed on the way.

Inside a pull request, commit as suits the work. Separate commits
that each do one thing make a large change easier to review, but they
do not survive the merge, so do not spend effort polishing them.

Do not mix whitespace or formatting changes into a change of
behaviour. Run `git diff --check` before committing: the
`check-whitespace` workflow runs the same check on every commit of a
pull request, and `gofmt` decides how the Go source is laid out.

## Describe your changes well

The title and description of the pull request become the message of
the commit on `main`. They are the record of the change: write them
for whoever reads the history in five years, not as a note to the
reviewer.

The title is a short summary of what the change does, 50 characters or
so, prefixed with the area it touches and a colon, with no full stop:

    wlw update: keep the local file when the server deleted it

Areas are command names (`wlw commit`, `willow serve`), packages
(`store`, `api`, `diff`) or `doc` for the documentation. The
description explains, in this order:

 - the problem: what is wrong with the current code, or what a user
   cannot do, described as it is observed;
 - why this change is the right way to solve it, and what else was
   considered if the choice is not obvious;
 - anything a reader needs to know that the diff does not show: a
   format that stays readable, a message that changed, a case that is
   deliberately left alone.

Describe the current state in the present tense ("the lock is released
before the manifest is saved") and give orders to the code base to
change it ("save the manifest first"), instead of "this patch saves"
or "I changed".

When a change fixes an issue, say so in the description with
`Fixes #123`. Keep the description current as the pull request
changes: what is merged is what it says at the end, not what it said
when you opened it.

## Test and document your change

Run the whole suite before you push:

    make test

 - A bug fix comes with a test that fails without it.
 - A new command, option or message comes with tests of what it does,
   including what it refuses.
 - A change to what a command does, or to a file format or an API
   request, comes with the change to its page under `Documentation/`
   in the same pull request. The pages are the reference users read at
   `/docs`; `go test ./Documentation/` checks that they render and
   that every link between them resolves.

If you changed something under `web/`, the documentation templates or
the topic icons in `Documentation/docs.go`, rebuild the assets with
`make doc-assets` and commit the result; CI checks that they are up
to date.

<a id="sign-off"></a>
## Certify your work by adding your `Signed-off-by` trailer

To improve tracking of who did what, we ask you to certify that you
wrote the patch or have the right to pass it on under the same license
as ours, by "signing off" your patch. Without sign-off, we cannot
accept your patches.

If (and only if) you certify the below D-C-O:

> Developer's Certificate of Origin 1.1
>
> By making a contribution to this project, I certify that:
>
> a. The contribution was created in whole or in part by me and I
>    have the right to submit it under the open source license
>    indicated in the file; or
>
> b. The contribution is based upon previous work that, to the best
>    of my knowledge, is covered under an appropriate open source
>    license and I have the right under that license to submit that
>    work with modifications, whether created in whole or in part
>    by me, under the same open source license (unless I am
>    permitted to submit under a different license), as indicated
>    in the file; or
>
> c. The contribution was provided directly to me by some other
>    person who certified (a), (b) or (c) and I have not modified
>    it.
>
> d. I understand and agree that this project and the contribution
>    are public and that a record of the contribution (including all
>    personal information I submit with it, including my sign-off) is
>    maintained indefinitely and may be redistributed consistent with
>    this project or the open source license(s) involved.

you add a "Signed-off-by" trailer to your commit, that looks like
this:

    Signed-off-by: Random J Developer <random@developer.example.org>

This line can be added by git if you run the `git commit` command with
the `-s` option.

Notice that you can place your own `Signed-off-by` trailer when
forwarding somebody else's patch with the above rules for D-C-O.
Indeed you are encouraged to do so. Do not forget to keep the original
author's name and address as the commit's author.

Please use a known identity in the `Signed-off-by` trailer: the name
you are known by, not a pseudonym the project cannot associate with a
person. The trailer must name the commit's author; the `check-style`
workflow checks that every commit of a pull request carries one
(merge commits, such as the one GitHub makes when you update your
branch from `main`, are not checked). The commits of the pull request,
with their sign-offs, stay on its page as the record of who certified
what.

The license of the project is the GNU General Public License version
2, in the file [COPYING](../COPYING). Do not submit code under any
other license unless it is a separate file that says so and its
license is compatible with it.

## Send your pull request

Push your branch to your fork and open a pull request against `main`.
Nothing is pushed to `main` directly. Then:

 - wait for the checks. `CI` builds and tests on Linux, Windows and
   macOS, cross compiles for the other platforms and builds the
   reference; `check-whitespace` and `check-style` look at each
   commit. All of them must pass;
 - answer review comments in the pull request and push further
   commits in response. Every conversation must be resolved before
   the merge, and a new push dismisses an earlier approval, so the
   change is approved as it finally stands;
 - keep the branch up to date with `main`: it must contain the latest
   `main` to be merged. Use the "Update branch" button on the pull
   request, or rebase and force-push.

A change is merged, by squashing, when a code owner (see the file
[CODEOWNERS](../.github/CODEOWNERS)) has approved it, the checks pass and the
branch is up to date. The maintainer may ask for a change to be split
or reworded, and may decline a change that does not fit the project
even when the code is good; waiting for the issue to be labelled
`accepted` avoids that surprise.
