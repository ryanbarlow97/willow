#!/usr/bin/env bash
#
# Build the files of a release: for each platform Willow runs on, an archive
# of the three programs with COPYING and README.md, and a SHA256SUMS file to
# check the archives against.
#
# The version in the names of the files is the one the go command recorded
# in the programs, which is the tag of the commit that is checked out. With
# a tag as the second argument, fail unless every program was built from
# exactly that tag: a checkout that lacks the tag, or has a changed file,
# must not be published under its name.
#
# The same commit gives the same files, byte for byte, wherever it is built.
# Needs GNU tar and zip.
#

outputDir=$1
tag=$2

if test "$#" -lt 1 || test "$#" -gt 2 || test -z "$1"
then
	echo "USAGE: $0 <OUTPUT_DIR> [<TAG>]"
	exit 1
fi

set -e -o pipefail

platforms="linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# Build everything before writing anything: the output directory may be in
# the checkout, and a new file there makes every later build "+dirty".
version=
for platform in $platforms
do
	goos=${platform%/*}
	goarch=${platform#*/}

	GOOS=$goos GOARCH=$goarch CGO_ENABLED=0 \
		go build -trimpath -o "$work/build/$goos-$goarch/" ./cmd/...

	for program in "$work/build/$goos-$goarch"/*
	do
		built=$(go version -m "$program" | awk '$1 == "mod" { print $3 }')
		if test -z "$built"
		then
			echo "no version in $(basename "$program") for $platform"
			exit 1
		fi
		if test -n "$tag" && test "$built" != "$tag"
		then
			echo "$(basename "$program") for $platform is $built, not $tag"
			exit 1
		fi
		if test -n "$version" && test "$built" != "$version"
		then
			echo "$(basename "$program") for $platform is $built, not $version"
			exit 1
		fi
		version=$built
	done
done
version=${version#v}

# Files in the archives carry the time of the commit, not of the build.
commitTime=$(git log -1 --format=%cI)

mkdir -p "$outputDir"
outputDir=$(cd "$outputDir" && pwd)

for platform in $platforms
do
	goos=${platform%/*}
	goarch=${platform#*/}
	name=willow-$version-$goos-$goarch

	# With modes that do not depend on the umask of whoever builds.
	install -d -m 755 "$work/archive" "$work/archive/$name"
	install -m 755 "$work/build/$goos-$goarch"/* "$work/archive/$name/"
	install -m 644 COPYING README.md "$work/archive/$name/"
	find "$work/archive/$name" -exec touch -d "$commitTime" {} +

	if test "$goos" = windows
	then
		rm -f "$outputDir/$name.zip"
		(
			cd "$work/archive" &&
			find "$name" -type f | LC_ALL=C sort |
			TZ=UTC zip -q -X "$outputDir/$name.zip" -@
		)
	else
		tar -C "$work/archive" --sort=name --owner=0 --group=0 \
			--numeric-owner -cf - "$name" |
		gzip -n >"$outputDir/$name.tar.gz"
	fi
done

(
	cd "$outputDir" &&
	sha256sum "willow-$version"-*.tar.gz "willow-$version"-*.zip >SHA256SUMS
)

echo "Willow $version:"
cat "$outputDir/SHA256SUMS"
