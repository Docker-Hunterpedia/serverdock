#!/bin/bash
# A `go test -v` run counts only if each named test printed its "--- PASS" line and nothing was skipped or
# failed anywhere, subtests too (plan 0046 E6). A missing prerequisite must fail the run, never skip it.
#
#   pass-check.sh <go test -v log> <test name>...
set -euo pipefail

if [ "$#" -lt 2 ]; then
	echo "usage: pass-check.sh LOG TEST..." >&2
	exit 2
fi
log=$1
shift

fail=0
for name in "$@"; do
	if ! grep -q -- "^--- PASS: $name " "$log"; then
		echo "no '--- PASS: $name' line: the test did not pass (or did not run)" >&2
		fail=1
	fi
done
if grep -E -- '^[[:space:]]*--- (SKIP|FAIL)' "$log" >&2; then
	echo "a test was skipped or failed (the lines above)" >&2
	fail=1
fi

# The PASS lines go to the job summary.
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
	{
		echo '```'
		grep -E -- '^--- PASS: TestIntegration' "$log" || true
		echo '```'
	} >>"$GITHUB_STEP_SUMMARY"
fi
exit "$fail"
