#!/bin/sh
# Tests for upgrades-needed.sh in a scratch git repo. Run: .github/scripts/upgrades-needed_test.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
script=$here/upgrades-needed.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0

repo=$tmp/repo
git init -q "$repo"
cd "$repo"
git config user.email t@example.invalid
git config user.name t
git config commit.gpgsign false
mkdir -p docs
echo base >docs/a.md
git add -A && git commit -qm base
BASE=$(git rev-parse HEAD)

# check <name> <want> <event> <ref> <base_ref> <path>...: change the paths on a branch from
# BASE, run the script with that event, compare upgrades.
check() {
	name=$1 want=$2 event=$3 ref=$4 base_ref=$5
	shift 5
	git checkout -q "$BASE"
	for p in "$@"; do
		mkdir -p "$(dirname "$p")"
		echo "$name" >>"$p"
	done
	git add -A && git commit -qm "$name" --allow-empty
	out=$tmp/out
	: >"$out"
	GITHUB_OUTPUT=$out EVENT=$event REF=$ref BASE_REF=$base_ref BASE=$BASE SHA=$(git rev-parse HEAD) sh "$script"
	got=$(sed -n 's/^upgrades=//p' "$out")
	if [ "$got" = "$want" ]; then
		echo "ok   $name"
	else
		echo "FAIL $name: upgrades=$got, want $want"
		fails=$((fails + 1))
	fi
}

PR=pull_request
for p in internal/databases/a.go internal/backup/a.go internal/localops/a.go internal/volumes/a.go internal/statebackup/a.go \
	internal/deploy/a.go internal/agentops/a.go internal/agent/dockerapi/a.go internal/policy/a.go \
	cmd/serverdock/dbupgrade_x_integration_test.go cmd/serverdock/wire_databases.go \
	.github/workflows/ci.yml .github/scripts/upgrades-needed.sh .github/scripts/upgrades-needed_test.sh; do
	check "$p on a PR" true $PR refs/pull/1/merge main "$p"
done
for p in internal/api/a.go cmd/serverdock/server.go docs/a.md web/src/a.ts .github/workflows/site.yml; do
	check "$p on a PR" false $PR refs/pull/1/merge main "$p"
done
check "a PR into a release branch, whatever it changes" true $PR refs/pull/2/merge release/0.3 docs/a.md
check "push to main (the PR ran it)" false push refs/heads/main "" internal/deploy/a.go
check "push to a release branch" true push refs/heads/release/0.3 "" docs/a.md
check "nightly schedule" true schedule refs/heads/main "" docs/a.md
check "manual dispatch" true workflow_dispatch refs/heads/main "" docs/a.md

# Unknown base: run it.
out=$tmp/out
: >"$out"
GITHUB_OUTPUT=$out EVENT=$PR BASE=0000000000000000000000000000000000000000 SHA=$(git rev-parse HEAD) sh "$script"
if grep -qx 'upgrades=true' "$out"; then
	echo "ok   unknown base"
else
	echo "FAIL unknown base"
	fails=$((fails + 1))
fi

[ "$fails" -eq 0 ] || { echo "$fails failed"; exit 1; }
echo "all passed"
