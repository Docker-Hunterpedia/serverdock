#!/bin/bash
# Tests for busy-port-rerun.sh with a gh of its own that answers from files. Run: .github/scripts/busy-port-rerun_test.sh
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
step=$(sed -n 's/^step="\(.*\)" #.*/\1/p' "$here/busy-port-rerun.sh")
grep -qxF "      - name: $step" "$here/../workflows/install-e2e.yml" || { echo "install-e2e.yml has no step '$step'" >&2; exit 1; }

# The fake gh: attempt N of run 7 is described by $tmp/jobsN; a POST moves on to the next attempt.
mkdir "$tmp/bin"
cat >"$tmp/bin/gh" <<'G'
#!/bin/bash
set -euo pipefail
n=$(cat "$T/attempt") args="$*" filter=""
while [ $# -gt 0 ]; do [ "$1" = --jq ] && filter=$2; shift; done
case "$args" in
*"-X POST"*"/actions/runs/7/rerun-failed-jobs"*) echo $((n + 1)) >"$T/attempt"; echo rerun >>"$T/posts"; exit ;;
*"/actions/workflows/5/runs"*) body="{\"workflow_runs\":[{\"id\":$(cat "$T/newest")}]}" ;;
*"/actions/runs/7/jobs"*) body=$(cat "$T/jobs$n") ;;
*"/actions/runs/7 "*)
	c=$(cat "$T/conclusion$n" 2>/dev/null || { jq -e '[.jobs[].conclusion] | all(. == "success" or . == "skipped")' "$T/jobs$n" >/dev/null && echo success || echo failure; })
	body="{\"status\":\"completed\",\"conclusion\":\"$c\",\"run_attempt\":$n,\"workflow_id\":5,\"event\":\"pull_request\",\"head_branch\":\"b\"}" ;;
*) echo "unexpected: $args" >&2; exit 1 ;;
esac
jq -r "$filter" <<<"$body"
G
chmod +x "$tmp/bin/gh"

job() { printf '{"name":"%s","conclusion":"%s","steps":[{"name":"first","conclusion":"success"},{"name":"%s","conclusion":"%s"}]}' "$1" "$2" "$3" "$2"; }
busy=$(job "scenario a" failure "$step") good=$(job "scenario b" success "run the scenario")
real=$(job "scenario c" failure "run the scenario") stopped=$(job "scenario d" cancelled "run the scenario")
lost='{"name":"scenario e","conclusion":"failure","steps":[]}'
set_jobs() { printf '{"total_count":%s,"jobs":[%s]}' "${3:-$(jq -s length <<<"$2")}" "$(jq -sc '.[]' <<<"$2" | paste -sd,)" >"$tmp/jobs$1"; }
fails=0
# check NAME WANT_RERUNS WANT_TEXT
check() {
	rm -f "$tmp/posts"; echo 1 >"$tmp/attempt"; touch "$tmp/posts"
	out=$(PATH="$tmp/bin:$PATH" T=$tmp GITHUB_REPOSITORY=o/r POLL=0 timeout 20 "$here/busy-port-rerun.sh" 7 2>&1) || { echo "FAIL $1: exit $?"; fails=1; }
	got=$(wc -l <"$tmp/posts")
	if [ "$got" != "$2" ] || ! grep -qF "$3" <<<"$out"; then
		printf 'FAIL %s: %s re-runs, want %s with "%s":\n%s\n' "$1" "$got" "$2" "$3" "$out"; fails=1
	fi
	rm -f "$tmp"/conclusion*; echo 7 >"$tmp/newest"
}
echo 7 >"$tmp/newest"

set_jobs 1 "$busy $good"; set_jobs 2 "$good $good"; set_jobs 3 "$good"; set_jobs 4 "$good"
check "one busy port" 1 "completed/success: nothing to do"
set_jobs 2 "$busy $good"; set_jobs 3 "$busy $good"; set_jobs 4 "$busy $good"
check "always busy ends after 3" 3 "after 3 more attempts: failure"
set_jobs 2 "$real $good"
check "a real failure in the second attempt" 1 "scenario c: run the scenario"
for bad in "$real" "$stopped" "$lost"; do
	set_jobs 1 "$busy $bad $good"
	check "busy and another failure" 0 "nothing is run again"
done
set_jobs 1 "$real $good"
check "a real failure" 0 "scenario c: run the scenario"
set_jobs 1 "$busy" 101
check "more jobs than one answer holds" 0 "cannot be told"
set_jobs 1 "$busy"; echo 8 >"$tmp/newest"
check "a newer run" 0 "a newer run (8)"
echo cancelled >"$tmp/conclusion1"
check "a cancelled run" 0 "completed/cancelled"
if "$here/busy-port-rerun.sh" "7; true" 2>/dev/null; then echo "FAIL: takes a run id that is no number"; fails=1; fi

[ "$fails" = 0 ] && echo "busy-port-rerun: all passed"
exit "$fails"
