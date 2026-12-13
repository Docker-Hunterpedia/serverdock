#!/bin/sh
# Checks the release binary's gzip -9 size against the ceiling (ADR 0029, plan 0031 step 1).
# Usage: binary-size.sh <file>. Prints "raw=<n> gzip9=<n> ceiling=<n>"; exits 1 above the ceiling.
# BINARY_SIZE_FAKE_GZIP (a byte count) replaces the measurement, for the script's own test.
set -eu
CEILING=23000000
f=${1:?usage: binary-size.sh <file>}
raw=$(wc -c <"$f" | tr -d ' ')
if [ -n "${BINARY_SIZE_FAKE_GZIP:-}" ]; then
	gz=$BINARY_SIZE_FAKE_GZIP
else
	gz=$(gzip -9 -c "$f" | wc -c | tr -d ' ')
fi
echo "raw=$raw gzip9=$gz ceiling=$CEILING"
if [ "$gz" -gt "$CEILING" ]; then
	echo "binary-size: $gz bytes gzip -9 is above the $CEILING byte ceiling (ADR 0029); raise it only with an ADR and a written reason" >&2
	exit 1
fi
