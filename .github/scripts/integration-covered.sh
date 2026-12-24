#!/bin/bash
# Every Docker integration test must be run by a job of ci.yml: a package that no job names, or a
# test of cmd/serverdock (whose jobs pick tests by name) that no job's -run matches, fails here.
#
#   integration-covered.sh [WORKFLOW]
set -euo pipefail
wf=${1:-.github/workflows/ci.yml}

# The commands with their continued lines joined; comments do not count.
runs=$(grep -vE '^[[:space:]]*#' "$wf" | sed -e ':a' -e '/\\$/{N;s/\\\n//;ta' -e '}' | grep -E 'tags integration|split-tests\.sh.* integration')
files=$(grep -rlE '^//go:build ([^!]*[^!a-z])?integration\b' --include='*_test.go' cmd internal)
fail=0

for dir in $(xargs -n1 dirname <<<"$files" | sort -u); do
	named=0
	for d in $(grep -oE '\./(cmd|internal)/[A-Za-z0-9_/]+(/\.\.\.)?' <<<"$runs" | sort -u); do
		case "$d" in
		*/...) [[ "./$dir/" != "${d%...}"* ]] || named=1 ;;
		"./$dir") named=1 ;;
		esac
	done
	if [ "$named" = 0 ]; then
		echo "no job runs the integration tests of $dir"
		fail=1
	fi
done

# cmd/serverdock: the -run patterns of its jobs, and the upgrade job's list by name prefix.
patterns=$(grep './cmd/serverdock' <<<"$runs" | grep -oE -- "-run '[^']+'" | sed -E "s/^-run '//; s/'\$//")
prefix=$(grep -vE '^[[:space:]]*#' "$wf" | grep 'cmd/serverdock/\*' | grep -oE "\^func Test[A-Za-z]+" | sed 's/^^func /^/' || true)
for name in $(grep '^cmd/serverdock/' <<<"$files" | xargs sed -nE 's/^func (Test[A-Za-z0-9_]+)\(.*/\1/p' | sort -u); do
	[ "$name" != TestMain ] || continue
	if ! grep -qE -f <(printf '%s\n' "$patterns" "$prefix" | sed '/^$/d') <<<"$name"; then
		echo "no job runs $name of cmd/serverdock"
		fail=1
	fi
done
exit "$fail"
