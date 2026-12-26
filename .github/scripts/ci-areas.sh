#!/bin/sh
# Decide which of the long Docker suites of ci.yml, and how many browser layouts, a change needs.
#
# Every suite runs when anything changed that is not known to be without effect on it: each list
# below names what a suite does NOT need. So a new package counts for every suite until someone
# says otherwise, and a wrong line here can only let a fault through to the next full run: every
# push to main and to release/**, the nightly run and the label ci:full run all of it.
#
# Inputs (environment only, never interpolated into shell by the workflow):
#   EVENT  github.event_name
#   BASE   the commit to compare with, and BASE_KILL, BASE_REMOTE, BASE_PACKAGES, BASE_DB, BASE_ADOPT,
#          BASE_MOVES, BASE_LAYOUTS: the same for one suite, else BASE (tested-base.sh)
#   SHA    github.sha (the commit that is checked out)
# Output, appended to $GITHUB_OUTPUT:
#   parts=["kill","remote"]  the parts of the job `integration`, [] for none
#   packages, db, adopt, moves = true|false  the jobs integration-packages, -db, -adopt, -moves*
#   layouts=all|two          e2e-ui: every layout, or the desktop and the 320 px phone
#   areas=...                one line for the summary
set -uf # -f: the path patterns below are for git, never for the shell

ZERO=0000000000000000000000000000000000000000
OUT=${GITHUB_OUTPUT:-/dev/stdout}

emit() { # kill remote packages db adopt moves layouts reason
	case $1$2 in
	truetrue) parts='["kill","remote"]' ;;
	truefalse) parts='["kill"]' ;;
	falsetrue) parts='["remote"]' ;;
	*) parts='[]' ;;
	esac
	{
		printf 'parts=%s\npackages=%s\ndb=%s\nadopt=%s\nmoves=%s\nlayouts=%s\n' "$parts" "$3" "$4" "$5" "$6" "$7"
		printf 'areas=integration %s, packages %s, db %s, adopt %s, moves %s, layouts %s (%s)\n' "$parts" "$3" "$4" "$5" "$6" "$7" "$8"
	} >>"$OUT"
	exit 0
}
all() { emit true true true true true true all "$1"; }

# No Docker suite: packages whose own tests are the check.
NONE='changes c1proof e2e hostupdate installscript installsteps mcp templates'
# Used by internal/deploy, so they count for `packages` only: no other suite is about them
# (alerts are read in two of them).
SIDE='cfanalytics cfranges ciworkflow notify release'
# What each suite does not need besides. `packages` is checked against the import graph by ci-areas_test.sh.
KILL="$SIDE alerts adopt agentcmd agentupgrade compose dockerview edgepolicy hub pki previews shield tunnel"
# (compose is not left out of REMOTE: the preview made from a Compose file is one of its tests.)
REMOTE="$SIDE adopt dockerview shield siteops tunnel uparchive uploads"
PACKAGES='agentcmd agentupgrade api appcli dockerview sdnotify settingssum testpebble tunnel update volumes'
DB="$SIDE alerts adopt agentcmd agentupgrade compose dockerview hub pki shield siteops uparchive uploads"
MOVES="$SIDE alerts adopt compose databases dockerview previews shield siteops tunnel uparchive uploads"
ADOPT="$SIDE agentcmd agentupgrade dockerview hub pki previews shield siteops tunnel uparchive uploads"
case ${1:-} in
list) # for the test: the packages a suite leaves out
	eval "printf '%s\n' \$NONE \$$2"
	exit 0
	;;
esac

base=${BASE:-}
head=${SHA:-HEAD}
[ "${EVENT:-}" = pull_request ] || all "every push to a branch of its own, scheduled and manual run is a full one"
[ -n "$base" ] && [ "$base" != "$ZERO" ] && git cat-file -e "$base^{commit}" 2>/dev/null || all "unknown base"
top=$(git rev-parse --show-toplevel) && cd "$top" || all "no repository"

# from <suite>: the commit to compare with for it.
from() { eval "printf '%s\n' \"\${BASE_$1:-\$base}\""; }

