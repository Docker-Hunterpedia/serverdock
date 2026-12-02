#!/bin/sh
# Decide whether the Docker RC integration job (ci.yml, `integration-rc`) runs
# (plan 0005 step 12). It runs:
#   - on the nightly schedule and on a manual dispatch (a CI schedule, not a product timer);
#   - on a push to a release branch (release/*), and on a pull request that targets one;
#   - on a pull request that changes the Docker client (internal/agent/dockerapi), the
#     agent's ops (internal/agentops), or the Docker CI itself (the job's workflow and
#     this script).
# It never runs for anything else: the RC engine is a moving target, and its job is not
# a required check (a red RC is read at release time, not at merge time).
#
# Inputs (environment only, never interpolated into shell by the workflow):
#   EVENT     github.event_name
#   REF       github.ref (a push's branch, as refs/heads/<name>)
#   BASE_REF  github.base_ref (a pull request's target branch name; empty otherwise)
#   BASE      pull request base sha, or push "before"
#   SHA       github.sha (the commit that is checked out)
# Output: "docker_rc=true|false" and "docker_rc_reason=..." appended to $GITHUB_OUTPUT.
#
# Like ci-scope.sh it uses git pathspecs and exit codes, never parsed path text, and
# any doubt (an unknown base, a git error) means "run it": running the RC too often
# costs minutes, never a merge.
set -u

ZERO=0000000000000000000000000000000000000000
OUT=${GITHUB_OUTPUT:-/dev/stdout}

emit() { # docker_rc reason
	printf 'docker_rc=%s\ndocker_rc_reason=%s\n' "$1" "$2" >>"$OUT"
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
has_commit "$base" || emit true "unknown base: running the RC"

if git diff --quiet "$base" "$head" -- internal/agent/dockerapi internal/agentops \
	.github/workflows/ci.yml .github/scripts/docker-rc-needed.sh .github/scripts/docker-rc-needed_test.sh; then
	status=$?
else
	status=$?
fi
case $status in
0) emit false "no Docker path changed" ;;
1) emit true "the Docker client, the agent ops or the Docker CI changed" ;;
*) emit true "git diff failed: running the RC" ;;
esac
