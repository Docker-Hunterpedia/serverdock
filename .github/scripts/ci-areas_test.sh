#!/bin/sh
# Tests for ci-areas.sh and tested-base.sh in a scratch git repo. Run: .github/scripts/ci-areas_test.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0
bad() {
	echo "FAIL $*"
	fails=$((fails + 1))
}

git init -q "$tmp/repo"
cd "$tmp/repo"
git config user.email t@example.invalid
git config user.name t
git config commit.gpgsign false
echo base >a.md
git add -A && git commit -qm base
BASE=$(git rev-parse HEAD)

# check <want: parts|packages|db|adopt|moves|layouts> <event> <path>...
check() {
	want=$1 event=$2
	shift 2
	git checkout -q "$BASE"
	for p in "$@"; do
		mkdir -p "$(dirname "$p")"
		echo "$TEXT" >>"$p"
	done
	git add -A && git commit -qm x --allow-empty
	: >"$tmp/out"
	GITHUB_OUTPUT=$tmp/out EVENT=$event BASE=${B:-$BASE} SHA=$(git rev-parse HEAD) sh "$here/ci-areas.sh"
	got=$(sed -nE 's/^(parts|packages|db|adopt|moves|layouts)=//p' "$tmp/out" | paste -sd'|' -)
	[ "$got" = "$want" ] && echo "ok   $event $*" || bad "$event $*: $got, want $want"
}
ALL='["kill","remote"]|true|true|true|true|all'
CODE='["kill","remote"]|true|true|true|true|two'
NOTHING='[]|false|false|false|false|two'
PR=pull_request TEXT=x
check "$CODE" $PR internal/deploy/a.go
check "$CODE" $PR internal/store/migrations/9.sql
check "$CODE" $PR internal/newpackage/a.go
check "$CODE" $PR Makefile
check "$ALL" $PR go.sum
check "$ALL" $PR .github/workflows/ci.yml
check "$ALL" $PR .github/scripts/pass-check.sh
check "$NOTHING" $PR internal/changes/a.go internal/mcp/b.go docs/a.md site/x.css
check '["remote"]|true|false|true|false|two' $PR internal/alerts/a.go
check '[]|true|false|false|false|two' $PR internal/notify/a.go
check '[]|false|false|false|false|all' $PR web/src/a.ts
check "$NOTHING" $PR web/README.md .github/workflows/site.yml
# The preview from a Compose file runs in the part remote; a package no list names counts everywhere.
check '["remote"]|true|false|true|false|two' $PR internal/compose/a.go
check '["remote"]|true|true|false|false|two' $PR internal/previews/a.go
check "$CODE" $PR internal/internalca/a.go
check '["kill"]|true|false|false|false|two' $PR internal/uploads/a.go
check '["remote"]|true|false|false|true|two' $PR internal/hub/a.go
check "$NOTHING" $PR .github/scripts/ci-areas_test.sh .github/scripts/templates-check.py
check "$NOTHING" $PR cmd/serverdock/a_test.go internal/deploy/a_test.go
TEXT='//go:build integration'
check '["kill","remote"]|false|true|true|true|two' $PR cmd/serverdock/b_integration_test.go
check '[]|true|false|false|false|two' $PR internal/deploy/b_integration_test.go
check '[]|false|true|false|false|two' $PR internal/localops/b_integration_test.go
check "$CODE" $PR internal/deploy/b_integration_test.go internal/deploy/a.go
TEXT=x
# a helper without the tag counts when a Docker test of its folder uses it
printf '//go:build integration\npackage main\nfunc TestIntegrationX() { helperOne() }\n'   >"$tmp/h.txt"
helper() { # want name-of-the-function
	git checkout -q "$BASE" && mkdir -p cmd/serverdock && cp "$tmp/h.txt" cmd/serverdock/x_integration_test.go
	git add -A && git commit -qm tagged && b=$(git rev-parse HEAD)
	printf 'package main\nfunc %s() {}\nfunc TestUnit() {}\n' "$2" >cmd/serverdock/helpers_test.go
	git add -A && git commit -qm helper && : >"$tmp/out"
	GITHUB_OUTPUT=$tmp/out EVENT=$PR BASE=$b SHA=$(git rev-parse HEAD) sh "$here/ci-areas.sh"
	grep -qxF "parts=$1" "$tmp/out" && echo "ok   a test helper $2" || bad "a test helper $2: $(cat "$tmp/out")"
}
helper '["kill","remote"]' helperOne
helper '[]' helperTwo
TEXT='//go:build integration'
check '["kill"]|true|false|false|false|two' $PR internal/deploy/reconciler_integration_test.go
TEXT=x
check "$ALL" push docs/a.md
check "$ALL" schedule docs/a.md
B=0000000000000000000000000000000000000000 check "$ALL" $PR docs/a.md
B=1111111111111111111111111111111111111111 check "$ALL" $PR docs/a.md