# everything <base>: the workflow, the scripts it runs or the modules changed since, or git failed.
everything() {
	! git diff --quiet "$1" "$head" -- .github/workflows/ci.yml .github/scripts go.mod go.sum \
		':(exclude,glob).github/scripts/*_test.sh' ':(exclude,glob).github/scripts/templates-*' \
		':(exclude).github/scripts/vulnfilter' 2>/dev/null
}

# test_for <base> <suite>: "true" when a changed test file is one the suite may run or use: it has
# the build tag integration, or a tagged test of its folder uses a name that it declares. The unit
# tests run in go-test.
test_for() {
	git -c core.quotePath=false diff --name-only --diff-filter=d "$1" "$head" -- ':(glob)**/*_test.go' | while IFS= read -r f; do
		case $f:$2 in
		internal/deploy/reconciler_integration_test.go:KILL) ;; # the restart of Docker is a step of that part
		cmd/*:PACKAGES | internal/*:KILL | internal/*:REMOTE | internal/*:ADOPT | internal/*:MOVES) continue ;;
		cmd/* | internal/localops/*:DB | internal/tunnel/*:DB | internal/databases/*:DB | internal/backup/*) ;;
		internal/localops/* | internal/tunnel/* | internal/databases/* | *:DB) continue ;;
		esac
		text=$(git show "$head:$f" 2>/dev/null) || { echo true && break; }
		if printf '%s\n' "$text" | head -40 | grep -qE '^//go:build .*integration'; then
			echo true && break
		fi
		printf '%s\n' "$text" | sed -nE 's/^func (\([^)]*\) )?([A-Za-z_][A-Za-z0-9_]*).*/\2/p
			s/^(type|var|const) ([A-Za-z_][A-Za-z0-9_]*).*/\2/p
			s/^	([A-Za-z_][A-Za-z0-9_]*)( [^:=]*)? = .*/\1/p' | grep -vE '^((Test|Fuzz|Benchmark).*|_)$' | sort -u >"$names"
		[ -s "$names" ] || continue
		# shellcheck disable=SC2046 # the names of Go files in one folder
		set -- "$1" "$2" $(git grep -lE '^//go:build .*integration' "$head" -- ":(glob)${f%/*}/*_test.go" | sed "s/^$head://")
		[ $# -gt 2 ] || continue
		b=$1 suite=$2
		shift 2
		if git grep -qwF -f "$names" "$head" -- "$@"; then
			echo true && break
		fi
		set -- "$b" "$suite"
	done
}
names=$(mktemp) || all "no temporary file"
trap 'rm -f "$names"' EXIT

# needs <suite> <packages it does not need>...: true when it has to run.
needs() {
	suite=$1 b=$(from "$1")
	shift
	skip=$*
	set -- ':(exclude)docs' ':(exclude,glob)**/*.md' ':(exclude)site' ':(exclude)web' ':(exclude).github' ':(exclude)build' ':(exclude,glob)**/*_test.go'
	for p in $NONE $skip; do set -- "$@" ":(exclude)internal/$p"; done
	if everything "$b" || ! git diff --quiet "$b" "$head" -- "$@" || [ -n "$(test_for "$b" "$suite")" ]; then echo true; else echo false; fi
}
# shellcheck disable=SC2086 # the lists are fixed words, split on purpose
{
	kill=$(needs KILL $KILL)
	remote=$(needs REMOTE $REMOTE)
	packages=$(needs PACKAGES $PACKAGES)
	db=$(needs DB $DB)
	adopt=$(needs ADOPT $ADOPT)
	moves=$(needs MOVES $MOVES)
}

# The app, its tests and the texts it embeds in every layout; for a change of the server alone, two.
layouts=two
b=$(from LAYOUTS)
if everything "$b" || ! git diff --quiet "$b" "$head" -- web ':(exclude,glob)**/*.md'; then layouts=all; fi
emit "$kill" "$remote" "$packages" "$db" "$adopt" "$moves" "$layouts" "compared with $(git rev-parse --short "$base")"
