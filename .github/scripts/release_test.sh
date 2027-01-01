#!/usr/bin/env bash
# Tests for build/release.sh (make release). Run: .github/scripts/release_test.sh
# Everything happens in a temporary directory: real git repositories and a real openssl key; gh, docker,
# make, go, gpg and sesign are stubs, so nothing is built, signed, tagged or published for real.
# The script runs under the same bash as this file, so `/bin/bash .github/scripts/release_test.sh` tests
# macOS's bash 3.2.
# shellcheck disable=SC2016 # the stubs are written as they are, without expansion here
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
script=$here/../../build/release.sh
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
fails=0
fail() {
	echo "FAIL [$name]: $1" >&2
	if [ -f "$W/out" ]; then tail -n 15 "$W/out" | sed 's/^/    /' >&2; fi
	fails=$((fails + 1))
}

unset XDG_CONFIG_HOME GIT_DIR GIT_WORK_TREE GPG_TTY
export GIT_CONFIG_NOSYSTEM=1
# A maintainer's own git settings (ssh signing, push negotiation) must not change the result.
export GIT_CONFIG_GLOBAL=/dev/null
REAL_PATH=$PATH
FPR=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA

openssl ecparam -name prime256v1 -genkey -noout -out "$root/key.pem" 2>/dev/null
openssl ec -in "$root/key.pem" -pubout -out "$root/pub.pem" 2>/dev/null

# ---- the stubs ----

stubs=$root/stubs
mkdir -p "$stubs"
stub() {
	cat >"$stubs/$1"
	chmod +x "$stubs/$1"
}

# What the build writes: the same bytes every time, for the "CI draft" and the "rebuild" alike.
stub artifacts <<'EOF'
#!/usr/bin/env bash
set -eu
d=$1 v=$2
mkdir -p "$d"
for f in serverdock-linux-amd64 serverdock-linux-arm64 serverdock-agent-linux-amd64 serverdock-agent-linux-arm64 install.sh docker.asc; do
	echo "$f $v" >"$d/$f"
done
line() { echo "file $1 linux x 1 $(openssl dgst -sha256 -r "$d/$1" | awk '{ print $1 }')"; }
{ echo "serverdock-release-manifest 1"; echo "version $v"; echo "floor 0.0.0"; line serverdock-linux-amd64; line serverdock-linux-arm64; line install.sh; line docker.asc; } >"$d/serverdock-release.txt"
{ echo "serverdock-agent-release-manifest 1"; echo "version $v"; echo "floor 0.0.0"; line serverdock-agent-linux-amd64; line serverdock-agent-linux-arm64; } >"$d/serverdock-agent-release.txt"
EOF

stub make <<'EOF'
#!/usr/bin/env bash
set -eu
[ "$1" = -C ] || exit 2
dir=$2 target=$3 v=${4#VERSION=}
echo "make $target" >>"$W/calls"
case $target in
release-build)
	artifacts "$dir/dist" "$v"
	mkdir "$dir/dist/pending"
	mv "$dir/dist/serverdock-release.txt" "$dir/dist/serverdock-agent-release.txt" "$dir/dist/pending/"
	;;
release-manifest)
	# The Makefile's order: the news file, then the manifests.
	if [ -f "$W/news-fails" ]; then
		rm "$W/news-fails"
		exit 1
	fi
	if [ -f "$W/news" ]; then cp "$W/news" "$dir/dist/serverdock-news.txt"; fi
	mv "$dir/dist/pending/"* "$dir/dist/"
	;;
release-verify) [ ! -f "$W/verify-fails" ] ;;
*) exit 2 ;;
esac
EOF

stub docker <<'EOF'
#!/bin/sh
exit 0
EOF

# reltool: the notes of the release are the whole (one section) CHANGELOG.
stub go <<'EOF'
#!/usr/bin/env bash
prev="" in="" out=""
case " $* " in
*" news "*)
	# The news file, made from the file "news" of the test; "news-unfit": the text does not fit.
	if [ -f "$W/news-unfit" ]; then echo "reltool: does not fit" >&2; exit 1; fi
	for a in "$@"; do
		[ "$prev" != --out ] || { [ ! -f "$W/news" ] || cp "$W/news" "$a"; }
		prev=$a
	done
	exit 0
	;;
esac
for a in "$@"; do
	case $prev in
	--changelog) in=$a ;;
	--out) out=$a ;;
	esac
	prev=$a
done
if [ -n "$out" ]; then cp "$in" "$out"; fi
EOF

stub sesign <<'EOF'
#!/usr/bin/env bash
set -eu
echo "sesign $(basename "$5")" >>"$W/calls"
openssl dgst -sha256 -sign "$3" -out "$7" "$5"
EOF

# git calls this to sign a tag and to verify it.
stub gpg <<'EOF'
#!/usr/bin/env bash
case " $* " in
*" --verify "*)
	# The signed text names the tag, so a test can give one tag another key.
	tag=$(sed -n 's/^tag //p' | head -n 1)
	fpr=$(cat "$W/fpr.$tag" 2>/dev/null || cat "$W/fpr")
	printf '[GNUPG:] NEWSIG\n[GNUPG:] GOODSIG 0000000000000000 Test\n[GNUPG:] VALIDSIG %s 2026-01-01 0 0 4 0 22 10 00 %s\n' "$fpr" "$fpr"
	;;
*)
	echo "gpg sign" >>"$W/calls"
	cat >/dev/null
	printf -- '-----BEGIN PGP SIGNATURE-----\n\nAAAA\n-----END PGP SIGNATURE-----\n'
	echo '[GNUPG:] SIG_CREATED D 22 10 00 0 X' >&2
	;;
