#!/bin/sh
# Tests for ci-scope.sh in a scratch git repo. Run: .github/scripts/ci-scope_test.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
script=$here/ci-scope.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0

repo=$tmp/repo
git init -q "$repo"
cd "$repo"
git config user.email t@example.invalid
git config user.name t
git config commit.gpgsign false
mkdir -p docs/api cmd web/src site .github/workflows
echo base >docs/a.md
echo base >docs/security.md
echo base >docs/security-unattended.md
echo base >docs/compose-support.md
echo '{}' >docs/api/openapi.json
echo 'package main' >cmd/main.go
echo base >web/src/a.ts
echo base >site/a.astro
git add -A && git commit -qm base
BASE=$(git rev-parse HEAD)

# check <name> <expected go> <expected web> <path>...: change the paths on a
# branch from BASE, run the script, compare.
check() {
	name=$1 want_go=$2 want_web=$3
	shift 3
	git checkout -q "$BASE"
	for p in "$@"; do
		mkdir -p "$(dirname "$p")"
		echo "$name" >>"$p"
	done
	git add -A && git commit -qm "$name"
	out=$tmp/out
	: >"$out"
	GITHUB_OUTPUT=$out BASE=$BASE SHA=$(git rev-parse HEAD) sh "$script"
	got_go=$(sed -n 's/^go=//p' "$out")
	got_web=$(sed -n 's/^web=//p' "$out")
	if [ "$got_go" = "$want_go" ] && [ "$got_web" = "$want_web" ]; then
		echo "ok   $name"
	else
		echo "FAIL $name: go=$got_go web=$got_web, want go=$want_go web=$want_web"
		fails=$((fails + 1))
	fi
}

check "docs only" false false docs/a.md
check "root markdown" false false README.md
check "site only" false false site/a.astro
check "site and docs" false false site/b.css docs/plans/x.md
check "CODEOWNERS" false false .github/CODEOWNERS
check "web only" false true web/src/a.ts
check "web markdown" false false web/README.md
check "openapi" true true docs/api/openapi.json
check "security doc read by Go tests" true true docs/security.md
check "unattended list read by Go tests" true true docs/security-unattended.md
check "Compose support table read by Go tests" true true docs/compose-support.md
check "go file" true true cmd/main.go
check "go file under site" true true site/x.go
check "go file under docs" true true docs/x.go
check "go.mod" true true go.mod
check "ci workflow" true true .github/workflows/ci.yml
check "site workflow" true true .github/workflows/site.yml
check "ci script" true true .github/scripts/x.sh
check "bench file" true true bench/run.sh
check "sitex is not site" true true sitex/a
check "web/site is web" false true web/site/a
check "web plus docs" false true web/src/a.ts docs/a.md
check "web/dist is embedded by Go" true true web/dist/index.html
check "node version is read by the image test" true true web/.nvmrc
check "web package.json is read by the image test" true true web/package.json
check "web vite config is read by the image test" true true web/vite.config.ts
check "committed screenshots" false false site/public/screens/x.webp
check "screenshot script" false false site/scripts/screens-local.mjs
check "other site script" false false site/scripts/gates.mjs
check "docsx is not docs" true true docsx/a
check "PR template" false false .github/pull_request_template.md

# Unknown base: run everything.
out=$tmp/out
: >"$out"
GITHUB_OUTPUT=$out BASE=0000000000000000000000000000000000000000 SHA=$(git rev-parse HEAD) sh "$script"
if grep -qx 'go=true' "$out" && grep -qx 'web=true' "$out"; then
	echo "ok   unknown base"
else
	echo "FAIL unknown base"
	fails=$((fails + 1))
fi

[ "$fails" -eq 0 ] || { echo "$fails failed"; exit 1; }
echo "all passed"
