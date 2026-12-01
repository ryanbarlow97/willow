## Contributing to Willow

Thanks for taking the time to contribute to Willow! The Willow community
uses github.com for its contributions: bug reports and proposals are
[issues](https://github.com/ryanbarlow97/willow/issues), questions are asked
in [Discussions](https://github.com/ryanbarlow97/willow/discussions), and
code submissions and code reviews are pull requests.

Please read [our submission guidelines](../Documentation/SubmittingPatches.md)
to learn how a change is prepared, described and signed off, and
[our coding guidelines](../Documentation/CodingGuidelines.md) for how the
code and the documentation are written.

In short:

- For anything larger than a fix, open a proposal first and wait for it to be
  labelled `accepted`. A small fix needs no issue.
- Issues, discussions and pull requests are public: leave out study data,
  the code of study programs, and the names of clients, compounds, studies
  and servers.
- Start from `main`, and make each pull request one logical change that builds
  and passes `make test`. It is merged as one commit.
- Describe the problem and why the change is the right fix in the pull
  request's title and description: they become the commit message.
- Sign every commit off (`git commit -s`): it certifies the
  [Developer's Certificate of Origin](../Documentation/SubmittingPatches.md#sign-off).
- A change to what a command does comes with its test and with the change to
  its page under `Documentation/`.

Issues that are security relevant are reported privately, never in a public
issue or pull request: see [SECURITY.md](../SECURITY.md).

Your friendly Willow community!
