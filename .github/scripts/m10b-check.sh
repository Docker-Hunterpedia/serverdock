#!/bin/bash
# The check for the M10b remote integration tests (plan 0036 D10): a run counts only if each named test
# printed its "--- PASS" line, nothing was skipped or failed anywhere (subtests too), and the kill matrix
# printed exactly the row count the job expects. A missing prerequisite must fail the run, never skip it.
#
#   m10b-check.sh <go test -v log> <matrix rows> <test name>...
set -euo pipefail

if [ "$#" -lt 3 ]; then
	echo "usage: m10b-check.sh LOG ROWS TEST..." >&2
	exit 2
fi
log=$1
rows=$2
shift 2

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
if ! grep -q -x -- "M10B MATRIX rows=$rows passed=$rows" "$log"; then
	echo "no exact 'M10B MATRIX rows=$rows passed=$rows' line" >&2
	fail=1
fi
got=$(grep -c -E -- '^    --- PASS: TestIntegrationAgentKillNineMatrix/[^/ ]+ ' "$log" || true)
if [ "$got" != "$rows" ]; then
	echo "$got matrix row PASS lines, want $rows" >&2
	fail=1
fi

# The PASS lines and every M10B line go to the job summary.
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
	{
		echo '```'
		grep -E -- '^--- PASS: TestIntegration|^M10B ' "$log" || true
		echo '```'
	} >>"$GITHUB_STEP_SUMMARY"
fi
exit "$fail"
