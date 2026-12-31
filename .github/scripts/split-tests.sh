#!/bin/bash
# Run the tests of one large package in parts at the same time, each a process of its own: under
# -race, or without it with --no-race.
#
#   split-tests.sh [--no-race] PACKAGE_DIR PARTS [TAG]
#
# The tests of files built only with TAG (the ones with a real Docker) share a daemon and its
# ports, and some measure dropped connections under load: they run first, alone, one after
# another. Every other test goes round the parts. PARTS 0 runs the tests with TAG only, for a job
# beside one that runs the others. A test that is listed and printed no result fails the run, so
# none is lost.
set -euo pipefail

race=-race
if [ "${1:-}" = --no-race ]; then
	race=
	shift
fi
if [ "$#" -lt 2 ]; then
	echo "usage: split-tests.sh [--no-race] PACKAGE_DIR PARTS [TAG]" >&2
	exit 2
fi
dir=$1 parts=$2 tag=${3:-}
work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/split-tests.XXXXXX")
trap 'rm -rf "$work"' EXIT

go test ${race:+"$race"} ${tag:+-tags "$tag"} -c -o "$work/tests" "$dir"
cd "$dir"
"$work/tests" -test.list . | grep -E '^(Test|Fuzz|Example)' >"$work/all"

: >"$work/tagged"
if [ -n "$tag" ]; then
	files=$(grep -lE "^//go:build ([^!]*[^!a-z])?$tag\b" ./*_test.go || true)
	# shellcheck disable=SC2086 # a list of file names of this repository, none with a space
	[ -z "$files" ] || sed -nE 's/^func ((Test|Fuzz|Example)[A-Za-z0-9_]*)\(.*/\1/p' $files | sort -u >"$work/tagged"
fi
if [ "$parts" = 0 ] && [ ! -s "$work/tagged" ]; then
	echo "no test with the tag '$tag' in $dir" >&2
	exit 1
fi
first="" # the part that runs alone
if [ -s "$work/tagged" ]; then
	first=$work/list0
	grep -Fxf "$work/tagged" "$work/all" >"$first"
	[ "$parts" = 0 ] || grep -vFxf "$work/tagged" "$work/all" | awk -v n="$parts" -v w="$work" '{print > (w "/list" (NR % n + 1))}'
else
	awk -v n="$parts" -v w="$work" '{print > (w "/list" (NR % n))}' "$work/all"
fi

# The tagged part alone is one long list on a real Docker.
limit=20m
[ "$parts" != 0 ] || limit=35m

part() {
	local code=0
	"$work/tests" -test.v -test.timeout "$limit" -test.run "^($(paste -sd'|' "$1"))\$" >"$1.log" 2>&1 || code=$?
	echo "$code" >"$1.code"
}
[ -z "$first" ] || part "$first"
for list in "$work"/list*[0-9]; do
	[ "$list" = "$first" ] || part "$list" &
done
wait

fail=0
for list in "$work"/list*[0-9]; do
	{ grep -oE -- '--- (PASS|FAIL|SKIP): [A-Za-z0-9_]+ \(' "$list.log" || true; } | awk '{print $3}' | sort -u >"$list.done"
	missing=$(sort "$list" | comm -23 - "$list.done")
	code=$(cat "$list.code")
	echo "== part ${list##*list}: $(wc -l <"$list.done") of $(wc -l <"$list") tests, $(grep -c '^--- SKIP' "$list.log" || true) skipped, exit $code"
	if [ "$code" != 0 ]; then
		fail=1
		cat "$list.log"
	fi
	if [ -n "$missing" ]; then
		fail=1
		echo "no result for these tests:" $missing
	fi
done
exit "$fail"
