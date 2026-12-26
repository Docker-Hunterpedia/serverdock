#!/bin/bash
# Runs the failed jobs of a finished install-e2e run again when every one of them stopped at the check for free
# ports: some GitHub machines run a program of GitHub's own on port 443, and a new attempt gets another machine.
# At most 3 times. One failure of any other kind, and nothing is run again: a real failure stays red.
#
#   busy-port-rerun.sh RUN_ID
#
# Needs gh with GH_TOKEN (actions: write) and GITHUB_REPOSITORY. POLL is the pause between two looks, in seconds.
set -euo pipefail

if [[ ! "${1:-}" =~ ^[0-9]+$ ]]; then
	echo "usage: busy-port-rerun.sh RUN_ID" >&2
	exit 2
fi
id=$1 repo=repos/$GITHUB_REPOSITORY poll=${POLL:-60}
step="ports 80 and 443 are free on this machine" # its name in install-e2e.yml; the test compares them
api() { gh api "$@"; }

for try in 1 2 3; do
	IFS=$'\t' read -r status conclusion attempt workflow event branch < <(api "$repo/actions/runs/$id" \
		--jq '[.status, .conclusion // "none", .run_attempt, .workflow_id, .event, .head_branch // ""] | @tsv')
	if [ "$status/$conclusion" != completed/failure ]; then
		echo "run $id is $status/$conclusion: nothing to do"
		exit 0
	fi

	# A pull request's runs cancel each other: running an old one again would stop the newer one.
	newest=$(api -X GET "$repo/actions/workflows/$workflow/runs" -f branch="$branch" -f event="$event" -f per_page=1 --jq '.workflow_runs[0].id')
	if [ "$newest" != "$id" ]; then
		echo "a newer run ($newest) exists: this one stays as it is"
		exit 0
	fi

	jobs=$(api "$repo/actions/runs/$id/jobs?filter=latest&per_page=100" --jq \
		'if .total_count > (.jobs | length) then "MORE" else (.jobs[] | select(.conclusion | IN("success", "skipped", "neutral") | not)
		| [.name, ([.steps[] | select(.conclusion != "success" and .conclusion != "skipped") | .name] | join("|"))] | @tsv) end')
	if [ -z "$jobs" ] || [ "$jobs" = MORE ]; then
		echo "the failed jobs of run $id cannot be told: nothing is run again"
		exit 0
	fi
	other=$(awk -F'\t' -v s="$step" '$2 != s { print $1 ": " ($2 == "" ? "no failed step" : $2) }' <<<"$jobs")
	if [ -n "$other" ]; then
		printf 'not only busy ports, so nothing is run again:\n%s\n' "$other"
		exit 0
	fi

	echo "again, $try of 3: $(wc -l <<<"$jobs") job(s) got a machine with a busy port"
	api -X POST "$repo/actions/runs/$id/rerun-failed-jobs" >/dev/null
	# The old attempt can still be shown for a moment, so wait for a later one that is finished.
	until [ "$(api "$repo/actions/runs/$id" --jq "(.run_attempt > $attempt and .status == \"completed\")")" = true ]; do
		sleep "$poll"
	done
done
echo "run $id after 3 more attempts: $(api "$repo/actions/runs/$id" --jq .conclusion)"
