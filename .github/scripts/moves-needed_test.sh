#!/bin/sh
# Tests for moves-needed.sh in a scratch git repo. Run: .github/scripts/moves-needed_test.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
script=$here/moves-needed.sh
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

# run <want> <name> <event> <ref> <base_ref> <base> <sha>
run() {
	out=$tmp/out
	: >"$out"
	GITHUB_OUTPUT=$out EVENT=$3 REF=$4 BASE_REF=$5 BASE=$6 SHA=$7 sh "$script"
	got=$(sed -n 's/^moves=//p' "$out")
	if [ "$got" = "$1" ]; then
		echo "ok   $2"
	else
		echo "FAIL $2: moves=$got, want $1"
		fails=$((fails + 1))
	fi
}

# check <name> <want> <event> <ref> <base_ref> <path>...: change the paths from BASE.
check() {
	name=$1 want=$2 event=$3 ref=$4 base_ref=$5
	shift 5
	git checkout -q "$BASE"
	for p in "$@"; do
		mkdir -p "$(dirname "$p")"
		echo "$name" >>"$p"
	done
	git add -A && git commit -qm "$name" --allow-empty
	run "$want" "$name" "$event" "$ref" "$base_ref" "$BASE" "$(git rev-parse HEAD)"
}

PR=pull_request
for p in cmd/serverdock/a.go go.mod go.sum internal/actions/a.go internal/api/a.go internal/auth/a.go internal/deploy/a.go \
	internal/jobs/a.go internal/servers/a.go internal/hub/a.go internal/pki/a.go internal/agent/a.go internal/agent/dockerapi/a.go \
	internal/agentcmd/a.go internal/agentops/a.go internal/agentupgrade/a.go internal/localops/a.go internal/policy/a.go \
	internal/netpolicy/a.go internal/proxyspec/a.go internal/domains/a.go internal/domainstore/a.go internal/statebackup/a.go \
	internal/store/a.go internal/store/migrations/0099.sql internal/testbin/a.go internal/testpebble/a.go \
	.github/workflows/ci.yml .github/scripts/moves-needed.sh .github/scripts/moves-needed_test.sh .github/scripts/pass-check.sh; do
	check "$p on a PR" true $PR refs/pull/1/merge main "$p"
done
for p in docs/a.md web/src/a.ts internal/mcp/a.go internal/templates/a.go .github/workflows/site.yml; do
	check "$p only on a PR" false $PR refs/pull/1/merge main "$p"
done
check "a docs change beside a deploy change" true $PR refs/pull/1/merge main docs/a.md internal/deploy/a.go
check "a PR into a release branch, whatever it changes" true $PR refs/pull/2/merge release/0.3 docs/a.md
check "a branch named like a release is not one" false $PR refs/pull/2/merge notrelease/x docs/a.md
check "push to main (the PR ran them)" false push refs/heads/main "" internal/deploy/a.go
check "push to a release branch" true push refs/heads/release/0.3 "" docs/a.md
check "nightly schedule" true schedule refs/heads/main "" docs/a.md
check "manual dispatch" true workflow_dispatch refs/heads/main "" docs/a.md
check "PR from a branch named release/x" false $PR refs/heads/release/x main docs/a.md

head=$(git rev-parse HEAD)
run true "unknown base" $PR refs/pull/1/merge main 0000000000000000000000000000000000000000 "$head"
run true "no base" $PR refs/pull/1/merge main "" "$head"
run true "a git error" $PR refs/pull/1/merge main "$BASE" 1111111111111111111111111111111111111111

[ "$fails" -eq 0 ] || { echo "$fails failed"; exit 1; }
echo "all passed"