# What `packages` leaves out is really not in the import graph of the packages that job runs.
cd "$root"
module=$(sed -n 's/^module //p' go.mod)
dirs=$(awk '/^  integration-packages:/{p=1;next} /^  [a-z]/{p=0} p' .github/workflows/ci.yml | grep -oE '\./internal/[a-z0-9/]+(/\.\.\.)?' | sort -u)
[ -n "$dirs" ] || bad "no packages found in the job integration-packages"
# shellcheck disable=SC2086
go list -deps -test -tags integration,testhooks $dirs | grep -oE "^$module/internal/[a-z0-9]+" | sed 's#.*/##' | sort -u >"$tmp/deps"
for p in $(sh "$here/ci-areas.sh" list PACKAGES); do
	! grep -qx "$p" "$tmp/deps" || bad "ci-areas.sh leaves internal/$p out of integration-packages, whose tests use it"
	[ -d "internal/$p" ] || bad "ci-areas.sh names internal/$p, which does not exist"
done

# tested-base.sh: a stubbed gh answers with the runs of $RUNS ("id sha conclusion into", newest
# first) and, for run N, with the passed jobs in the file jobs.N.
cd "$tmp/repo"
git checkout -q "$BASE"
for n in 1 2 3; do git commit -q --allow-empty -m "$n"; eval "C$n=$(git rev-parse HEAD)"; done
git checkout -q "$BASE" && git commit -q --allow-empty -m other && OTHER=$(git rev-parse HEAD)
mkdir "$tmp/bin"
cat >"$tmp/bin/gh" <<'STUB'
#!/bin/sh
[ "${GH_FAILS:-}" = 1 ] && exit 1
case "$*" in
*/jobs*) # api repos/o/r/actions/runs/N/jobs?per_page=100 --jq F
	n=${2#*/runs/}
	cat "$GH_DIR/jobs.${n%%/*}" 2>/dev/null | jq -Rr '{jobs: [{name: ., conclusion: "success"}]} | .jobs[].name' ;;
*)
	printf '%s\n' "$*" >"$GH_DIR/args"
	for a; do filter=$a; done
	printf '%s\n' "$RUNS" | tr '|' '\n' | while read -r id sha c into; do
		[ -z "$id" ] || printf '{"id":%s,"head_sha":"%s","conclusion":"%s","display_title":"into %s: a title into main: x"}\n' "$id" "$sha" "$c" "$into"
	done | jq -s '{workflow_runs: .}' | jq -r "$filter" ;;
