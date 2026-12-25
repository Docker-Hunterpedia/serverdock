#!/bin/sh
# Tests for binary-size.sh. Run: .github/scripts/binary-size_test.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
script=$here/binary-size.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0
printf 'hello' >"$tmp/bin"

if BINARY_SIZE_FAKE_GZIP=25499999 sh "$script" "$tmp/bin" >"$tmp/out" 2>&1; then :; else echo "FAIL: under the ceiling must pass"; fails=$((fails + 1)); fi
grep -q 'gzip9=25499999' "$tmp/out" || { echo "FAIL: the size is printed"; fails=$((fails + 1)); }
if BINARY_SIZE_FAKE_GZIP=25500000 sh "$script" "$tmp/bin" >/dev/null 2>&1; then :; else echo "FAIL: exactly the ceiling must pass"; fails=$((fails + 1)); fi
if BINARY_SIZE_FAKE_GZIP=25500001 sh "$script" "$tmp/bin" >"$tmp/out" 2>&1; then echo "FAIL: over the ceiling must fail"; fails=$((fails + 1)); fi
grep -q 'above the 25500000 byte ceiling' "$tmp/out" || { echo "FAIL: the failure says why"; fails=$((fails + 1)); }
sh "$script" "$tmp/bin" >"$tmp/out" 2>&1 || { echo "FAIL: a real small file passes"; fails=$((fails + 1)); }
grep -q 'raw=5 ' "$tmp/out" || { echo "FAIL: raw size printed"; fails=$((fails + 1)); }
if BINARY_SIZE_FAKE_GZIP=4250000 sh "$script" "$tmp/bin" agent >/dev/null 2>&1; then :; else echo "FAIL: the agent at its ceiling must pass"; fails=$((fails + 1)); fi
if BINARY_SIZE_FAKE_GZIP=4250001 sh "$script" "$tmp/bin" agent >/dev/null 2>&1; then echo "FAIL: the agent over its ceiling must fail"; fails=$((fails + 1)); fi
if sh "$script" "$tmp/bin" agnet >/dev/null 2>&1; then echo "FAIL: an unknown kind must fail"; fails=$((fails + 1)); fi
if sh "$script" >/dev/null 2>&1; then echo "FAIL: no argument must fail"; fails=$((fails + 1)); fi

if [ "$fails" -ne 0 ]; then echo "$fails failure(s)"; exit 1; fi
echo "binary-size: ok"
