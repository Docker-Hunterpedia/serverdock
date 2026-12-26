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
check '[]|true|false|false|false|two' $PR internal/alerts/a.go
check '[]|false|false|false|false|all' $PR web/src/a.ts
check "$NOTHING" $PR web/README.md .github/workflows/site.yml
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

# tested-base.sh: a stubbed gh lists the green commits, newest first.
cd "$tmp/repo"
git checkout -q "$BASE"
for n in 1 2 3; do git commit -q --allow-empty -m "$n"; eval "C$n=$(git rev-parse HEAD)"; done
git checkout -q "$BASE" && git commit -q --allow-empty -m other && OTHER=$(git rev-parse HEAD)
mkdir "$tmp/bin"
cat >"$tmp/bin/gh" <<'STUB'
#!/bin/sh
[ "${GH_FAILS:-}" = 1 ] && exit 1
printf '%s\n' "$*" >"$GH_ARGS"
printf '%s\n' $GREEN
STUB
chmod +x "$tmp/bin/gh"
export GH_ARGS="$tmp/args" GITHUB_REPOSITORY=o/r
base() { # name want event green [HEAD_REF]
	got=$(PATH=$tmp/bin:$PATH EVENT=$3 GREEN=$4 BASE=$BASE AFTER=$C3 HEAD_REF=${5-topic} sh "$here/tested-base.sh" 2>/dev/null)
	[ "$got" = "$2" ] && echo "ok   $1" || bad "$1: $got, want $2"
}
base "the newest green commit of the branch" "$C2" $PR "$C2 $C1"
base "a green commit that is not in this branch is passed over" "$C1" $PR "$OTHER $C1"
base "the commit under test is not its own base" "$C1" $PR "$C3 $C1"
base "an unknown or malformed answer is passed over" "$C1" $PR "1111111111111111111111111111111111111111 HEAD $C1"
base "no green run" "$BASE" $PR ""
base "a push" "$BASE" push "$C2"
base "no branch name" "$BASE" $PR "$C2" ""
base "a branch name is one argument" "$C2" $PR "$C2" 'x; touch pwned $(touch pwned)'
[ ! -e pwned ] || bad "the branch name was run"
grep -qF 'branch=x; touch pwned $(touch pwned)' "$tmp/args" || bad "the branch name did not reach gh as it is"
GH_FAILS=1 base "the runs cannot be read" "$BASE" $PR "$C2"

[ "$fails" = 0 ] || exit 1
echo "ci-areas and tested-base: ok"
