#!/bin/sh
# Decide whether the kill tests of moving an app between servers (ci.yml,
# `integration-moves-kill` and `integration-moves-servers`, plan 0046) run. They run:
#   - on the nightly schedule and on a manual dispatch;
#   - on a push to a release branch (release/*), and on a pull request that targets one;
#   - on a pull request that changes something the tests pass through: the program's main
#     package, what deploys, moves, enrols and talks to a server, the store and its
#     migrations, the test helpers, the modules, or the jobs themselves.
# Any other push (main) does not run them: the pull request did, and the nightly run does.
#
# Inputs (environment only, never interpolated into shell by the workflow):
#   EVENT     github.event_name
#   REF       github.ref (a push's branch, as refs/heads/<name>)
#   BASE_REF  github.base_ref (a pull request's target branch name; empty otherwise)
#   BASE      pull request base sha, or push "before"
#   SHA       github.sha (the commit that is checked out)
# Output: "moves=true|false" and "moves_reason=..." appended to $GITHUB_OUTPUT.
#
# Like docker-rc-needed.sh it uses git pathspecs and exit codes, never parsed path text,
# and any doubt (an unknown base, a git error) means "run them".
set -u

ZERO=0000000000000000000000000000000000000000
OUT=${GITHUB_OUTPUT:-/dev/stdout}

emit() { # moves reason
	printf 'moves=%s\nmoves_reason=%s\n' "$1" "$2" >>"$OUT"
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

[ "$event" = pull_request ] || emit false "not a pull request, a release branch or a scheduled run"

base=${BASE:-}
head=${SHA:-HEAD}
has_commit "$base" || emit true "unknown base: running the move tests"

if git diff --quiet "$base" "$head" -- \
	cmd/serverdock go.mod go.sum \
	internal/actions internal/api internal/auth internal/deploy internal/jobs internal/servers internal/hub internal/pki \
	internal/agent internal/agentcmd internal/agentops internal/agentupgrade internal/localops \
	internal/policy internal/netpolicy internal/proxyspec internal/domains internal/domainstore \
	internal/statebackup internal/store internal/testbin internal/testpebble \
	.github/workflows/ci.yml .github/scripts/moves-needed.sh .github/scripts/moves-needed_test.sh .github/scripts/pass-check.sh; then
	status=$?
else
	status=$?
fi
case $status in
0) emit false "nothing the move tests pass through changed" ;;
1) emit true "something the move tests pass through changed" ;;
*) emit true "git diff failed: running the move tests" ;;
esac
