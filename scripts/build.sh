#!/bin/sh
# Builds what a release offers, in dist: one archive for each system, and SHA256SUMS.
# With a version, such as v0.1.0, it fails unless every program says it is exactly that one.
set -eu
cd "$(dirname "$0")/.."
want=${1:-}
rm -rf dist
mkdir dist

for platform in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64; do
	name=hermod-${platform%/*}-${platform#*/}
	mkdir -p "dist/$name/examples"
	# -trimpath: without it, the program contains the folders of the computer that builds it.
	GOOS=${platform%/*} GOARCH=${platform#*/} CGO_ENABLED=0 \
		go build -trimpath -o "dist/$name/hermod" ./cmd/hermod
	# Go takes the version from the git tag. Uncommitted changes add "+dirty" to it.
	go version -m "dist/$name/hermod" >dist/info
	got=$(awk '$1 == "mod" { print $3 }' dist/info)
	if [ -n "$want" ] && [ "$got" != "$want" ]; then
		echo "$name says it is version $got, not $want: is the tag on this commit, and nothing changed?" >&2
		exit 1
	fi
	cp LICENSE THIRD_PARTY_LICENSES.txt "dist/$name/"
	cp examples/github-issue.json "dist/$name/examples/"
	# COPYFILE_DISABLE: on macOS, tar would add files with the attributes of each one.
	COPYFILE_DISABLE=1 tar --owner=0 --group=0 -czf "dist/$name.tar.gz" -C dist "$name"
	echo "$name $got"
done
rm dist/info
cd dist
shasum -a 256 hermod-*.tar.gz >sums
for name in hermod-darwin-arm64 hermod-darwin-amd64 hermod-linux-arm64 hermod-linux-amd64; do
	grep -qE "^[0-9a-f]{64}  $name\.tar\.gz$" sums || {
		echo "there is no sum for $name.tar.gz" >&2
		exit 1
	}
done
shasum -a 256 -c sums
mv sums SHA256SUMS # only now, so that a list with this name is always whole
