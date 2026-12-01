#!/usr/bin/env bash
#
# Check that every commit after a specified point carries a Signed-off-by
# trailer from its author (see Documentation/SubmittingPatches.md).
#

baseCommit=$1

if test "$#" -ne 1 || test -z "$1"
then
	echo "USAGE: $0 <BASE_COMMIT>"
	exit 1
fi

if ! git rev-parse --quiet --verify "${baseCommit}" >/dev/null
then
	echo "Invalid <BASE_COMMIT> '${baseCommit}'"
	exit 1
fi

missing=0
for commit in $(git rev-list --no-merges "${baseCommit}"..)
do
	author=$(git log -1 --format='%an <%ae>' "${commit}")
	if ! git log -1 --format='%(trailers:key=Signed-off-by,valueonly)' "${commit}" |
		grep -qxF "${author}"
	then
		echo "$(git log -1 --format='%h %s' "${commit}")"
		echo "    lacks 'Signed-off-by: ${author}'"
		missing=$((missing + 1))
	fi
done

if test "${missing}" -gt 0
then
	echo ""
	echo "Sign your commits off with 'git commit -s' (to fix the ones above:"
	echo "'git rebase --signoff ${baseCommit: 0:7}'), which certifies the Developer's"
	echo "Certificate of Origin in Documentation/SubmittingPatches.md."
	exit 2
fi
