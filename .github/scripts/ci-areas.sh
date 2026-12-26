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
#   BASE   the commit to compare with (tested-base.sh)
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
# Used by internal/deploy, so they count for `packages` only: no other suite is about them.
SIDE='alerts cfanalytics cfranges ciworkflow notify release'
# What each suite does not need besides. `packages` is checked against the import graph by ci-areas_test.sh.
KILL="$SIDE adopt agentcmd agentupgrade compose dockerview edgepolicy hub pki portca previews shield tunnel"
REMOTE="$SIDE adopt compose dockerview shield siteops tunnel uparchive uploads"
PACKAGES='agentcmd agentupgrade api appcli dockerview sdnotify settingssum testpebble tunnel update volumes'
DB="$SIDE adopt agentcmd agentupgrade compose dockerview hub pki shield siteops uparchive uploads"
MOVES="$SIDE adopt compose databases dockerview previews shield siteops tunnel uparchive uploads"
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

# The workflow, the scripts it runs and the modules: everything.
git diff --quiet "$base" "$head" -- .github/workflows/ci.yml .github/scripts go.mod go.sum \
	':(exclude,glob).github/scripts/*_test.sh' ':(exclude,glob).github/scripts/templates-*' ':(exclude).github/scripts/vulnfilter' || all "the workflow, its scripts or the modules changed"

# A changed test counts for the suites that may run it, and only when it is a Docker test (its first
# lines name the build tag integration): cmdtest for the suites of the real program, dbtest for the
# database packages, pkgtest for the others. The unit tests run in go-test.
cmdtest=false dbtest=false pkgtest=false
while IFS= read -r f; do
	git show "$head:$f" 2>/dev/null | head -40 | grep -qE '^//go:build .*integration' || continue
	case $f in
	cmd/*) cmdtest=true ;;
	internal/localops/* | internal/tunnel/* | internal/databases/*) dbtest=true ;;
	internal/backup/*) dbtest=true pkgtest=true ;;
	*) pkgtest=true ;;
	esac
done <<LIST
$(git -c core.quotePath=false diff --name-only --diff-filter=d "$base" "$head" -- ':(glob)**/*_test.go')
LIST

# needs <packages it does not need>...: true when anything else changed, tests aside.
needs() {
	skip=$*
	set -- ':(exclude)docs' ':(exclude,glob)**/*.md' ':(exclude)site' ':(exclude)web' ':(exclude).github' ':(exclude)build' ':(exclude,glob)**/*_test.go'
	for p in $NONE $skip; do set -- "$@" ":(exclude)internal/$p"; done
	if git diff --quiet "$base" "$head" -- "$@"; then echo false; else echo true; fi
}
# shellcheck disable=SC2086 # the lists are fixed words, split on purpose
{
	kill=$cmdtest remote=$cmdtest moves=$cmdtest adopt=$cmdtest db=$dbtest packages=$pkgtest
	[ "$cmdtest" = false ] || db=true
	[ "$kill" = true ] || kill=$(needs $KILL)
	[ "$remote" = true ] || remote=$(needs $REMOTE)
	[ "$moves" = true ] || moves=$(needs $MOVES)
	[ "$packages" = true ] || packages=$(needs $PACKAGES)
	[ "$db" = true ] || db=$(needs $DB)
	[ "$adopt" = true ] || adopt=$(needs $ADOPT)
}

# The app, its tests and the texts it embeds in every layout; for a change of the server alone, two.
layouts=two
git diff --quiet "$base" "$head" -- web ':(exclude,glob)**/*.md' || layouts=all
emit "$kill" "$remote" "$packages" "$db" "$adopt" "$moves" "$layouts" "compared with $(git rev-parse --short "$base")"
