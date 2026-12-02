#!/bin/sh
# Tests for docker-rc-needed.sh in a scratch git repo. Run: .github/scripts/docker-rc-needed_test.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
script=$here/docker-rc-needed.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0

repo=$tmp/repo
git init -q "$repo"
cd "$repo"
git config user.email t@example.invalid
git config user.name t
git config commit.gpgsign false
mkdir -p internal/agent/dockerapi internal/agentops internal/deploy internal/agent/proxy docs .github/workflows .github/scripts web/src
echo base >internal/agent/dockerapi/a.go
echo base >internal/agentops/a.go
echo base >internal/deploy/a.go
echo base >internal/agent/proxy/a.go
echo base >docs/a.md
echo base >.github/workflows/ci.yml
echo base >.github/workflows/site.yml
echo base >.github/scripts/docker-rc-needed.sh
echo base >web/src/a.ts
git add -A && git commit -qm base
BASE=$(git rev-parse HEAD)

# check <name> <want> <event> <ref> <base_ref> <path>...: change the paths on a branch from
# BASE, run the script with that event, compare docker_rc.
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
	got=$(sed -n 's/^docker_rc=//p' "$out")
	if [ "$got" = "$want" ]; then
		echo "ok   $name"
	else
		echo "FAIL $name: docker_rc=$got, want $want"
		fails=$((fails + 1))
	fi
}

PR=pull_request
check "docker client on a PR" true $PR refs/pull/1/merge main internal/agent/dockerapi/a.go
check "agent ops on a PR" true $PR refs/pull/1/merge main internal/agentops/a.go
check "the workflow on a PR" true $PR refs/pull/1/merge main .github/workflows/ci.yml
check "this script on a PR" true $PR refs/pull/1/merge main .github/scripts/docker-rc-needed.sh
check "deploy only on a PR" false $PR refs/pull/1/merge main internal/deploy/a.go
check "the agent's proxy is not a Docker path" false $PR refs/pull/1/merge main internal/agent/proxy/a.go
check "docs only on a PR" false $PR refs/pull/1/merge main docs/a.md
check "web only on a PR" false $PR refs/pull/1/merge main web/src/a.ts
check "the site workflow is not the Docker workflow" false $PR refs/pull/1/merge main .github/workflows/site.yml
check "a PR into a release branch, whatever it changes" true $PR refs/pull/2/merge release/0.3 docs/a.md
check "a branch named like a release is not one" false $PR refs/pull/2/merge notrelease/x docs/a.md
check "push to main, deploy only" false push refs/heads/main "" internal/deploy/a.go
check "push to main, docker client (the PR ran it)" false push refs/heads/main "" internal/agent/dockerapi/a.go
check "push to a release branch" true push refs/heads/release/0.3 "" docs/a.md
check "push to a branch that only looks like one" false push refs/heads/releases/x "" docs/a.md
check "nightly schedule" true schedule refs/heads/main "" docs/a.md
check "manual dispatch" true workflow_dispatch refs/heads/main "" docs/a.md
# A pull request whose head ref is named release/x is not a push to one.
check "PR from a branch named release/x" false $PR refs/heads/release/x main docs/a.md

# Unknown base: run it.
out=$tmp/out
: >"$out"
GITHUB_OUTPUT=$out EVENT=$PR BASE=0000000000000000000000000000000000000000 SHA=$(git rev-parse HEAD) sh "$script"
if grep -qx 'docker_rc=true' "$out"; then
	echo "ok   unknown base"
else
	echo "FAIL unknown base"
	fails=$((fails + 1))
fi

[ "$fails" -eq 0 ] || { echo "$fails failed"; exit 1; }
echo "all passed"