esac
EOF

stub gh <<'EOF'
#!/usr/bin/env bash
set -eu
S=$W/gh
args="$*"
opt() { # opt NAME: the value after NAME
	local prev="" a
	for a in $args; do
		if [ "$prev" = "$1" ]; then printf '%s\n' "$a"; return 0; fi
		prev=$a
	done
}
release_json() {
	local f n
	for f in "$S/assets"/*; do
		[ -f "$f" ] || continue
		n=$(basename "$f")
		printf '%s sha256:%s %s\n' "$n" "$(openssl dgst -sha256 -r "$f" | awk '{ print $1 }')" "$(cat "$S/time/$n" 2>/dev/null || echo 2026-12-29T09:00:00Z)"
	done | jq -R -s --argjson draft "$1" --argjson pre "$([ -f "$S/prerelease" ] && echo true || echo false)" --rawfile body "$S/body" 'split("\n") | map(select(. != "") | split(" ") | {name: .[0], digest: .[1], updatedAt: .[2]}) | {isDraft: $draft, isPrerelease: $pre, assets: ., body: $body}'
}
case "$1 $2" in
"auth status") ;;
"run list") cat "$S/runs/$(opt --workflow)" 2>/dev/null || echo '[]' ;;
"run view")
	case " $args " in
	*" --log "*) cat "$S/logs/$(opt --job)" ;;
	*" --json attempt,"*) cat "$S/runs"/* | jq -s --argjson id "$3" --argjson n "$(cat "$S/attempt.$3" 2>/dev/null || echo 1)" '{attempt: $n, status: "completed", conclusion: ([.[][] | select(.databaseId == $id)][0].conclusion)}' ;;
	*) cat "$S/jobs/$3" ;;
	esac
	;;
"run rerun")
	echo "gh run rerun ${args#run rerun }" >>"$W/calls"
	echo $(($(cat "$S/attempt.$3" 2>/dev/null || echo 1) + 1)) >"$S/attempt.$3"
	if [ -f "$S/after-rerun.$3" ]; then . "$S/after-rerun.$3"; fi
	;;
"workflow run")
	echo "gh workflow run $3" >>"$W/calls"
	cp "$S/dispatch/$3" "$S/runs/$3"
	if [ "$3" = release-preflight.yml ] && [ -f "$S/tamper" ]; then echo changed >>"$S/assets/serverdock-linux-amd64"; fi
	;;
"release view")
	case $(cat "$S/state") in
	none) echo "release not found" >&2; exit 1 ;;
	draft) release_json true ;;
	published) release_json false ;;
	esac
	;;
"release download") cp "$S/assets/$(opt --pattern)" "$(opt --dir)/" ;;
"release upload")
	f=${args##* }
	echo "gh release upload $(basename "$f")" >>"$W/calls"
	cp "$f" "$S/assets/"
	echo 2026-12-29T10:00:00Z >"$S/time/$(basename "$f")"
	if [ -f "$S/after-upload" ]; then . "$S/after-upload"; fi
	;;
"release edit")
	echo "gh release edit $args" >>"$W/calls"
	echo published >"$S/state"
	if [ -f "$S/after-edit" ]; then . "$S/after-edit"; fi
	;;
*) echo "stub gh: unexpected: $args" >&2; exit 2 ;;
esac
EOF

# ---- a world: origin, the person's repository, and what GitHub holds ----

git_() { git -C "$W/person" "$@"; }

run_json() { # id workflow-event branch conclusion [sha] [createdAt]
	local status=completed
	[ -n "$4" ] || status=in_progress
	printf '[{"databaseId":%s,"status":"%s","conclusion":"%s","headSha":"%s","headBranch":"%s","event":"%s","createdAt":"%s","url":"https://example.invalid/runs/%s"}]\n' \
		"$1" "$status" "$4" "${5:-$COMMIT}" "$3" "$2" "${6:-2026-12-29T08:00:00Z}" "$1"
}

full_jobs() {
	jq -n '{jobs: ([("changes", "lint", "lint-test", "go-test (testhooks)", "compose-suite", "e2e", "bench-gate", "install-scripts (debian:12)") | {name: ., conclusion: "success"}])}'
}

short_jobs() {
	jq -n '{jobs: ([("changes", "lint", "lint-test", "bench-gate") | {name: ., conclusion: "success"}] + [("compose-suite", "e2e", "install-scripts") | {name: ., conclusion: "skipped"}])}'
}

# preflight_world VERSION: the jobs and logs of a green preflight with every upgrade leg run.
preflight_world() {
	local v=$1 id=100 runner leg shape jobs=""
	add() { # name log-line
		id=$((id + 1))
		jobs="$jobs{\"name\":\"$1\",\"conclusion\":\"success\",\"databaseId\":$id},"
		{
			printf 'job\tstep\t2026-12-29T11:00:00.0000000Z \033[36;1m  echo "no earlier release: upgrade leg skipped"\033[0m\n'
			printf 'job\tstep\t2026-12-29T11:00:01.0000000Z %s\n' "$2"
		} >"$W/gh/logs/$id"
		printf '%s\n' "$id $1" >>"$W/gh/job-ids"
	}
	: >"$W/gh/job-ids"
	add fetch "ok"
	for runner in ubuntu-24.04 ubuntu-24.04-arm; do
		add "install ($runner, fresh)" "preflight (fresh): serverdock $v from the draft's assets is running on x86_64"
		add "install ($runner, upgrade)" "upgrading from v0.1.0"
		for shape in worker edge; do
			for leg in fresh upgrade; do
				add "agent ($runner, $shape, $leg)" "agent-legs: $leg leg ($shape, x86_64): 0.1.0 -> $v held, both rollbacks included"
			done
		done
	done
	printf '{"jobs":[%s]}\n' "${jobs%,}" >"$W/gh/jobs/30"
}

skip_line() { # job-name line
	local id
	id=$(awk -v n="$1" '{ i = $1; sub(/^[0-9]+ /, ""); if ($0 == n) print i }' "$W/gh/job-ids")
	printf 'job\tstep\t2026-12-29T11:00:01.0000000Z %s\n' "$2" >"$W/gh/logs/$id"
}

# release_check_world: the 2 installs and 8 agent legs of a green release-check.
release_check_world() {
	local id=200 runner shape leg jobs=""
	: >"$W/gh/check-ids"
	add_check() {
		id=$((id + 1))
		jobs="$jobs{\"name\":\"$1\",\"conclusion\":\"success\",\"databaseId\":$id},"
		printf '%s\n' "$id $1" >>"$W/gh/check-ids"
		printf 'job\tstep\t2026-12-29T11:00:01.0000000Z some other failure\n' >"$W/gh/logs/$id"
	}
	for runner in ubuntu-24.04 ubuntu-24.04-arm; do
		add_check "install ($runner)"
		for shape in worker edge; do
			for leg in fresh upgrade; do add_check "agent ($runner, $shape, $leg)"; done
		done
	done
	printf '{"jobs":[%s]}\n' "${jobs%,}" >"$W/gh/jobs/40"
}

# fail_job RUN IDS NAME: that job of the run is red, with a log of the installer's refusal of a held port.
fail_job() {
	local id
	id=$(awk -v n="$3" '{ i = $1; sub(/^[0-9]+ /, ""); if ($0 == n) print i }' "$2")
	jq --argjson id "$id" '(.jobs[] | select(.databaseId == $id) | .conclusion) = "failure"' "$W/gh/jobs/$1" >"$W/jobs"
	cp "$W/jobs" "$W/gh/jobs/$1"
	printf 'job\tstep\t2026-12-29T11:00:01.0000000Z %s\n' \
		'+ ok       Docker' \
		'x refused  Ports 80 and 443' \
		'           port 443 is held by outbound-proxy (process 1872).' \
		'13 ok, 0 warning, 1 refused, 1 unknown, 0 skipped.' \
		'Exit status 1: at least one check refused. Nothing was changed.' \
		'install.sh: the pre-flight checks refused (1). Nothing was installed.' \
		$'\033[31m##[error]Process completed with exit code 1.\033[0m' >"$W/gh/logs/$id"
	BUSY_LOG=$W/gh/logs/$id
}

busy_job() {
	fail_job 30 "$W/gh/job-ids" "$1"
	run_json 30 workflow_dispatch "v$V" failure "" 2026-12-29T11:00:00Z >"$W/gh/dispatch/release-preflight.yml"
}

busy_check_job() {
	fail_job 40 "$W/gh/check-ids" "$1"
	run_json 40 release "v$V" failure >"$W/gh/runs/release-check.yml"
}

# next_attempt_is_green: what the re-run of the preflight's failed jobs leads to. Call it before busy_job.
next_attempt_is_green() {
	run_json 30 workflow_dispatch "v$V" success "" 2026-12-29T11:00:00Z >"$W/green-run"
	cp "$W/gh/jobs/30" "$W/green-jobs"
	echo 'cp "$W/green-jobs" "$S/jobs/30"; cp "$W/green-run" "$S/runs/release-preflight.yml"' >"$W/gh/after-rerun.30"
}

check_is_green_after_rerun() {
	run_json 40 release "v$V" success >"$W/green-check"
	cp "$W/gh/jobs/40" "$W/green-check-jobs"
	echo 'cp "$W/green-check-jobs" "$S/jobs/40"; cp "$W/green-check" "$S/runs/release-check.yml"' >"$W/gh/after-rerun.40"
}

# new_commit MESSAGE: one more commit on main, pushed, with green gates.
new_commit() {
	git_ add -A
	git_ commit -q --allow-empty -m "$1"
	git_ push -q origin main
	COMMIT=$(git_ rev-parse HEAD)
	run_json 10 workflow_dispatch main success >"$W/gh/runs/ci.yml"
	run_json 15 workflow_dispatch main success >"$W/gh/runs/install-e2e.yml"
	run_json 20 schedule main success >"$W/gh/runs/templates.yml"
}

# push_tag NAME ARGS...: a tag made by hand, also on origin.
push_tag() {
	local a ref=""
	git_ tag "$@"
	for a in "$@"; do
		if [ -z "$ref" ] && [[ $a == v[0-9]* ]]; then ref=$a; fi
	done
	git_ push -q -f origin "refs/tags/$ref"
}

# world NAME [VERSION]: a fresh world in which the whole release of VERSION would succeed.
world() {
	name=$1
	V=${2:-0.2.0}
	W=$root/$(echo "$name" | tr -c 'a-z0-9\n' '-')
	export W
	mkdir -p "$W/home/.serverdock-release" "$W/gh/runs" "$W/gh/jobs" "$W/gh/logs" "$W/gh/assets" "$W/gh/time" "$W/gh/dispatch"
	: >"$W/calls"
	echo "$FPR" >"$W/fpr"
	cp "$root/key.pem" "$W/home/.serverdock-release/current.sekey"

	git init -q --bare "$W/origin.git"
	git init -q "$W/person"
	git_ symbolic-ref HEAD refs/heads/main
	git_ config user.name t
	git_ config user.email t@example.invalid
	git_ config commit.gpgsign false
	git_ config tag.gpgsign false
	git_ config gpg.program "$stubs/gpg"
	git_ remote add origin "$W/origin.git"
	mkdir -p "$W/person/build" "$W/person/bin" "$W/person/docs/release-keys" "$W/person/internal/release/keys" "$W/person/internal/agentupgrade"
	cp "$script" "$W/person/build/release.sh"
	cp "$stubs/sesign" "$W/person/bin/sesign"
	printf '/dist/\n/bin/\n' >"$W/person/.gitignore"
	printf '## v%s\n\nnotes\n' "$V" >"$W/person/CHANGELOG.md"
	echo 0.0.0 >"$W/person/build/FLOOR"
	printf '# test\n%s\n' "$FPR" >"$W/person/docs/release-keys/tag-signers"
	cp "$root/pub.pem" "$W/person/internal/release/keys/current.pem"
	echo one >"$W/person/internal/agentupgrade/a.go"
	git_ add -A
	git_ commit -qm first
	git_ tag -s v0.1.0 -m "ServerDock 0.1.0"
	echo two >"$W/person/file"
	git_ add -A
	git_ commit -qm second
	git_ push -q origin main v0.1.0
	COMMIT=$(git_ rev-parse HEAD)

	echo draft >"$W/gh/state"
	cp "$W/person/CHANGELOG.md" "$W/gh/body"
	"$stubs/artifacts" "$W/gh/assets" "$V"
	local f
	for f in SHA256SUMS source-commit.txt NOTICE sbom.cdx.json; do echo "$f" >"$W/gh/assets/$f"; done
	# The draft appears with release.yml's run; before the tag is pushed there is none.
	echo none >"$W/gh/state"
	full_jobs >"$W/gh/jobs/10"
	run_json 10 workflow_dispatch main success >"$W/gh/runs/ci.yml"
	run_json 15 workflow_dispatch main success >"$W/gh/runs/install-e2e.yml"
	run_json 20 schedule main success >"$W/gh/runs/templates.yml"
	run_json 25 push "v$V" success >"$W/gh/runs/release.yml"
	run_json 30 workflow_dispatch "v$V" success "" 2026-12-29T11:00:00Z >"$W/gh/dispatch/release-preflight.yml"
	run_json 40 release "v$V" success >"$W/gh/runs/release-check.yml"
	preflight_world "$V"
	release_check_world
	: >"$W/calls"

	cat >"$W/driver.sh" <<EOF
. "$W/person/build/release.sh"
have_terminal() { true; }
origin_url() { echo https://github.com/Docker-Hunterpedia/serverdock.git; }
POLL_SECONDS=0 CI_LIMIT=2 RELEASE_LIMIT=2 PREFLIGHT_LIMIT=2 CHECK_LIMIT=2
# GitHub has the draft as soon as release.yml is looked at (the tag is pushed by then).
eval "real_\$(declare -f wait_release_workflow)"
wait_release_workflow() { if [ "\$(cat "$W/gh/state")" = none ]; then echo draft >"$W/gh/state"; fi; real_wait_release_workflow; }
main "\$@"
EOF
}

# release INPUT [args]: runs the script with INPUT typed; sets rc, and $W/out.
release() {
	local input=$1
	shift
	[ $# -gt 0 ] || set -- "$V"
	rc=0
	printf '%b' "$input" | HOME=$W/home PATH="$stubs:$REAL_PATH" "$BASH" "$W/driver.sh" "$@" >"$W/out" 2>&1 || rc=$?
}

ok() { [ "$rc" = 0 ] || fail "exit $rc, want 0"; }
stops() { # TEXT: it failed, and said TEXT
	[ "$rc" != 0 ] || fail "exit 0, want a stop"
	grep -q -F -e "$1" "$W/out" || fail "the output lacks: $1"
}
says() { grep -q -F -e "$1" "$W/out" || fail "the output lacks: $1"; }
count() { grep -c -e "^$1" "$W/calls" || true; }
calls() { # PREFIX N
	local n
	n=$(count "$1")
	[ "$n" = "$2" ] || fail "'$1' was called $n times, want $2"
}
remote_tag() { git -C "$W/origin.git" rev-parse --verify --quiet "refs/tags/v$V" >/dev/null; }
local_tag() { git_ rev-parse --verify --quiet "refs/tags/v$V" >/dev/null; }
no_publish() { calls "gh release edit" 0; }

ALL='0.2.0\npublish 0.2.0\n'

# with_news: the changelog has a "What you get." part, so the build and the draft hold the news file.
with_news() {
	printf 'serverdock-release-news 1\n%s\n- A line of news.\n' "$V" >"$W/news"
	cp "$W/news" "$W/gh/assets/serverdock-news.txt"
}

# ---- tests ----

# The tests, in parts that run at the same time. Each world has a directory of its own.

two_runs() { # NEWER-conclusion OLDER-conclusion ID
	jq -s 'add' <(run_json "$3" schedule main "$1" "" 2026-12-29T09:00:00Z) <(run_json $(($3 + 1)) schedule main "$2" "" 2026-12-28T09:00:00Z)
}

part_1() {
world "refuses without a terminal"
rc=0
(cd "$W/person" && HOME=$W/home PATH="$stubs:$REAL_PATH" "$BASH" build/release.sh 0.2.0 </dev/null) >"$W/out" 2>&1 || rc=$?
stops "run it in your normal terminal"
if remote_tag || local_tag; then fail "a tag was made"; fi

world "a red ci run stops"
run_json 10 workflow_dispatch main failure >"$W/gh/runs/ci.yml"
release "$ALL"
stops "run of this commit is red"
calls "gh workflow" 0

world "the agent upgrader changed"
echo changed >"$W/person/internal/agentupgrade/a.go"
git_ commit -qam upgrader
git_ push -q origin main
COMMIT=$(git_ rev-parse HEAD)
run_json 10 workflow_dispatch main success >"$W/gh/runs/ci.yml"
run_json 15 workflow_dispatch main success >"$W/gh/runs/install-e2e.yml"
run_json 20 schedule main success >"$W/gh/runs/templates.yml"
release "0.2.0\n"
stops "release candidate first"
if local_tag; then fail "a tag was made"; fi

world "a missing preflight job never publishes"
jq 'del(.jobs[] | select(.name == "agent (ubuntu-24.04, edge, fresh)"))' "$W/gh/jobs/30" >"$W/jobs" && cp "$W/jobs" "$W/gh/jobs/30"
release "$ALL"
stops "no green job"
no_publish

world "a skipped server upgrade leg stops a final release"
skip_line "install (ubuntu-24.04-arm, upgrade)" "no earlier release: upgrade leg skipped"
release "$ALL"
stops "upgrade legs were skipped"
no_publish

world "a red release-check is reported"
run_json 40 release "v$V" failure >"$W/gh/runs/release-check.yml"
release "$ALL"
stops "Marking a broken release"

name=semver
W=$root
# shellcheck disable=SC1090
(
	. "$script"
	semver_below 0.1.0 0.2.0 && semver_below 0.2.0-rc.1 0.2.0 && semver_below 0.2.0-rc.2 0.2.0-rc.10 &&
		semver_below 0.2.0-alpha 0.2.0-rc.1 && semver_below 0.9.0 0.10.0 &&
		! semver_below 0.2.0 0.2.0-rc.1 && ! semver_below 0.2.0 0.2.0 && ! semver_below 0.10.0 0.9.0 && ! semver_below x 1.0.0
) || fail "semver order"

world "a tracked sesign"
git_ add -f bin/sesign
release "" --check "$V"
stops "bin/ holds a tracked file"

world "a tracked sesign in another spelling"
blob=$(echo x | git_ hash-object -w --stdin)
git_ update-index --add --cacheinfo "100755,$blob,Bin/Sesign"
release "" --check "$V"
stops "bin/ holds a tracked file"

world "a final release marked as a pre-release"
echo 'touch "$S/prerelease"' >"$W/gh/after-edit"
release "$ALL"
stops "marked as a pre-release"

world "any full green ci run is enough"
two_runs failure success 9 >"$W/gh/runs/ci.yml"
full_jobs >"$W/gh/jobs/10"
release "" --check "$V"
ok
}

part_2() {
world "bad versions"
for bad in v0.2.0 0.2 0.2.0+1 '0.2.0;id' 01.2.0 ""; do
	release "" "$bad"
	stops "release: STOPPED"
done

world "a missing ci run is started on request"
mv "$W/gh/runs/ci.yml" "$W/gh/dispatch/ci.yml"
release "start\n$ALL"
ok
calls "gh workflow run ci.yml" 1

world "release-verify fails"
touch "$W/verify-fails"
release "$ALL"
stops "release-verify did not say OK"
calls "sesign" 0
calls "gh release upload" 0
# Resume: no new tag and no new build, and a bad signature lying there is refused.
rm "$W/verify-fails"
echo junk >"$W/home/.cache/serverdock-release/v$V/dist/serverdock-release.txt.sig"
release "$ALL"
stops "does not verify against your manifest"
calls "gpg sign" 1
calls "make release-build" 1
calls "sesign" 0
calls "gh release upload" 0

world "a busy port is offered a re-run"
next_attempt_is_green
# preflight_world in there writes the logs anew, so the failing one is written after it.
busy_job "agent (ubuntu-24.04-arm, worker, fresh)"
release "$ALL"
stops "you typed something else"
calls "gh run rerun" 0
no_publish
release "rerun\npublish 0.2.0\n"
ok
calls "gh run rerun 30 -R Docker-Hunterpedia/serverdock --failed" 1
calls "gh workflow run release-preflight.yml" 1
calls "sesign" 2

world "a skipped agent upgrade leg stops a final release"
skip_line "agent (ubuntu-24.04, worker, upgrade)" "agent-legs: agent upgrade leg skipped: nothing to upgrade from."
release "$ALL"
stops "upgrade legs were skipped"
no_publish

world "one run at a time"
mkdir -p "$W/home/.cache/serverdock-release/lock"
release "$ALL"
stops "another release run"
[ -d "$W/home/.cache/serverdock-release/lock" ] || fail "the other run's lock was removed"

# ---- the working copy ----

world "nothing from a commit reaches the terminal raw"
new_commit $'evil\033[2Ksubject\rrewritten'
release "" --check "$V"
ok
says "evil?[2Ksubject?rewritten"
if grep -q $'[\033\r]' "$W/out"; then fail "an escape or a carriage return was shown"; fi

world "an already published release"
release "$ALL"
ok
release ""
ok
says "The published files are the verified ones"
echo changed >>"$W/gh/assets/install.sh"
release ""
stops "PUBLISHED AND IS NOT AS IT SHOULD BE"
rm -rf "$W/home/.cache/serverdock-release/v$V"
release ""
ok
says "This run did not verify the published files"

# ---- release-check ----
}

part_3() {
world "the whole release, then again"
release "$ALL"
ok
says "release-check is green"
remote_tag || fail "the tag is not on origin"
calls "gpg sign" 1
calls "sesign" 2
calls "gh release upload" 2
calls "gh workflow run release-preflight.yml" 1
calls "gh release edit" 1
release ""
ok
says "already published"
calls "gpg sign" 1
calls "sesign" 2
calls "gh release upload" 2
calls "gh release edit" 1
calls "make release-build" 1

world "the signer is not listed"
echo BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB >"$W/fpr.v0.2.0"
release "$ALL"
stops "The tag was removed; nothing was pushed"
if remote_tag; then fail "the tag was pushed"; fi
if local_tag; then fail "the local tag is still there"; fi

world "a bad signature on the draft"
echo junk >"$W/gh/assets/serverdock-release.txt.sig"
release "$ALL"
stops "does not verify against your manifest"
calls "gh release upload" 0
calls "gh workflow" 0
no_publish

world "an always busy port ends after 3 re-runs"
busy_job "install (ubuntu-24.04, fresh)"
release '0.2.0\nrerun\nrerun\nrerun\n'
stops "after 3 re-runs"
calls "gh run rerun" 3
no_publish

world "a skipped leg does not stop an rc" 0.2.0-rc.1
skip_line "agent (ubuntu-24.04, worker, upgrade)" "agent-legs: agent upgrade leg skipped: nothing to upgrade from."
release '0.2.0-rc.1\npublish 0.2.0-rc.1\n'
ok
says "Upgrade legs skipped"
grep -q -e "^gh release edit .*--draft=false --prerelease" "$W/calls" || fail "the pre-release flag is not kept"

# ---- which tag counts as the previous release ----

world "another branch is checked out"
git_ switch -q -c other
git_ commit -q --allow-empty -m other
release "" --check "$V"
stops "not at your main"

world "a tag already pushed still asks about the upgrader"
echo changed >"$W/person/internal/agentupgrade/a.go"
new_commit upgrader
push_tag -s "v$V" -m "ServerDock $V"
release "0.2.0\n"
stops "release candidate first"
calls "make" 0

world "other release notes never publish"
echo "something else" >"$W/gh/body"
release "$ALL"
stops "not the CHANGELOG section"
no_publish

world "a busy port in release-check is run again"
check_is_green_after_rerun
busy_check_job "agent (ubuntu-24.04-arm, edge, upgrade)"
release "0.2.0\npublish 0.2.0\nrerun\n"
ok
says "release-check is green"
calls "gh run rerun 40 -R Docker-Hunterpedia/serverdock --failed" 1
calls "gh release edit" 1
}

part_4() {
world "check changes nothing"
release "" --check "$V"
ok
says "Nothing was tagged or started"
if remote_tag || local_tag; then fail "a tag was made"; fi
calls "gh workflow" 0
calls "make" 0

world "the wrong version typed"
release "0.2.1\n"
stops "you typed something else"
if remote_tag || local_tag; then fail "a tag was made"; fi

world "release.yml fails, then is run again"
run_json 25 push "v$V" failure >"$W/gh/runs/release.yml"
release "$ALL"
stops "release.yml ended failure"
calls "sesign" 0
run_json 25 push "v$V" success >"$W/gh/runs/release.yml"
release "wrong\n"
stops "you typed something else"
says "already on origin: commit $COMMIT, signed by $FPR"
release "$ALL"
ok
calls "gpg sign" 1
calls "make release-build" 1

world "a busy port beside a real failure is not run again"
busy_job "install (ubuntu-24.04, fresh)"
jq '(.jobs[] | select(.name == "agent (ubuntu-24.04, edge, fresh)") | .conclusion) = "failure"' "$W/gh/jobs/30" >"$W/jobs" && cp "$W/jobs" "$W/gh/jobs/30"
release "$ALL"
stops "the preflight ended failure"
calls "gh run rerun" 0
no_publish

world "a changed asset never publishes"
touch "$W/gh/tamper"
release "$ALL"
stops "is not the file that was verified"
no_publish

world "tags that cannot be trusted are not the previous release"
push_tag v0.1.5
push_tag -a -m unsigned v0.1.6
echo BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB >"$W/fpr.v0.1.7"
push_tag -s v0.1.7 -m other-key
push_tag -s v0.9.9 -m higher
push_tag -s v0.1.8 -m moved
git_ tag -f -a -m elsewhere v0.1.8 >/dev/null
git -C "$W/origin.git" update-ref refs/tags/v0.1.9 refs/tags/v0.1.0
git_ update-ref refs/tags/v0.1.9 refs/tags/v0.1.0
release "" --check "$V"
ok
says "Previous tag: v0.1.0 (signed by $FPR)"
for t in v0.1.5 v0.1.6 v0.1.7 v0.9.9 v0.1.8 v0.1.9; do says "Ignored the tag $t:"; done

world "a changed tracked file"
echo more >>"$W/person/file"
release "" --check "$V"
stops "tracked files are changed"

world "main moved after the build"
touch "$W/verify-fails"
release "$ALL"
stops "release-verify did not say OK"
rm "$W/verify-fails"
echo later >"$W/person/later"
git_ add -A
git_ commit -qm later
git_ push -q origin main
release "$ALL"
ok
calls "make release-build" 1

world "CRLF notes are the same notes"
printf '## v%s\r\n\r\nnotes\r\n\r\n' "$V" >"$W/gh/body"
release "$ALL"
ok

world "a real failure in release-check"
busy_check_job "install (ubuntu-24.04)"
jq '(.jobs[] | select(.name == "agent (ubuntu-24.04, edge, fresh)") | .conclusion) = "failure"' "$W/gh/jobs/40" >"$W/jobs" && cp "$W/jobs" "$W/gh/jobs/40"
release "$ALL"
stops "Marking a broken release"
calls "gh run rerun" 0
if grep -q "Nothing is published" "$W/out"; then fail "it says nothing is published"; fi

world "an unreadable log in release-check"
busy_check_job "install (ubuntu-24.04)"
rm "$BUSY_LOG"
release "$ALL"
stops "Marking a broken release"
says "cannot read the log"
calls "gh run rerun" 0
}

part_5() {
world "a short ci run is not accepted"
short_jobs >"$W/gh/jobs/10"
run_json 10 push main success >"$W/gh/runs/ci.yml"
release "" --check "$V"
stops "no green run yet (missing: ci.yml"
run_json 10 workflow_dispatch main success >"$W/gh/runs/ci.yml"
release "" --check "$V"
stops "no green run yet (missing: ci.yml"
release "no\n"
stops "you typed something else"
if local_tag; then fail "a tag was made"; fi
calls "gh workflow" 0

world "local main is behind"
git_ reset -q --hard HEAD~1
release "$ALL"
stops "pull --ff-only"
if local_tag; then fail "a tag was made"; fi

world "a changed build is made again"
touch "$W/verify-fails"
release "$ALL"
echo other >"$W/home/.cache/serverdock-release/v$V/dist/serverdock-linux-amd64"
release "$ALL"
calls "make release-build" 2

world "another refused check beside the busy port is not run again"
busy_job "install (ubuntu-24.04, fresh)"
sed 's/13 ok, 0 warning, 1 refused/12 ok, 0 warning, 2 refused/' "$BUSY_LOG" >"$W/log" && cp "$W/log" "$BUSY_LOG"
release "$ALL"
stops "the preflight ended failure"
calls "gh run rerun" 0

world "an unexpected asset never publishes"
echo x >"$W/gh/assets/extra"
release "$ALL"
stops "does not belong there"
no_publish

world "a key added later does not vouch for an older tag"
echo BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB >>"$W/person/docs/release-keys/tag-signers"
new_commit "add a key"
echo BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB >"$W/fpr.v0.1.5"
push_tag -s v0.1.5 -m later-key "v0.1.0^{commit}"
release "" --check "$V"
ok
says "Previous tag: v0.1.0"
says "Ignored the tag v0.1.5:"

world "a stray go file"
echo 'package x' >"$W/person/internal/stray.go"
release "" --check "$V"
stops "untracked files that make or go could use"

# ---- after publishing ----

# ---- which run decides a gate ----

world "a release-check without one of its jobs"
jq 'del(.jobs[] | select(.name == "install (ubuntu-24.04-arm)"))' "$W/gh/jobs/40" >"$W/jobs" && cp "$W/jobs" "$W/gh/jobs/40"
release "$ALL"
stops "has no green job"
}

part_6() {
world "another commit's run is not accepted"
run_json 10 workflow_dispatch main success 1111111111111111111111111111111111111111 >"$W/gh/runs/ci.yml"
release "" --check "$V"
stops "no green run yet (missing: ci.yml"

world "local and remote tag differ"
git_ tag -a -m a "v$V"
git_ push -q origin "v$V"
git_ tag -f -a -m b "v$V" >/dev/null
release "$ALL"
stops "are different"
calls "sesign" 0

world "a red preflight never publishes"
run_json 30 workflow_dispatch "v$V" failure "" 2026-12-29T11:00:00Z >"$W/gh/dispatch/release-preflight.yml"
release "$ALL"
stops "the preflight ended failure"
no_publish
release "publish 0.2.0\n"
stops "you typed something else"
no_publish
# Resume: a new preflight on request; the signatures are not made or uploaded again.
run_json 30 workflow_dispatch "v$V" success "" 2026-12-29T12:00:00Z >"$W/gh/dispatch/release-preflight.yml"
release "preflight again\npublish 0.2.0\n"
ok
calls "sesign" 2
calls "gh release upload" 2
calls "gh workflow run release-preflight.yml" 2

world "an unreadable log is not run again"
busy_job "install (ubuntu-24.04, fresh)"
rm "$BUSY_LOG"
release "$ALL"
stops "cannot read the log"
calls "gh run rerun" 0
no_publish

world "a wrong confirmation never publishes, and resume repeats nothing"
release '0.2.0\nyes\n'
stops "you typed something else"
no_publish
release "publish 0.2.0\n"
ok
if grep -q "Read the changes above" "$W/out"; then fail "a resume after signing asks about the changes again"; fi
calls "gpg sign" 1
calls "sesign" 2
calls "gh release upload" 2
calls "gh workflow run release-preflight.yml" 1
calls "make release-build" 1
calls "gh release edit" 1

world "release tags but none to trust"
echo BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB >"$W/fpr.v0.1.0"
release "" --check "$V"
stops "none of them can be trusted"
if grep -q "no earlier release tag" "$W/out"; then fail "it says there is no earlier release"; fi

world "unrelated untracked files are fine"
mkdir -p "$W/person/.claude"
echo '{}' >"$W/person/.claude/settings.json"
release "" --check "$V"
ok

world "a file changed while publishing"
echo 'echo changed >>"$S/assets/serverdock-linux-amd64"' >"$W/gh/after-edit"
release "$ALL"
stops "PUBLISHED AND IS NOT AS IT SHOULD BE"
says "Marking a broken release"

world "the install tests must be green on the commit"
run_json 15 push main success >"$W/gh/runs/install-e2e.yml"
release "" --check "$V"
stops "no green run yet (missing: install-e2e.yml"
run_json 15 workflow_dispatch main failure >"$W/gh/runs/install-e2e.yml"
release "" --check "$V"
stops "install-e2e.yml run of this commit is red"
run_json 15 workflow_dispatch main success >"$W/gh/runs/install-e2e.yml"
release "" --check "$V"
ok

world "the newest templates run decides"
two_runs failure success 20 >"$W/gh/runs/templates.yml"
release "" --check "$V"
stops "templates.yml run of this commit is red"
two_runs "" failure 20 >"$W/gh/runs/templates.yml"
release "" --check "$V"
stops "running: templates.yml"
two_runs "" success 20 >"$W/gh/runs/templates.yml"
release "" --check "$V"
stops "running: templates.yml"
}

# The news file of the update dialog (plan 0054): signed, uploaded and checked like the manifests.
part_7() {
name="the news file is made before the manifests"
W=$root
awk '/^release-manifest:/ { in_it = 1; next } /^[^\t#]/ { in_it = 0 }
	in_it && /reltool|RELTOOL\) news/ && / news / { news = NR }
	in_it && /release\/mkmanifest/ && !first { first = NR }
	END { exit !(news && first && news < first) }' "$here/../../Makefile" || fail "release-manifest writes a manifest before the news file"

world "the news step fails once"
with_news
touch "$W/news-fails"
release "$ALL"
stops "the build failed"
release "$ALL"
ok
calls "make release-build" 2
calls "gh release edit" 1

world "a news text that does not fit stops before the tag"
touch "$W/news-unfit"
release "$ALL"
stops "does not fit the update dialog"
calls "gpg sign" 0
if remote_tag || local_tag; then fail "a tag was made"; fi

world "a release with a news file"
with_news
release "$ALL"
ok
calls "sesign" 3
calls "gh release upload serverdock-news.txt.sig" 1
says "A line of news."
[ "$(grep -n -F -e 'The update dialog will say:' "$W/out" | head -1 | cut -d: -f1)" -lt "$(grep -n -F -e 'Typing the version' "$W/out" | head -1 | cut -d: -f1)" ] || fail "the news was not shown before the version is typed"
[ "$(grep -n -F -e 'A line of news.' "$W/out" | head -1 | cut -d: -f1)" -lt "$(grep -n -F -e 'signing serverdock-release.txt' "$W/out" | cut -d: -f1)" ] || fail "the news was not shown before Touch ID"
release ""
ok
says "The published files are the verified ones"
rm "$W/home/.cache/serverdock-release/v$V/dist/serverdock-news.txt.sig"
release ""
ok
says "This run did not verify the published files"

world "a bad news signature on the draft"
with_news
echo junk >"$W/gh/assets/serverdock-news.txt.sig"
release "$ALL"
stops "does not verify against your news file"
calls "gh release upload" 0
calls "gh workflow" 0
no_publish

world "a bad news signature lying here"
with_news
touch "$W/verify-fails"
release "$ALL"
rm "$W/verify-fails"
echo junk >"$W/home/.cache/serverdock-release/v$V/dist/serverdock-news.txt.sig"
release "$ALL"
stops "serverdock-news.txt.sig does not verify"
calls "gh release upload" 0
no_publish

world "a news signature that went missing is uploaded again, with a new preflight"
with_news
release '0.2.0\nno\n'
stops "you typed something else"
rm "$W/gh/assets/serverdock-news.txt.sig"
run_json 30 workflow_dispatch "v$V" success "" 2026-12-29T14:00:00Z >"$W/gh/dispatch/release-preflight.yml"
# GitHub dates the new upload after the first preflight.
echo 'echo 2026-12-29T13:00:00Z >"$S/time/serverdock-news.txt.sig"' >"$W/gh/after-upload"
release "$ALL"
ok
calls "sesign" 3
calls "gh release upload serverdock-news.txt.sig" 2
calls "gh workflow run release-preflight.yml" 2

world "changed news never publishes"
with_news
release '0.2.0\nno\n'
echo changed >>"$W/gh/assets/serverdock-news.txt"
release "publish 0.2.0\n"
stops "serverdock-news.txt is not the file that was verified"
no_publish

world "a news file that your build did not write never publishes"
echo x >"$W/gh/assets/serverdock-news.txt"
release "$ALL"
stops "does not belong there: serverdock-news.txt"
calls "sesign" 2
no_publish
}

parts="1 2 3 4 5 6 7"
pids=""
for n in $parts; do
	(
		"part_$n"
		echo "$fails" >"$root/fails.$n"
	) >"$root/part.$n.log" 2>&1 &
	pids="$pids $!"
done
for pid in $pids; do
	wait "$pid" || fails=$((fails + 1))
done
for n in $parts; do
	cat "$root/part.$n.log" >&2
	# A part that ended early left no count.
	count_of_part=$(cat "$root/fails.$n" 2>/dev/null || echo 1)
	fails=$((fails + count_of_part))
done

name=shellcheck
W=$root
if command -v shellcheck >/dev/null 2>&1; then
	shellcheck "$script" "$here/release_test.sh" || fail "shellcheck"
elif [ -n "${SERVERDOCK_SCRIPT_TOOLS:-}" ]; then
	fail "shellcheck is missing"
fi

if [ "$fails" -ne 0 ]; then
	echo "release_test: $fails failure(s)" >&2
	exit 1
fi
echo "release_test: ok"
