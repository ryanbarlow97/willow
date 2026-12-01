#!/usr/bin/env bash
#
# Check that every commit in a range carries a Signed-off-by trailer from its
# author (see Documentation/SubmittingPatches.md). The range ends at the head
# of the pull request, not at HEAD: in a pull request's checkout, HEAD is a
# merge commit that GitHub made and nobody signed. Merge commits are not
# checked: a branch must be up to date with main to be merged, and the
# "Update branch" button brings it up to date with a merge commit that
# GitHub writes and that cannot be signed off.
#

baseCommit=$1
headCommit=$2

if test "$#" -ne 2 || test -z "$1" || test -z "$2"
then
	echo "USAGE: $0 <BASE_COMMIT> <HEAD_COMMIT>"
	exit 1
fi

for c in "${baseCommit}" "${headCommit}"
do
	if ! git rev-parse --quiet --verify "${c}^{commit}" >/dev/null
	then
		echo "Invalid commit '${c}'"
		exit 1
	fi
done

missing=0
for commit in $(git rev-list --no-merges "${baseCommit}".."${headCommit}")
do
	author=$(git log -1 --format='%an <%ae>' "${commit}")
	# Dependabot signs its commits off with an address other than the one
	# it commits with, so its sign-off is accepted on its own commits.
	also=${author}
	if test "${author}" = 'dependabot[bot] <49699333+dependabot[bot]@users.noreply.github.com>'
	then
		also='dependabot[bot] <support@github.com>'
	fi
	if ! git log -1 --format='%(trailers:key=Signed-off-by,valueonly)' "${commit}" |
		grep -qxF -e "${author}" -e "${also}"
	then
		echo "$(git log -1 --format='%h %s' "${commit}")"
		echo "    lacks 'Signed-off-by: ${author}'"
		missing=$((missing + 1))
	fi
done

if test "${missing}" -gt 0
then
	echo ""
	echo "Sign your commits off with 'git commit -s', which certifies the"
	echo "Developer's Certificate of Origin in Documentation/SubmittingPatches.md."
	echo "'git commit --amend -s' adds a missing sign-off to the last commit."
	exit 2
fi