esac
STUB
chmod +x "$tmp/bin/gh"
export GH_DIR="$tmp" GITHUB_REPOSITORY=o/r
# base <name> <want> <event> <runs> [HEAD_REF] [name of the value]
base() {
	got=$(PATH=$tmp/bin:$PATH EVENT=$3 RUNS=$4 BASE=$BASE AFTER=$C3 HEAD_REF=${5-topic} BASE_REF=main sh "$here/tested-base.sh" 2>/dev/null | sed -n "s/^${6:-BASE}=//p")
	[ "$got" = "$2" ] && echo "ok   $1" || bad "$1: $got, want $2"
}
base "the newest green commit of the branch" "$C2" $PR "3 $C2 success main|2 $C1 success main"
base "a green commit that is not in this branch is passed over" "$C1" $PR "3 $OTHER success main|2 $C1 success main"
base "a green run of a pull request into another branch is passed over" "$C1" $PR "3 $C2 success feature|2 $C1 success main"
base "the commit under test is not its own base" "$C1" $PR "3 $C3 success main|2 $C1 success main"
base "an unknown commit is passed over" "$C1" $PR "3 1111111111111111111111111111111111111111 success main|2 $C1 success main"
base "a red and a cancelled run are no base" "$C1" $PR "4 $C2 failure main|3 $C2 cancelled main|2 $C1 success main"
base "no green run" "$BASE" $PR ""
base "a push" "$BASE" push "3 $C2 success main"
base "no branch name" "$BASE" $PR "3 $C2 success main" ""
base "a branch name is one argument" "$C2" $PR "3 $C2 success main" 'x; touch pwned $(touch pwned)'
[ ! -e pwned ] || bad "the branch name was run"
grep -qF 'branch=x; touch pwned $(touch pwned)' "$tmp/args" || bad "the branch name did not reach gh as it is"
GH_FAILS=1 base "the runs cannot be read" "$BASE" $PR "3 $C2 success main"
unset GH_FAILS
# A red run proves the suites that passed in it, and only those that passed whole.
printf '%s\n' 'integration (kill)' integration-db integration-db-upgrades 'integration-moves-kill' >"$tmp/jobs.7"
printf 'e2e-ui (%s)\n' 1 2 3 4 5 6 >>"$tmp/jobs.7"
{ cat "$tmp/jobs.7"; echo e2e; } >"$tmp/jobs.8"
RED="7 $C2 failure main|2 $C1 success main"
base "red run: the suite that passed" "$C2" $PR "$RED" topic BASE_KILL
base "red run: its own name only" "$C2" $PR "$RED" topic BASE_DB
base "red run: every shard passed, and e2e" "$C2" $PR "8 $C2 failure main|2 $C1 success main" topic BASE_LAYOUTS
base "red run: every shard passed, too many of them flaky" "$C1" $PR "$RED" topic BASE_LAYOUTS
base "red run: the suite that did not pass" "$C1" $PR "$RED" topic BASE_REMOTE
base "red run: half of a suite" "$C1" $PR "$RED" topic BASE_MOVES
base "red run: the required checks go by the green one" "$C1" $PR "$RED"
base "red run into another branch" "$C1" $PR "7 $C2 failure feature|2 $C1 success main" topic BASE_KILL
# The names it looks for are jobs of ci.yml, and the numbers are right.
wf=$root/.github/workflows/ci.yml
for j in integration integration-packages integration-db integration-adopt integration-moves-kill integration-moves-servers e2e-ui; do grep -qx "  $j:" "$wf" || bad "ci.yml has no job $j"; done
grep -qF 'shard: [1, 2, 3, 4, 5, 6]' "$wf" || bad "tested-base.sh counts six shards of e2e-ui"
grep -q '^run-name: .*into {0}: {1}.*github.base_ref' "$wf" || bad "ci.yml's run-name does not say into which branch"

# Another workflow is asked for its own runs, and says it in its name too.
export WORKFLOW=templates.yml
base "templates.yml: its own green run" "$C2" $PR "3 $C2 success main"
base "templates.yml: no suites" "" $PR "$RED" topic BASE_KILL
grep -qF /workflows/templates.yml/runs "$tmp/args" || bad "templates.yml asked for the runs of another workflow"
unset WORKFLOW
grep -q '^run-name: .*into {0}: {1}.*github.base_ref' "$root/.github/workflows/templates.yml" || bad "templates.yml's run-name does not say into which branch"
# Its job looks at the paths that start it.
paths() { sed -n "$1" "$root/.github/workflows/templates.yml" | sed -E 's/^ *(- )?//; s/["'"'"']//g; s/:\(glob\)//; s/ .$//; s/[*][*]$//' | grep / | sort; }
[ "$(paths '/^    paths:/,/^  schedule:/p')" = "$(paths '/# the paths above/,/; then/p' | sed 's/; then$//')" ] || bad "templates.yml: the paths and the list of the job changes differ"

# A suite's own commit is used for it: the kill suite passed on the commit that changed deploy.
git checkout -q "$BASE" && mkdir -p internal/deploy && echo y >internal/deploy/z.go && git add -A && git commit -qm z && Z=$(git rev-parse HEAD)
echo y >notes.md && git add -A && git commit -qm n
: >"$tmp/out"
GITHUB_OUTPUT=$tmp/out EVENT=$PR BASE=$BASE BASE_KILL=$Z BASE_DB=$Z SHA=$(git rev-parse HEAD) sh "$here/ci-areas.sh"
grep -qx 'parts=\["remote"\]' "$tmp/out" && grep -qx 'db=false' "$tmp/out" && grep -qx 'packages=true' "$tmp/out" || bad "the base of one suite: $(cat "$tmp/out")"

[ "$fails" = 0 ] || exit 1
echo "ci-areas and tested-base: ok"
