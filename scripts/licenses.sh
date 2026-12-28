#!/bin/sh
# Writes THIRD_PARTY_LICENSES.txt: the licences of all the code that ends up in the released
# programs. With --check it changes nothing, and fails if the file is not up to date.
#
# The file is in the repository, and not only made at release time, so that a change of
# dependencies shows its licences in the pull request, where a person can read them.
set -eu
cd "$(dirname "$0")/.."
file=THIRD_PARTY_LICENSES.txt
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
tab=$(printf '\t')

# No step below is a pipe: sh only sees whether the last program of a pipe has failed.

# Only what is compiled, on any system we release for: go.mod also names what is never used.
for platform in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64; do
	GOOS=${platform%/*} GOARCH=${platform#*/} CGO_ENABLED=0 go list -deps -f \
		'{{with .Module}}{{if not .Main}}{{.Path}}	{{.Version}}	{{.Dir}}	{{$.Dir}}{{end}}{{end}}' \
		./cmd/hermod >>"$work/list"
done
grep . "$work/list" >"$work/lines"
LC_ALL=C sort -u "$work/lines" >"$work/packages"
cut -f 1-3 "$work/packages" >"$work/columns"
LC_ALL=C sort -u "$work/columns" >"$work/modules"
goroot=$(go env GOROOT)

# licences_in <folder> adds the licence files of a folder to $work/files.
licences_in() {
	find "$1" -maxdepth 1 -type f \( -iname 'licen[cs]e*' -o -iname 'copying*' \
		-o -iname 'notice*' -o -iname 'copyright*' \) ! -iname '*.go' >"$work/found"
	LC_ALL=C sort "$work/found" >>"$work/files"
}

# show <title> <licence file>
show() {
	printf '\n================================================================\n%s\n' "$1"
	printf '================================================================\n\n'
	cat "$2"
	echo
}

{
	echo "Hermod contains code from the projects below. These are their licences."
	echo "Made by scripts/licenses.sh: do not edit it by hand."
	show "Go, its runtime and standard library: LICENSE" "$goroot/LICENSE"
	while IFS=$tab read -r path version dir; do
		: >"$work/files"
		licences_in "$dir"
		if [ ! -s "$work/files" ]; then
			echo "$path $version has no licence file: find out its licence before using it" >&2
			exit 1
		fi
		# A folder inside a module can have a licence of its own.
		awk -F "$tab" -v path="$path" '$1 == path { print $4 }' "$work/packages" >"$work/used"
		: >"$work/parents"
		while read -r package; do
			while [ "$package" != "$dir" ]; do
				echo "$package" >>"$work/parents"
				package=$(dirname "$package")
			done
		done <"$work/used"
		LC_ALL=C sort -u "$work/parents" >"$work/folders"
		while read -r folder; do
			licences_in "$folder"
		done <"$work/folders"
		while read -r licence; do
			show "$path $version: ${licence#"$dir"/}" "$licence"
		done <"$work/files"

		# Notices that a module leaves out of its licence files, collected by hand for one
		# version. Another version may need others, so it has to be looked at again.
		for notices in "scripts/notices/$path@"*; do
			[ -e "$notices" ] || continue
			if [ "$notices" != "scripts/notices/$path@$version.txt" ]; then
				echo "$notices is not for $version: see docs/releasing.md, \"Notices collected by hand\"" >&2
				exit 1
			fi
			show "$path $version: notices that it leaves out" "$notices"
		done
	done <"$work/modules"
} >"$work/new"

if [ "${1:-}" != --check ]; then
	cp "$work/new" "$file"
elif ! diff -u "$file" "$work/new" >"$work/diff" 2>&1; then
	head -n 100 "$work/diff"
	echo "$file is not up to date. Run: sh scripts/licenses.sh" >&2
	echo "Then read what changed: each licence must be compatible with Apache-2.0" >&2
	exit 1
fi
