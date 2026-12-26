#!/bin/sh
# Tests for docker-rc-needed.sh in a scratch git repo. Run: .github/scripts/docker-rc-needed_test.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
script=$here/docker-rc-needed.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0

# check <name> <want> <event> <ref>: run the script with that event, compare docker_rc.
check() {
	name=$1 want=$2 event=$3 ref=$4
	out=$tmp/out
	: >"$out"
	GITHUB_OUTPUT=$out EVENT=$event REF=$ref sh "$script"
	got=$(sed -n 's/^docker_rc=//p' "$out")
	if [ "$got" = "$want" ]; then
		echo "ok   $name"
	else
		echo "FAIL $name: docker_rc=$got, want $want"
		fails=$((fails + 1))
	fi
}

PR=pull_request
check "a pull request, whatever it changes" false $PR refs/pull/1/merge
check "a PR into a release branch" false $PR refs/pull/2/merge
check "a PR from a branch named release/x" false $PR refs/heads/release/x
check "push to main" false push refs/heads/main
check "push to a release branch" true push refs/heads/release/0.3
check "push to a branch that only looks like one" false push refs/heads/releases/x
check "nightly schedule" true schedule refs/heads/main
check "manual dispatch" true workflow_dispatch refs/heads/main

[ "$fails" -eq 0 ] || { echo "$fails failed"; exit 1; }
echo "all passed"
