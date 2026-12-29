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
release-build) artifacts "$dir/dist" "$v" ;;
release-manifest) ;;
release-verify) [ ! -f "$W/verify-fails" ] ;;
*) exit 2 ;;
esac
EOF

stub docker <<'EOF'
#!/bin/sh
exit 0
EOF

stub go <<'EOF'
#!/bin/sh
exit 0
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
	fpr=$(cat "$W/fpr")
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
	done | jq -R -s --argjson draft "$1" 'split("\n") | map(select(. != "") | split(" ") | {name: .[0], digest: .[1], updatedAt: .[2]}) | {isDraft: $draft, isPrerelease: false, assets: .}'
}
case "$1 $2" in
"auth status") ;;
"run list") cat "$S/runs/$(opt --workflow)" 2>/dev/null || echo '[]' ;;
"run view")
	case " $args " in
	*" --log "*) cat "$S/logs/$(opt --job)" ;;
	*" --json attempt,"*) printf '{"attempt":%s,"status":"completed","conclusion":"%s"}\n' "$(cat "$S/attempt")" "$(jq -r '.[0].conclusion' "$S/runs/release-preflight.yml")" ;;
	*) cat "$S/jobs/$3" ;;
	esac
	;;
"run rerun")
	echo "gh run rerun ${args#run rerun }" >>"$W/calls"
	echo $(($(cat "$S/attempt") + 1)) >"$S/attempt"
	if [ -f "$S/after-rerun" ]; then . "$S/after-rerun"; fi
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
	;;
"release edit")
	echo "gh release edit $args" >>"$W/calls"
	echo published >"$S/state"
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
	jq -n '{jobs: ([("changes", "lint", "lint-test", "go-test (heavy)", "compose-suite", "e2e", "bench-gate", "install-scripts (debian:12)") | {name: ., conclusion: "success"}] + [{name: "integration-m10b-full", conclusion: "skipped"}])}'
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

# busy_job NAME: that job of the preflight fails at the installer's refusal of a held port, and the run is red.
busy_job() {
	local id
	id=$(awk -v n="$1" '{ i = $1; sub(/^[0-9]+ /, ""); if ($0 == n) print i }' "$W/gh/job-ids")
	jq --argjson id "$id" '(.jobs[] | select(.databaseId == $id) | .conclusion) = "failure"' "$W/gh/jobs/30" >"$W/jobs"
	cp "$W/jobs" "$W/gh/jobs/30"
	printf 'job\tstep\t2026-12-29T11:00:01.0000000Z %s\n' \
		'+ ok       Docker' \
		'x refused  Ports 80 and 443' \
		'           port 443 is held by outbound-proxy (process 1872).' \
		'13 ok, 0 warning, 1 refused, 1 unknown, 0 skipped.' \
		'Exit status 1: at least one check refused. Nothing was changed.' \
		'install.sh: the pre-flight checks refused (1). Nothing was installed.' \
		$'\033[31m##[error]Process completed with exit code 1.\033[0m' >"$W/gh/logs/$id"
	BUSY_LOG=$W/gh/logs/$id
	run_json 30 workflow_dispatch "v$V" failure "" 2026-12-29T11:00:00Z >"$W/gh/dispatch/release-preflight.yml"
}

