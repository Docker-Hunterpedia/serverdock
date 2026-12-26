#!/bin/sh
# Print the commit that CI compares a change with. For a push to a pull request that is the
# newest earlier commit of the same branch on which the whole ci.yml run was green, so a push
# runs the tests of what it changed and not of the whole pull request again. In every other
# case, and in any doubt, it is BASE: the pull request's base, or the previous head of a push.
#
# Why this is safe: a green run says that each job passed, or that nothing it checks had changed
# since an earlier green run. The comparison goes from that commit to SHA, the merge commit that
# is tested, so what `main` got since counts as changed too. A red, cancelled or draft run is
# never a base. The commit under test itself is never its own base, so a re-run tests again.
#
# Inputs (environment only, never interpolated into shell by the workflow):
#   EVENT     github.event_name
#   BASE      pull request base sha, or push "before"
#   AFTER     the pull request's head sha
#   HEAD_REF  github.head_ref (a branch name, untrusted text: only ever one argument)
#   GH_TOKEN and GITHUB_REPOSITORY (used by gh)
# Output: one sha on stdout, the reason on stderr.
set -u

use() { # sha reason
	printf '%s\n' "$2" >&2
	printf '%s\n' "$1"
	exit 0
}

base=${BASE:-}
[ "${EVENT:-}" = pull_request ] || use "$base" "not a pull request: compared with $base"
[ -n "${AFTER:-}" ] && [ -n "${HEAD_REF:-}" ] || use "$base" "no head commit or branch: compared with the base"

green=$(gh api -X GET "repos/${GITHUB_REPOSITORY:-}/actions/workflows/ci.yml/runs" -f event=pull_request \
	-f status=success -f branch="$HEAD_REF" -f per_page=50 --jq '.workflow_runs[].head_sha' 2>/dev/null) ||
	use "$base" "the earlier runs could not be read: compared with the base"

for sha in $green; do
	case $sha in *[!0-9a-f]*) continue ;; esac
	[ "${#sha}" = 40 ] && [ "$sha" != "$AFTER" ] || continue
	git cat-file -e "$sha^{commit}" 2>/dev/null || continue
	git merge-base --is-ancestor "$sha" "$AFTER" 2>/dev/null || continue
	use "$sha" "compared with $sha, the last commit of this branch with a green run"
done
use "$base" "no earlier green run of this branch: compared with the base"
