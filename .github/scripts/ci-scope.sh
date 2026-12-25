#!/bin/sh
# Decide which parts of ci.yml a change needs (the bench has its own script,
# bench-needed.sh). Two answers:
#
#   go   Go code, module files, workflows, CI scripts, bench files, or a repo
#        file Go embeds or a Go test reads (docs/security.md, docs/api/,
#        web/dist/). Runs lint, go-test (gate: lint-test), build and integration.
#   web  The web app (web/), the API description its types come from
#        (docs/api/), the committed screenshots and their script, or anything
#        that sets go (e2e runs the real binary). Runs web and the e2e jobs.
#
# EVERY path outside the Go tree that a //go:embed or a Go test reads must be
# listed in GO_READS below; anything else under docs/, site/ or web/ is not Go.
#
# Docs, Markdown, CODEOWNERS and the public website (site/) set neither.
#
# Inputs (environment only, never interpolated into shell by the workflow):
#   BASE  pull request base sha, or push "before"
#   SHA   github.sha (the commit that is checked out)
# Output: "go=true|false", "web=true|false" and "scope=..." appended to
# $GITHUB_OUTPUT.
#
# Like bench-needed.sh it uses git pathspecs and exit codes, never parsed path
# text, and any doubt (unknown base, git error) means "run it".
set -u

ZERO=0000000000000000000000000000000000000000
OUT=${GITHUB_OUTPUT:-/dev/stdout}

emit() { # go web scope
	printf 'go=%s\nweb=%s\nscope=%s\n' "$1" "$2" "$3" >>"$OUT"
	exit 0
}

has_commit() {
	[ -n "$1" ] && [ "$1" != "$ZERO" ] && git cat-file -e "$1^{commit}" 2>/dev/null
}

GO_READS='docs/security.md docs/security-unattended.md docs/compose-support.md docs/api/ web/dist/ web/.nvmrc web/package.json web/vite.config.ts'
WEB_READS='web/ docs/api/ site/public/screens/ site/scripts/screens.mjs'

base=${BASE:-}
head=${SHA:-HEAD}
has_commit "$base" || emit true true "unknown base: running everything"

go=false
# A .go file anywhere (docs/ and site/ included), a file a Go test reads, or
# any path outside docs/, *.md, CODEOWNERS, site/ and web/.
# shellcheck disable=SC2086 # the lists are fixed words, split on purpose
if ! git diff --quiet "$base" "$head" -- ':(glob)**/*.go' $GO_READS; then
	go=true
elif ! git diff --quiet "$base" "$head" -- ':(exclude)docs' ':(exclude,glob)**/*.md' \
	':(exclude).github/CODEOWNERS' ':(exclude)site/' ':(exclude)web/'; then
	go=true
fi

web=$go
# shellcheck disable=SC2086
if [ "$web" = false ] && ! git diff --quiet "$base" "$head" -- $WEB_READS ':(exclude,glob)**/*.md'; then
	web=true
fi

if [ "$go" = true ]; then
	emit true true "Go, CI or test-read files changed"
elif [ "$web" = true ]; then
	emit false true "web app changed, no Go changes"
fi
emit false false "docs, Markdown or site/ only"