# next_attempt_is_green: what the re-run of the failed jobs leads to.
next_attempt_is_green() {
	cp "$W/gh/jobs/30" "$W/red-jobs"
	preflight_world "$V"
	cp "$W/gh/jobs/30" "$W/green-jobs"
	cp "$W/red-jobs" "$W/gh/jobs/30"
	run_json 30 workflow_dispatch "v$V" success "" 2026-12-29T11:00:00Z >"$W/green-run"
	echo 'cp "$W/green-jobs" "$S/jobs/30"; cp "$W/green-run" "$S/runs/release-preflight.yml"' >"$W/gh/after-rerun"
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
	git_ tag v0.1.0
	echo two >"$W/person/file"
	git_ add -A
	git_ commit -qm second
	git_ push -q origin main v0.1.0
	COMMIT=$(git_ rev-parse HEAD)

	echo draft >"$W/gh/state"
	echo 1 >"$W/gh/attempt"
	"$stubs/artifacts" "$W/gh/assets" "$V"
	local f
	for f in SHA256SUMS source-commit.txt NOTICE sbom.cdx.json; do echo "$f" >"$W/gh/assets/$f"; done
	# The draft appears with release.yml's run; before the tag is pushed there is none.
	echo none >"$W/gh/state"
	full_jobs >"$W/gh/jobs/10"
	run_json 10 workflow_dispatch main success >"$W/gh/runs/ci.yml"
	run_json 20 schedule main success >"$W/gh/runs/templates.yml"
	run_json 25 push "v$V" success >"$W/gh/runs/release.yml"
	run_json 30 workflow_dispatch "v$V" success "" 2026-12-29T11:00:00Z >"$W/gh/dispatch/release-preflight.yml"
	run_json 40 release "v$V" success >"$W/gh/runs/release-check.yml"
	preflight_world "$V"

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

# ---- tests ----

world "refuses without a terminal"
rc=0
(cd "$W/person" && HOME=$W/home PATH="$stubs:$REAL_PATH" "$BASH" build/release.sh 0.2.0 </dev/null) >"$W/out" 2>&1 || rc=$?
stops "run it in your normal terminal"
if remote_tag || local_tag; then fail "a tag was made"; fi

world "bad versions"
for bad in v0.2.0 0.2 0.2.0+1 '0.2.0;id' 01.2.0 ""; do
	release "" "$bad"
	stops "release: STOPPED"
done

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

world "check changes nothing"
release "" --check "$V"
ok
says "Nothing was tagged or started"
if remote_tag || local_tag; then fail "a tag was made"; fi
calls "gh workflow" 0
calls "make" 0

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

world "another commit's run is not accepted"
run_json 10 workflow_dispatch main success 1111111111111111111111111111111111111111 >"$W/gh/runs/ci.yml"
release "" --check "$V"
stops "no green run yet (missing: ci.yml"

world "a red ci run stops"
run_json 10 workflow_dispatch main failure >"$W/gh/runs/ci.yml"
release "$ALL"
stops "run of this commit is red"
calls "gh workflow" 0

world "a missing ci run is started on request"
mv "$W/gh/runs/ci.yml" "$W/gh/dispatch/ci.yml"
release "start\n$ALL"
ok
calls "gh workflow run ci.yml" 1

world "the signer is not listed"
echo BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB >"$W/fpr"
release "$ALL"
stops "The tag was removed; nothing was pushed"
if remote_tag; then fail "the tag was pushed"; fi
if local_tag; then fail "the local tag is still there"; fi

world "the wrong version typed"
release "0.2.1\n"
stops "you typed something else"
if remote_tag || local_tag; then fail "a tag was made"; fi

world "local main is behind"
git_ reset -q --hard HEAD~1
release "$ALL"
stops "pull --ff-only"
if local_tag; then fail "a tag was made"; fi

world "local and remote tag differ"
git_ tag -a -m a "v$V"
git_ push -q origin "v$V"
git_ tag -f -a -m b "v$V" >/dev/null
release "$ALL"
stops "are different"
calls "sesign" 0

world "the agent upgrader changed"
echo changed >"$W/person/internal/agentupgrade/a.go"
git_ commit -qam upgrader
git_ push -q origin main
COMMIT=$(git_ rev-parse HEAD)
run_json 10 workflow_dispatch main success >"$W/gh/runs/ci.yml"
run_json 20 schedule main success >"$W/gh/runs/templates.yml"
release "0.2.0\n"
stops "release candidate first"
if local_tag; then fail "a tag was made"; fi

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

world "a bad signature on the draft"
echo junk >"$W/gh/assets/serverdock-release.txt.sig"
release "$ALL"
stops "does not verify against your manifest"
calls "gh release upload" 0
calls "gh workflow" 0
no_publish

world "release.yml fails, then is run again"
run_json 25 push "v$V" failure >"$W/gh/runs/release.yml"
release "$ALL"
stops "release.yml ended failure"
calls "sesign" 0
run_json 25 push "v$V" success >"$W/gh/runs/release.yml"
release "publish 0.2.0\n"
ok
calls "gpg sign" 1
calls "make release-build" 1

world "a changed build is made again"
touch "$W/verify-fails"
release "$ALL"
echo other >"$W/home/.cache/serverdock-release/v$V/dist/serverdock-linux-amd64"
release "$ALL"
calls "make release-build" 2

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

world "a missing preflight job never publishes"
jq 'del(.jobs[] | select(.name == "agent (ubuntu-24.04, edge, fresh)"))' "$W/gh/jobs/30" >"$W/jobs" && cp "$W/jobs" "$W/gh/jobs/30"
release "$ALL"
stops "no green job"
no_publish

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

world "an always busy port ends after 3 re-runs"
busy_job "install (ubuntu-24.04, fresh)"
release '0.2.0\nrerun\nrerun\nrerun\n'
stops "after 3 re-runs"
calls "gh run rerun" 3
no_publish

world "a busy port beside a real failure is not run again"
busy_job "install (ubuntu-24.04, fresh)"
jq '(.jobs[] | select(.name == "agent (ubuntu-24.04, edge, fresh)") | .conclusion) = "failure"' "$W/gh/jobs/30" >"$W/jobs" && cp "$W/jobs" "$W/gh/jobs/30"
release "$ALL"
stops "the preflight ended failure"
calls "gh run rerun" 0
no_publish

world "another refused check beside the busy port is not run again"
busy_job "install (ubuntu-24.04, fresh)"
sed 's/13 ok, 0 warning, 1 refused/12 ok, 0 warning, 2 refused/' "$BUSY_LOG" >"$W/log" && cp "$W/log" "$BUSY_LOG"
release "$ALL"
stops "the preflight ended failure"
calls "gh run rerun" 0

world "an unreadable log is not run again"
busy_job "install (ubuntu-24.04, fresh)"
rm "$BUSY_LOG"
release "$ALL"
stops "cannot read the log"
calls "gh run rerun" 0
no_publish

world "a skipped server upgrade leg stops a final release"
skip_line "install (ubuntu-24.04-arm, upgrade)" "no earlier release: upgrade leg skipped"
release "$ALL"
stops "upgrade legs were skipped"
no_publish

world "a skipped agent upgrade leg stops a final release"
skip_line "agent (ubuntu-24.04, worker, upgrade)" "agent-legs: agent upgrade leg skipped: nothing to upgrade from."
release "$ALL"
stops "upgrade legs were skipped"
no_publish

world "a skipped leg does not stop an rc" 0.2.0-rc.1
skip_line "agent (ubuntu-24.04, worker, upgrade)" "agent-legs: agent upgrade leg skipped: nothing to upgrade from."
release '0.2.0-rc.1\npublish 0.2.0-rc.1\n'
ok
says "Upgrade legs skipped"
grep -q -e "^gh release edit .*--draft=false --prerelease" "$W/calls" || fail "the pre-release flag is not kept"

world "a changed asset never publishes"
touch "$W/gh/tamper"
release "$ALL"
stops "is not the file that was verified"
no_publish

world "an unexpected asset never publishes"
echo x >"$W/gh/assets/extra"
release "$ALL"
stops "does not belong there"
no_publish

world "a wrong confirmation never publishes, and resume repeats nothing"
release '0.2.0\nyes\n'
stops "you typed something else"
no_publish
release "publish 0.2.0\n"
ok
calls "gpg sign" 1
calls "sesign" 2
calls "gh release upload" 2
calls "gh workflow run release-preflight.yml" 1
calls "make release-build" 1
calls "gh release edit" 1

world "a red release-check is reported"
run_json 40 release "v$V" failure >"$W/gh/runs/release-check.yml"
release "$ALL"
stops "Marking a broken release"

world "one run at a time"
mkdir -p "$W/home/.cache/serverdock-release/lock"
release "$ALL"
stops "another release run"
[ -d "$W/home/.cache/serverdock-release/lock" ] || fail "the other run's lock was removed"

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
