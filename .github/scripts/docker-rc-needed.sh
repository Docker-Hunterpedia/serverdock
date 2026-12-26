#!/bin/sh
# Decide whether the Docker RC integration job (ci.yml, `integration-rc`) runs
# (plan 0005 step 12). It runs:
#   - on the nightly schedule and on a manual dispatch (a CI schedule, not a product timer);
#   - on a push to a release branch (release/*).
# Never for a pull request or a push to main: the job takes about 50 minutes, repeats the
# integration tests on a moving target and is never a required check (a red RC is read at
# release time, not at merge time).
#
# Inputs (environment only, never interpolated into shell by the workflow):
#   EVENT     github.event_name
#   REF       github.ref (a push's branch, as refs/heads/<name>)
# Output: "docker_rc=true|false" and "docker_rc_reason=..." appended to $GITHUB_OUTPUT.
set -u

OUT=${GITHUB_OUTPUT:-/dev/stdout}

emit() { # docker_rc reason
	printf 'docker_rc=%s\ndocker_rc_reason=%s\n' "$1" "$2" >>"$OUT"
	exit 0
}

event=${EVENT:-}
case $event in
schedule | workflow_dispatch) emit true "scheduled or manual run" ;;
esac

case ${REF:-} in
refs/heads/release/*) [ "$event" = push ] && emit true "push to a release branch" ;;
esac

emit false "not a release branch or a scheduled run"
