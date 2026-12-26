#!/bin/sh
# Checks a release binary's gzip -9 size against its ceiling (ADR 0029, plan 0031 step 1).
# Usage: binary-size.sh <file> [agent]: "agent" is the slim agent's own ceiling. Prints "raw=<n> gzip9=<n> ceiling=<n>"; exits 1 above the ceiling.
# BINARY_SIZE_FAKE_GZIP (a byte count) replaces the measurement, for the script's own test.
set -eu
f=${1:?usage: binary-size.sh <file> [agent]}
case "${2:-}" in
	"") CEILING=26500000 ;;
	agent) CEILING=4450000 ;;
	*) echo "usage: binary-size.sh <file> [agent]" >&2; exit 2 ;;
esac
raw=$(wc -c <"$f" | tr -d ' ')
if [ -n "${BINARY_SIZE_FAKE_GZIP:-}" ]; then
	gz=$BINARY_SIZE_FAKE_GZIP
else
	gz=$(gzip -9 -c "$f" | wc -c | tr -d ' ')
fi
echo "raw=$raw gzip9=$gz ceiling=$CEILING"
if [ "$gz" -gt "$CEILING" ]; then
	echo "binary-size: $gz bytes gzip -9 is above the $CEILING byte ceiling (ADR 0039, 0042); raise it only with an ADR and a written reason" >&2
	exit 1
fi
