#!/bin/sh
# Decide whether the database upgrade tests (ci.yml, `integration-db-upgrades`) run (plan
# 0042). They take about half an hour, so not every pull request with Go changes runs them:
#   - on the nightly schedule and on a manual dispatch;
#   - on a push to a release branch (release/*), and on a pull request that targets one;
#   - on a pull request that changes code an upgrade goes through, or this CI.
#
# Inputs (environment only, never interpolated into shell by the workflow):
#   EVENT     github.event_name
#   REF       github.ref (a push's branch, as refs/heads/<name>)
#   BASE_REF  github.base_ref (a pull request's target branch name; empty otherwise)
#   BASE      pull request base sha, or push "before"
#   SHA       github.sha (the commit that is checked out)
# Output: "upgrades=true|false" and "upgrades_reason=..." appended to $GITHUB_OUTPUT.
#
# Like docker-rc-needed.sh it uses git pathspecs and exit codes, never parsed path text, and
# any doubt (an unknown base, a git error) means "run it".
set -u

ZERO=0000000000000000000000000000000000000000
OUT=${GITHUB_OUTPUT:-/dev/stdout}

emit() { # upgrades reason
	printf 'upgrades=%s\nupgrades_reason=%s\n' "$1" "$2" >>"$OUT"
	exit 0
}

has_commit() {
	[ -n "$1" ] && [ "$1" != "$ZERO" ] && git cat-file -e "$1^{commit}" 2>/dev/null
}

event=${EVENT:-}
case $event in
schedule | workflow_dispatch) emit true "scheduled or manual run" ;;
esac

case ${REF:-} in
refs/heads/release/*) [ "$event" = push ] && emit true "push to a release branch" ;;
esac
case ${BASE_REF:-} in
release/*) emit true "pull request into a release branch" ;;
esac

# Any other push (main) does not run it: the pull request ran it, and the nightly run covers main.
[ "$event" = pull_request ] || emit false "not a pull request, a release branch or a scheduled run"

base=${BASE:-}
head=${SHA:-HEAD}
has_commit "$base" || emit true "unknown base: running the upgrades"

if git diff --quiet "$base" "$head" -- internal/databases internal/backup internal/localops internal/volumes internal/explorer \
	internal/statebackup internal/deploy internal/agentops internal/agent/dockerapi internal/policy \
	':(glob)cmd/serverdock/dbupgrade*' ':(glob)cmd/serverdock/wire_*' \
	.github/workflows/ci.yml .github/scripts/upgrades-needed.sh .github/scripts/upgrades-needed_test.sh; then
	status=$?
else
	status=$?
fi
case $status in
0) emit false "no upgrade path changed" ;;
1) emit true "code an upgrade goes through, or its CI, changed" ;;
*) emit true "git diff failed: running the upgrades" ;;
esac
