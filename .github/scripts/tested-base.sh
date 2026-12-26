#!/bin/sh
# Print the commits that CI compares a change with, so that a push to a pull request runs the
# tests of what it changed and not of the whole pull request again:
#
#   BASE=<sha>          the newest earlier commit of the branch whose whole ci.yml run was green
#   BASE_<SUITE>=<sha>  the same for one long Docker suite, or the browser layouts: also a commit
#                       whose run was red elsewhere counts, when every job of this suite passed on it
#
# Where there is no such commit, and in any doubt, it is the pull request's base (or the previous
# head of a push), which means everything the pull request changes is tested.
#
# Why this is safe: a job that passed was run on that commit; a green run says that each job
# passed, or that nothing it checks had changed since such a commit. The comparison goes from
# there to the merge commit that is tested, so what `main` got since counts as changed too. A job
# that failed, was cancelled or was skipped proves nothing. Only runs of pull requests into the
# same branch count (the run's name says it, see `run-name` in ci.yml): what a pull request into
# another branch changes is only part of it. The commit under test is never its own base, so a
# re-run tests again. The required checks go by BASE alone.
#
# Inputs (environment only, never interpolated into shell by the workflow):
#   EVENT     github.event_name
#   BASE      pull request base sha, or push "before"
#   AFTER     the pull request's head sha
#   HEAD_REF  github.head_ref, BASE_REF  github.base_ref (untrusted text: only ever one argument)
#   WORKFLOW  another workflow's file name, for its own runs: then only the line BASE (ci.yml)
#   GH_TOKEN and GITHUB_REPOSITORY (used by gh)
# Output: the lines above on stdout, the reason on stderr.
set -uf

# suite, and the names of its jobs in ci.yml as an extended regular expression, with their number
WORKFLOW=${WORKFLOW:-ci.yml}
SUITES='KILL REMOTE PACKAGES DB ADOPT MOVES LAYOUTS'
[ "$WORKFLOW" = ci.yml ] || SUITES=
jobs_of() {
	case $1 in
	KILL) echo '1 integration \(kill\)' ;;
	REMOTE) echo '1 integration \(remote\)' ;;
	PACKAGES) echo '1 integration-packages' ;;
	DB) echo '1 integration-db' ;;
	ADOPT) echo '1 integration-adopt' ;;
	MOVES) echo '2 integration-moves-(kill|servers)' ;;
	LAYOUTS) echo '7 e2e|e2e-ui \([0-9]+\)' ;; # e2e is red after too many flaky tests, which leave the shards green
	esac
}

base=${BASE:-}
finish() { # reason
	printf '%s\n' "$1" >&2
	printf 'BASE=%s\n' "$base"
	for s in $SUITES; do
		eval "v=\${found_$s:-\$base}"
		printf 'BASE_%s=%s\n' "$s" "$v"
		[ "$v" = "$base" ] || printf '%s passed on %s\n' "$s" "$v" >&2
	done
	exit 0
}

[ "${EVENT:-}" = pull_request ] || finish "not a pull request: compared with $base"
[ -n "${AFTER:-}" ] && [ -n "${HEAD_REF:-}" ] && [ -n "${BASE_REF:-}" ] || finish "a name is missing: compared with $base"
repo="repos/${GITHUB_REPOSITORY:-}"
export INTO="into $BASE_REF: "
runs=$(gh api -X GET "$repo/actions/workflows/$WORKFLOW/runs" -f event=pull_request -f status=completed \
	-f branch="$HEAD_REF" -f per_page=50 \
	--jq '.workflow_runs[] | select(.display_title | startswith(env.INTO)) | "\(.id) \(.head_sha) \(.conclusion)"' 2>/dev/null) ||
	finish "the earlier runs could not be read: compared with $base"

asked=0
while read -r id sha conclusion; do
	case $id$sha in '' | *[!0-9a-f]*) continue ;; esac
	[ "${#sha}" = 40 ] && [ "$sha" != "$AFTER" ] || continue
	git cat-file -e "$sha^{commit}" 2>/dev/null || continue
	git merge-base --is-ancestor "$sha" "$AFTER" 2>/dev/null || continue
	if [ "$conclusion" = success ]; then
		base=$sha
		finish "compared with $sha, the last commit of this branch with a green run"
	fi
	# A red run: the suites that passed in it. Eight such runs are enough.
	asked=$((asked + 1))
	[ "$asked" -le 8 ] || continue
	passed=$(gh api "$repo/actions/runs/$id/jobs?per_page=100" --jq '.jobs[] | select(.conclusion == "success") | .name' 2>/dev/null </dev/null) || continue
	for s in $SUITES; do
		eval "[ -z \"\${found_$s:-}\" ]" || continue
		want=$(jobs_of "$s")
		n=$(printf '%s\n' "$passed" | grep -cxE "${want#* }")
		[ "$n" != "${want%% *}" ] || eval "found_$s=\$sha"
	done
done <<RUNS
$runs
RUNS
finish "no earlier green run of this branch into $BASE_REF: compared with $base"
