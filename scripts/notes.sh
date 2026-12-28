#!/bin/sh
# Prints the part of CHANGELOG.md about one version, such as v0.1.0, for the notes of its
# release. It fails if that part is missing or has no date, so that none goes out like that.
set -eu
cd "$(dirname "$0")/.."
version=${1:?say which version, such as v0.1.0}
awk -v version="${version#v}" '
	/^## / {
		inside = ($2 == version)
		if (inside && $0 ~ / - [0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]$/) dated = 1
		next
	}
	inside { print }
	END { exit !dated }
' CHANGELOG.md || {
	echo "CHANGELOG.md needs a line \"## ${version#v} - <year>-<month>-<day>\", with the date of the release" >&2
	exit 1
}
