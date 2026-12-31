#!/usr/bin/env bash
# The one-command release: make release VERSION=X.Y.Z [CHECK=1] (RELEASING.md, "The one command").
# It does steps 1 to 6 of the runbook and leaves to the person: reading the changes, the tag key's
# passphrase, the approval on GitHub in the browser, Touch ID for each signature and the final word.
#
# It keeps no state of its own: every step looks at git, GitHub and the files first, so running the same
# command again continues. It must run with macOS's bash 3.2.
#
# A rule for changes here: bash switches `set -e` off inside a function called from a condition, so every
# check says what happens when it fails (`|| die`), and never relies on `set -e`.
set -euo pipefail

SLUG=Docker-Hunterpedia/serverdock
REPO_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

POLL_SECONDS=25
CI_LIMIT=7200
RELEASE_LIMIT=7200
PREFLIGHT_LIMIT=5400
CHECK_LIMIT=5400

MANIFESTS="serverdock-release.txt serverdock-agent-release.txt"
# The text of the update dialog (plan 0054). The build writes it only when CHANGELOG.md has a part for it;
# when it did, it is signed, uploaded and checked like the manifests.
NEWS=serverdock-news.txt
# The assets that must be on the draft, byte for byte as they are here.
VERIFIED_ASSETS="serverdock-linux-amd64 serverdock-linux-arm64 serverdock-agent-linux-amd64 serverdock-agent-linux-arm64 install.sh docker.asc serverdock-release.txt serverdock-agent-release.txt serverdock-release.txt.sig serverdock-agent-release.txt.sig"
# The other assets a draft may hold. Anything else stops the release.
OTHER_ASSETS="SHA256SUMS source-commit.txt NOTICE sbom.cdx.json bench.txt"

# Everything from git or GitHub goes through this before it reaches the terminal (commit subjects, names,
# logs): an escape or a carriage return could rewrite what the person reads.
clean() { LC_ALL=C tr -c '\11\12\40-\176' '?'; }
say() { printf '%s\n' "$*" | clean; }
step() { printf '\n== %s\n' "$*" | clean; }
die() {
	printf '%s\n' "release: STOPPED: $*" | clean >&2
	exit 1
}
pause() { sleep "$POLL_SECONDS"; }
have_terminal() { [ -t 0 ] && [ -t 1 ]; }
origin_url() { git -C "$REPO_DIR" remote get-url "$@" origin; }
g() { git -C "$REPO_DIR" "$@"; }
sha256_of() { openssl dgst -sha256 -r "$1" | awk '{ print $1 }'; }
# signed_files: what gets a signature. Your build decides about the news file, never the draft.
signed_files() {
	printf '%s' "$MANIFESTS"
	if [ -f "$CLONE/dist/$NEWS" ]; then printf ' %s' "$NEWS"; fi
}
is_final() { case $VERSION in *-*) return 1 ;; *) return 0 ;; esac; }

# ask_exact PROMPT ANSWER: goes on only when the person types exactly ANSWER.
ask_exact() {
	local answer=""
	say "$1"
	printf 'Type exactly "%s" to go on (anything else stops): ' "$2"
	read -r answer || die "no answer. Nothing was changed by this question; run the same command again."
	[ "$answer" = "$2" ] || die "you typed something else. Run the same command again when you are ready."
}

# ---- step 1: preconditions ----

preconditions() {
	step "Checking this machine"
	if [ "$CHECK_ONLY" = 0 ]; then
		have_terminal || die "this needs you at the keyboard: run it in your normal terminal."
	fi
	local t url
	for t in git gh jq go docker openssl gpg make; do
		command -v "$t" >/dev/null 2>&1 || die "$t is not installed."
	done
	docker info >/dev/null 2>&1 || die "Docker does not answer. Start Docker, then run this again."
	gh auth status >/dev/null 2>&1 || die "gh is not signed in. Run: gh auth login"
	for url in "$(origin_url)" "$(origin_url --push)"; do
		url=${url%.git}
		case $url in
		"https://github.com/$SLUG" | "git@github.com:$SLUG" | "ssh://git@github.com/$SLUG") ;;
		*) die "the origin of this repository is not $SLUG." ;;
		esac
	done
	# Any spelling: the Mac's disk does not tell Bin/sesign from bin/sesign.
	if g ls-files --error-unmatch -- ':(icase)bin' >/dev/null 2>&1; then
		die "bin/ holds a tracked file, so a commit can replace the program that signs. Do not go on; find out who added it."
	fi
	[ -x "$REPO_DIR/bin/sesign" ] || die "bin/sesign is missing. Build it as RELEASING.md says (\"current: your Mac's Secure Enclave\")."
	[ -f "$HOME/.serverdock-release/current.sekey" ] || die "$HOME/.serverdock-release/current.sekey is missing. See RELEASING.md (\"current: your Mac's Secure Enclave\")."
}

take_lock() {
	mkdir -p "$CACHE"
	mkdir "$CACHE/lock" 2>/dev/null || die "another release run holds $CACHE/lock. If none is running, remove it: rmdir '$CACHE/lock'"
	LOCK_HELD=1
}

cleanup() {
	if [ -n "${TICKER:-}" ]; then kill "$TICKER" 2>/dev/null || true; fi
	if [ "${LOCK_HELD:-0}" = 1 ]; then rmdir "$CACHE/lock" 2>/dev/null || true; fi
	if [ -n "${TMP:-}" ]; then rm -rf "$TMP"; fi
}

# ---- step 2: the commit ----

# remote_tags: the tags on origin, "<object> <ref>" per line, into $TMP/remote-tags.
remote_tags() {
	local i
	for i in 1 2 3; do
		if g ls-remote --tags origin >"$TMP/remote-tags" 2>"$TMP/git.err"; then return 0; fi
		pause
	done
	clean <"$TMP/git.err" >&2
	die "cannot read the tags of origin (tried $i times). Check the network and run this again."
}

remote_ref() { awk -v r="$1" '$2 == r { print $1 }' "$TMP/remote-tags"; }

how_to_update_main() {
	say "Update your local main, then run this again:"
	say "  git -C '$REPO_DIR' switch main && git -C '$REPO_DIR' pull --ff-only"
}

# find_commit sets COMMIT, LOCAL_TAG and REMOTE_TAG (tag object ids, empty when there is none).
find_commit() {
	step "Finding the commit to release"
	local main peeled
	g fetch --quiet --no-tags origin +refs/heads/main:refs/remotes/origin/main 2>&1 | clean >&2 || die "git fetch origin main failed."
	remote_tags
	REMOTE_TAG=$(remote_ref "refs/tags/$TAG")
	peeled=$(remote_ref "refs/tags/$TAG^{}")
	LOCAL_TAG=$(g rev-parse --verify --quiet "refs/tags/$TAG" || true)
	if [ -n "$REMOTE_TAG" ]; then
		[ -n "$peeled" ] || die "$TAG on origin is not an annotated tag. It was not made by this command."
		if [ -n "$LOCAL_TAG" ] && [ "$LOCAL_TAG" != "$REMOTE_TAG" ]; then
			die "your tag $TAG and the one on origin are different. Find out why before anything else."
		fi
		if [ -z "$LOCAL_TAG" ]; then
			if [ "$CHECK_ONLY" = 1 ]; then
				g fetch --quiet --no-tags origin "refs/tags/$TAG" 2>&1 | clean >&2 || die "git fetch of $TAG failed."
			else
				g fetch --quiet --no-tags origin "refs/tags/$TAG:refs/tags/$TAG" 2>&1 | clean >&2 || die "git fetch of $TAG failed."
				LOCAL_TAG=$REMOTE_TAG
			fi
		fi
		COMMIT=$peeled
	elif [ -n "$LOCAL_TAG" ]; then
		[ "$(g cat-file -t "$LOCAL_TAG")" = tag ] || die "your tag $TAG is not an annotated tag. Remove it: git tag -d $TAG"
		COMMIT=$(g rev-parse --verify "refs/tags/$TAG^{commit}") || die "cannot read the commit of $TAG."
	else
		COMMIT=$(g rev-parse --verify refs/remotes/origin/main) || die "cannot read origin/main."
	fi
	main=$(g rev-parse --verify --quiet refs/heads/main || true)
	[ -n "$main" ] || die "you have no local main branch."
	g merge-base --is-ancestor "$COMMIT" refs/remotes/origin/main || die "the commit of $TAG is not on origin/main."
	if [ -z "$LOCAL_TAG$REMOTE_TAG" ] && [ "$main" != "$COMMIT" ]; then
		if g merge-base --is-ancestor "$main" "$COMMIT"; then
			how_to_update_main
			die "your local main is behind origin/main."
		fi
		die "your local main has commits that origin/main has not. A release is made of origin/main only."
	fi
	if ! g merge-base --is-ancestor "$COMMIT" "$main"; then
		how_to_update_main
		die "the commit of $TAG is not in your local main."
	fi
	MAIN_COMMIT=$main
	say "$TAG is commit $COMMIT"
}

# This script, the Makefile and reltool run from the working copy, so it must be the reviewed code: HEAD
# at local main (or at the tag's commit), no tracked file changed, and nothing untracked where make or go
# would read it. Other untracked files (editor or tool settings) do not matter.
check_working_copy() {
	local head changed stray
	head=$(g rev-parse --verify HEAD) || die "cannot read HEAD."
	[ "$head" = "$MAIN_COMMIT" ] || [ "$head" = "$COMMIT" ] || die "this working copy is not at your main (or at the commit of $TAG). Run: git -C '$REPO_DIR' switch main"
	changed=$(g status --porcelain --untracked-files=no) || die "git status failed."
	[ -z "$changed" ] || die "tracked files are changed; commit or restore them first:
$changed"
	stray=$(g ls-files --others --exclude-standard -- build internal cmd vendor ':(glob)*.go' go.mod go.sum go.work go.work.sum GNUmakefile makefile Makefile) || die "git ls-files failed."
	[ -z "$stray" ] || die "there are untracked files that make or go could use; remove or commit them first:
$stray"
}

# ---- GitHub reads ----

# release_state sets RELEASE_STATE (none, draft or published) and RELEASE_JSON.
release_state() {
	local i
	for i in 1 2 3; do
		if RELEASE_JSON=$(gh release view "$TAG" -R "$SLUG" --json isDraft,isPrerelease,assets,body 2>"$TMP/gh.err"); then
			case $(printf '%s' "$RELEASE_JSON" | jq -r .isDraft) in
			true) RELEASE_STATE=draft ;;
			false) RELEASE_STATE=published ;;
			*) die "GitHub's answer about the release $TAG cannot be read." ;;
			esac
			return 0
		fi
		if grep -q "release not found" "$TMP/gh.err"; then
			RELEASE_STATE=none
			return 0
		fi
		pause
	done
	clean <"$TMP/gh.err" >&2
	die "cannot read the release $TAG (tried $i times). Run this again."
}

asset_field() { printf '%s' "$RELEASE_JSON" | jq -r --arg n "$1" --arg f "$2" '.assets[] | select(.name == $n) | .[$f] // empty'; }

# runs WORKFLOW: the runs of one workflow for COMMIT, newest first, as JSON. Returns 1 on a failed query.
runs() {
	local all
	all=$(gh run list -R "$SLUG" --workflow "$1" --commit "$COMMIT" --limit 100 --json databaseId,status,conclusion,headSha,headBranch,event,createdAt,url 2>/dev/null) || return 1
	printf '%s' "$all" | jq -c --arg sha "$COMMIT" '[.[] | select(.headSha == $sha)] | sort_by(.createdAt) | reverse'
}

# run_jobs ID FILE: the jobs of a run into FILE.
run_jobs() {
	local i
	for i in 1 2 3; do
		if gh run view "$1" -R "$SLUG" --json jobs >"$2" 2>/dev/null; then return 0; fi
		pause
	done
	die "cannot read the jobs of run $1 (tried $i times). Run this again."
}

# ---- step 3: the gates ----

# A full ci run is one in which everything ran. A short run (a pull request, a push to main) reports
# the full-only jobs as "skipped", so the test is: no job is skipped, and every job succeeded. The one job
# that may be skipped is integration-m10b-full, which by design runs only on the schedule and by hand, so
# a full run of a release/** push skips it. A job added to ci.yml later is covered without a change here.
# The names that must be there guard against an empty or cut-off list.
full_ci_jobs() {
	jq -e '
		.jobs as $j
		| ($j | length) > 0
		and all($j[]; .conclusion == "success" or (.conclusion == "skipped" and .name == "integration-m10b-full"))
		and all(("compose-suite", "e2e", "bench-gate", "lint-test", "go-test (heavy)"); . as $n | any($j[]; .name == $n and .conclusion == "success"))
		and any($j[]; (.name | startswith("install-scripts (")) and .conclusion == "success")
	' "$1" >/dev/null
}

# gate_state ci.yml|templates.yml: sets GATE to ok, running, red or missing, and GATE_URL.
gate_state() {
	local list wf=$1 ids id
	GATE_URL=""
	list=$(runs "$wf") || return 1
	if [ "$wf" = ci.yml ]; then
		# Only these events can start a full run of the commit itself.
		list=$(printf '%s' "$list" | jq -c '[.[] | select(.event == "workflow_dispatch" or .event == "schedule" or (.event == "push" and (.headBranch | startswith("release/"))))]')
	fi
	if [ "$wf" = templates.yml ]; then
		# The newest completed run decides: a registry can rebuild an image and turn a green commit red.
		# A newer run that is still going is waited for.
		ids=$(printf '%s' "$list" | jq -r '
			([.[] | .status == "completed"] | index(true)) as $i
			| if $i == 0 and .[0].conclusion == "success" then "ok \(.[0].url)"
			  elif length > 0 and $i != 0 then "running \(.[0].url)"
			  elif $i == 0 and (.[0].conclusion | . == "failure" or . == "timed_out" or . == "startup_failure") then "red \(.[0].url)"
			  else "missing" end')
		read -r GATE GATE_URL <<EOF
$ids
EOF
		return 0
	fi
	# For ci any full green run of the commit is enough.
	ids=$(printf '%s' "$list" | jq -r '.[] | select(.status == "completed" and .conclusion == "success") | .databaseId')
	for id in $ids; do
		run_jobs "$id" "$TMP/jobs.json"
		full_ci_jobs "$TMP/jobs.json" || continue
		GATE=ok
		return 0
	done
	GATE_URL=$(printf '%s' "$list" | jq -r '[.[] | select(.status != "completed")][0].url // empty')
	if [ -n "$GATE_URL" ]; then
		GATE=running
		return 0
	fi
	GATE_URL=$(printf '%s' "$list" | jq -r '[.[] | select(.conclusion == "failure" or .conclusion == "timed_out" or .conclusion == "startup_failure")][0].url // empty')
	if [ -n "$GATE_URL" ]; then GATE=red; else GATE=missing; fi
}

red_gate() {
	die "the $1 run of this commit is red: $GATE_URL
Read it. If it was a flake, choose \"Re-run failed jobs\" there and run this again when it is green."
}

# wait_gate WORKFLOW: waits for a green run of it.
wait_gate() {
	local deadline=$((SECONDS + CI_LIMIT)) last="" errors=0
	while :; do
		if gate_state "$1"; then
			errors=0
			[ "$GATE" != ok ] || break
			[ "$GATE" != red ] || red_gate "$1"
			if [ "$GATE" != "$last" ]; then
				last=$GATE
				say "$1: $GATE $GATE_URL"
			fi
		else
			errors=$((errors + 1))
			[ "$errors" -lt 10 ] || die "GitHub does not answer. Run the same command again to continue."
		fi
		[ "$SECONDS" -lt "$deadline" ] || die "no green $1 run after $((CI_LIMIT / 60)) minutes. Run the same command again to continue."
		pause
	done
	say "$1: a green run of this commit is there"
}

check_changelog_and_version() {
	g show "$COMMIT:CHANGELOG.md" >"$TMP/CHANGELOG.md" || die "the commit has no CHANGELOG.md."
	g show "$COMMIT:build/FLOOR" >"$TMP/FLOOR" || die "the commit has no build/FLOOR."
	(cd "$REPO_DIR" && go run ./internal/release/reltool check-version --tag "$TAG" --floor-file "$TMP/FLOOR" 2>&1 | clean) ||
		die "the version $VERSION does not fit (see above)."
	(cd "$REPO_DIR" && go run ./internal/release/reltool notes --version "$VERSION" --changelog "$TMP/CHANGELOG.md" --out "$TMP/notes.md" 2>&1 | clean) ||
		die "CHANGELOG.md of the commit has no section for $TAG (RELEASING.md, \"Before every release\")."
	# A text of the update dialog that does not fit must stop here, not after the tag is pushed.
	if ! (cd "$REPO_DIR" && go run ./internal/release/reltool news --version "$VERSION" --changelog "$TMP/CHANGELOG.md" --out "$TMP/news-check.txt") >"$TMP/news.log" 2>&1; then
		clean <"$TMP/news.log" >&2
		die "the \"What you get.\" part of $TAG does not fit the update dialog (see above)."
	fi
	if [ -f "$TMP/news-check.txt" ]; then
		say "The update dialog will say:"
		sed -n 's/^- /  - /p' "$TMP/news-check.txt" | clean
	else
		say "The update dialog will show no list: the section has no \"What you get.\" part."
	fi
}

gates() {
	step "Checking the gates on $COMMIT"
	check_changelog_and_version
	local wf missing="" running="" head
	for wf in ci.yml templates.yml; do
		gate_state "$wf" || die "cannot read the runs of $wf. Run this again."
		case $GATE in
		ok) say "$wf: green" ;;
		red) red_gate "$wf" ;;
		running) running="$running $wf" ;;
		missing) missing="$missing $wf" ;;
		esac
	done
	[ -n "$missing$running" ] || return 0
	if [ "$CHECK_ONLY" = 1 ]; then
		die "no green run yet (missing:${missing:- none}; running:${running:- none}). CHECK=1 starts nothing."
	fi
	if [ -n "$missing" ]; then
		head=$(g ls-remote origin refs/heads/main 2>/dev/null | awk '{ print $1 }')
		[ "$head" = "$COMMIT" ] || die "there is no green run of$missing for this commit, and it is not the head of main any more, so this command cannot start one. See RELEASING.md (\"Before every release\", items 3 and 8)."
		ask_exact "There is no full green run of$missing for this commit. Start it now on main? It takes a while." "start"
		for wf in $missing; do
			gh workflow run "$wf" -R "$SLUG" --ref main 2>&1 >/dev/null | clean >&2 || die "could not start $wf."
			say "started $wf"
		done
	fi
	for wf in $running $missing; do
		wait_gate "$wf"
	done
}

# ---- tags and their signatures ----

# tag_signer NAME COMMIT LISTED_AT...: prints the fingerprint of the key that signed the tag NAME, only when
# it is an annotated tag that names itself NAME and COMMIT, with one good OpenPGP signature by a key listed
# in docs/release-keys/tag-signers at every LISTED_AT commit.
tag_signer() {
	local name=$1 commit=$2 obj raw keys at signers
	shift 2
	obj=$(g rev-parse --verify --quiet "refs/tags/$name") || return 1
	[ "$(g cat-file -t "$obj")" = tag ] || return 1
	g cat-file tag "$obj" | awk -v c="$commit" -v t="$name" '
		/^$/ { body = 1 }
		!body && $1 == "object" && $2 == c { o = 1 }
		!body && $1 == "tag" && $2 == t { n = 1 }
		END { exit !(o && n) }' || return 1
	raw=$(g verify-tag --raw "$obj" 2>&1) || return 1
	# The primary key's fingerprint and the signing key's.
	keys=$(printf '%s\n' "$raw" | awk '
		$1 != "[GNUPG:]" { next }
		$2 ~ /^(BADSIG|ERRSIG|EXPSIG|EXPKEYSIG|REVKEYSIG|NO_PUBKEY)$/ { bad = 1 }
		$2 == "VALIDSIG" { valid++; signing = toupper($3); primary = NF >= 12 ? toupper($12) : signing }
		END { if (bad || valid != 1) exit 1; print primary; print signing }') || return 1
	for at in "$@"; do
		signers=$(g show "$at:docs/release-keys/tag-signers" 2>/dev/null) || return 1
		signers=$(printf '%s\n' "$signers" | sed 's/#.*//' | tr -d ' \t\r' | tr 'a-f' 'A-F' | grep -E '^[0-9A-F]{40,}$') || return 1
		grep -q -x -F -e "$keys" <<<"$signers" || return 1
	done
	printf '%s\n' "$keys" | sed -n 1p
}

# semver_below A B: A is a lower version than B (SemVer: a release candidate is below its final). Anything
# that is not X.Y.Z or X.Y.Z-pre is below nothing. jq compares arrays element by element and numbers below
# strings, which is SemVer's order for pre-release parts.
semver_below() {
	jq -en --arg a "$1" --arg b "$2" '
		def key: capture("^(?<c>[0-9]+\\.[0-9]+\\.[0-9]+)(-(?<p>[0-9A-Za-z.-]+))?$")
			| [(.c | split(".") | map(tonumber)), (if .p == null then [1] else [0, (.p | split(".") | map(if test("^[0-9]+$") then tonumber else . end))] end)];
		($a | key) < ($b | key)' >/dev/null 2>&1
}

# ---- step 4: what is released ----

# find_previous_tag sets PREV and PREV_SIGNER: the newest earlier release the commit contains. A tag only
# counts when it is the very tag origin has, signed by a listed key and of a lower version; anything else
# could shorten what the person reads.
find_previous_tag() {
	local obj ref name peeled commit local_obj fpr why seen=0
	PREV=""
	PREV_SIGNER=""
	while read -r obj ref <&3; do
		case $ref in
		*'^{}') continue ;;
		refs/tags/v*) name=${ref#refs/tags/} ;;
		*) continue ;;
		esac
		[ "$name" != "$TAG" ] || continue
		peeled=$(remote_ref "$ref^{}")
		commit=${peeled:-$obj}
		g merge-base --is-ancestor "$commit" "$COMMIT" 2>/dev/null || continue
		seen=1
		local_obj=$(g rev-parse --verify --quiet "$ref" || true)
		why="" fpr=""
		if [ "$local_obj" != "$obj" ]; then
			why="yours is missing or differs from origin's (git fetch origin --tags shows which)"
		elif ! semver_below "${name#v}" "$VERSION"; then
			why="not a lower version than $VERSION"
		elif ! fpr=$(tag_signer "$name" "$commit" "$commit" "$COMMIT"); then
			why="not a tag signed by a key listed in docs/release-keys/tag-signers, then and now"
		fi
		if [ -n "$why" ]; then
			say "Ignored the tag $name: $why"
			continue
		fi
		if [ -z "$PREV" ] || semver_below "${PREV#v}" "${name#v}"; then
			PREV=$name
			PREV_SIGNER=$fpr
		fi
	done 3<"$TMP/remote-tags"
	[ -n "$PREV" ] || [ "$seen" = 0 ] || die "this commit holds release tags, but none of them can be trusted as the previous release (see above). Find out why; the steps of RELEASING.md are the way if it is expected."
}

show_changes() {
	step "What is released"
	find_previous_tag
	if [ -z "$PREV" ]; then
		say "There is no earlier release tag: read the whole tree you ship."
		say "  git -C '$REPO_DIR' log --oneline $COMMIT"
		return 0
	fi
	say "Previous tag: $PREV (signed by $PREV_SIGNER)"
	say "Commits since then:"
	g --no-pager log --no-color --oneline "$PREV..$COMMIT" | clean
	g --no-pager diff --no-color --stat "$PREV..$COMMIT" | clean
	say ""
	say "Read the whole diff:"
	say "  git -C '$REPO_DIR' diff $PREV..$COMMIT"
}

# RELEASING.md, "Before every release", item 6: the upgrade legs cannot test a new upgrader.
rc_wanted() {
	is_final || return 1
	[ -n "$PREV" ] || return 1
	! g diff --quiet "$PREV" "$COMMIT" -- internal/agentupgrade internal/agentcmd/upgrade.go
}

# ---- step 5: the signed tag ----

confirm_read() {
	if rc_wanted; then
		ask_exact "The agent upgrade code changed since $PREV. RELEASING.md wants a release candidate first: its upgrade legs cannot test a new upgrader." "release $VERSION without rc"
	fi
	ask_exact "Read the changes above. Typing the version says that you have read them and want to release them." "$VERSION"
}

# signed_on_draft: all signatures are on the draft and verify against the finished build here, so the
# questions about the changes were answered in an earlier run.
signed_on_draft() {
	local m
	release_state
	[ "$RELEASE_STATE" = draft ] || return 1
	clone_is_at_tag && build_matches || return 1
	for m in $(signed_files); do
		[ -n "$(asset_field "$m.sig" name)" ] || return 1
		rm -rf "$TMP/dl"
		mkdir "$TMP/dl"
		gh release download "$TAG" -R "$SLUG" --pattern "$m.sig" --dir "$TMP/dl" >/dev/null 2>&1 || return 1
		signature_is_good "$CLONE/dist/$m" "$TMP/dl/$m.sig" || return 1
	done
}

tag_and_push() {
	step "The signed tag"
	local made=0 signer
	if [ -n "$REMOTE_TAG" ]; then
		signer=$(tag_signer "$TAG" "$COMMIT" "$COMMIT") || die "$TAG on origin is not signed by a key listed in docs/release-keys/tag-signers. Do not go on; find out who made it."
		if signed_on_draft; then
			say "$TAG is on origin, signed by $signer, and the signatures are on the draft"
			return 0
		fi
		say "$TAG is already on origin: commit $COMMIT, signed by $signer"
		confirm_read
		return 0
	fi
	confirm_read
	if [ -z "$LOCAL_TAG" ]; then
		say "Signing the tag $TAG (your key asks for its passphrase)"
		if [ -z "${GPG_TTY:-}" ]; then
			GPG_TTY=$(tty) || GPG_TTY=""
			export GPG_TTY
		fi
		g tag -s "$TAG" -m "ServerDock $VERSION" "$COMMIT" || die "git tag -s failed. Nothing was pushed."
		made=1
	fi
	if ! signer=$(tag_signer "$TAG" "$COMMIT" "$COMMIT"); then
		if [ "$made" = 1 ]; then
			g tag -d "$TAG" >/dev/null || die "the signature of $TAG is not accepted and the tag could not be removed. Remove it: git tag -d $TAG"
			die "the signature of the new tag is not good or its key is not in docs/release-keys/tag-signers at this commit. The tag was removed; nothing was pushed."
		fi
		die "your tag $TAG is not signed by a key listed in docs/release-keys/tag-signers. Nothing was pushed. Remove it: git tag -d $TAG"
	fi
	LOCAL_TAG=$(g rev-parse --verify "refs/tags/$TAG")
	say "Signed by $signer, a listed key. Pushing the tag $TAG (a pushed tag cannot be changed)"
	g push origin "refs/tags/$TAG" 2>&1 | clean || die "the push failed. The tag stays here; run the same command again."
	remote_tags
	REMOTE_TAG=$(remote_ref "refs/tags/$TAG")
	[ "$REMOTE_TAG" = "$LOCAL_TAG" ] || die "origin does not show the tag as pushed. Run the same command again."
}

# ---- step 6: the rebuild ----

# prepare_clone: a clone of the person's own repository (never of GitHub: the rebuild must come from the
# commit they reviewed), with a local main and the tag checked out detached.
prepare_clone() {
	git clone --quiet --no-hardlinks --no-checkout "$REPO_DIR" "$CLONE" || die "the clone into $CLONE failed."
}

settle_clone() {
	local t
	git -C "$CLONE" checkout --quiet --detach "refs/tags/$TAG" || die "cannot check out $TAG in $CLONE."
	# A clone made earlier does not have what main gained since: fetch it, from the person's repository only.
	git -C "$CLONE" fetch --quiet --no-tags "$REPO_DIR" refs/heads/main 2>&1 | clean >&2 || die "cannot fetch main from $REPO_DIR."
	git -C "$CLONE" branch --quiet -f main "$MAIN_COMMIT" || die "cannot set main in $CLONE."
	# Go stamps the version into the binaries from the tags on the commit (not from the origin URL). A tag
	# that only this machine has would change the bytes compared with CI's.
	for t in $(git -C "$CLONE" tag --points-at HEAD); do
		if [ -z "$(remote_ref "refs/tags/$t")" ]; then git -C "$CLONE" tag -d "$t" >/dev/null; fi
	done
}

clone_is_at_tag() {
	local head obj dirty
	[ -d "$CLONE/.git" ] || return 1
	head=$(git -C "$CLONE" rev-parse --verify HEAD 2>/dev/null) || return 1
	obj=$(git -C "$CLONE" rev-parse --verify "refs/tags/$TAG" 2>/dev/null) || return 1
	dirty=$(git -C "$CLONE" status --porcelain --untracked-files=all) || return 1
	[ "$head" = "$COMMIT" ] && [ "$obj" = "$REMOTE_TAG" ] && [ -z "$dirty" ]
}

# build_matches: both manifests are there, name this version, and every file in them has the listed hash.
build_matches() {
	local m name sum n
	for m in $MANIFESTS; do
		[ -f "$CLONE/dist/$m" ] || return 1
		[ "$(awk '$1 == "version" { print $2 }' "$CLONE/dist/$m")" = "$VERSION" ] || return 1
		n=0
		while read -r name sum; do
			case $name in */* | .*) return 1 ;; esac
			[ -f "$CLONE/dist/$name" ] || return 1
			[ "$(sha256_of "$CLONE/dist/$name")" = "$sum" ] || return 1
			n=$((n + 1))
		done <<EOF
$(awk '$1 == "file" { print $2, $6 }' "$CLONE/dist/$m")
EOF
		[ "$n" -ge 2 ] || return 1
	done
}

approval_notice() {
	say "GitHub waits for your approval: $1"
	say "  Open it in the browser, check that the tag is $TAG and the commit is $COMMIT, then approve. This goes on by itself."
}

# While the build runs, say that it runs, and pass on that GitHub waits for the approval.
ticker() {
	local i=0 url noted=0
	while :; do
		sleep 1
		i=$((i + 1))
		[ $((i % 60)) = 0 ] || continue
		say "still building ($((i / 60)) min)"
		if [ "$noted" = 0 ]; then
			url=$(runs release.yml 2>/dev/null | jq -r '[.[] | select(.status == "waiting")][0].url // empty' 2>/dev/null) || url=""
			if [ -n "$url" ]; then
				approval_notice "$url"
				noted=1
			fi
		fi
	done
}

rebuild() {
	step "Rebuilding $TAG here while GitHub builds it"
	if clone_is_at_tag && build_matches; then
		settle_clone
		say "The build in $CLONE is finished and matches its manifests; using it"
		return 0
	fi
	rm -rf "$CLONE"
	prepare_clone
	settle_clone
	local log="$CACHE/$TAG.build.log" rc=0
	say "Building in $CLONE (10 to 30 minutes). Log: $log"
	ticker &
	TICKER=$!
	{
		make -C "$CLONE" release-build "VERSION=$VERSION" && make -C "$CLONE" release-manifest "VERSION=$VERSION"
	} >"$log" 2>&1 </dev/null || rc=$?
	kill "$TICKER" 2>/dev/null || true
	wait "$TICKER" 2>/dev/null || true
	TICKER=""
	if [ "$rc" != 0 ]; then
		tail -n 30 "$log" | clean >&2
		die "the build failed. The whole log: $log. Fix it and run the same command again."
	fi
	build_matches || die "the build ended but its files do not match its manifests. See $log."
	say "Built, and the files match the manifests"
}

# ---- waiting for one workflow run ----

# wait_run WORKFLOW EVENT LIMIT SINCE: waits until the newest run of COMMIT that was started by EVENT for
# the tag, not before SINCE, is completed. Sets RUN_ID, RUN_RESULT and RUN_URL.
wait_run() {
	local wf=$1 deadline=$((SECONDS + $3)) last="" errors=0 list line status
	while :; do
		if list=$(runs "$wf"); then
			errors=0
			line=$(printf '%s' "$list" | jq -r --arg e "$2" --arg b "$TAG" --arg s "$4" '[.[] | select(.event == $e and .headBranch == $b and .createdAt >= $s)][0] // empty | "\(.databaseId) \(.status) \(.conclusion | if . == null or . == "" then "-" else . end) \(.url)"')
			if [ -n "$line" ]; then
				read -r RUN_ID status RUN_RESULT RUN_URL <<EOF
$line
EOF
				[ "$status" != completed ] || break
			else
				status=none
				RUN_URL=""
			fi
			if [ "$status" != "$last" ]; then
				last=$status
				case $status in
				waiting) approval_notice "$RUN_URL" ;;
				none) say "$wf: waiting for the run to appear" ;;
				*) say "$wf: $status $RUN_URL" ;;
				esac
			fi
		else
			errors=$((errors + 1))
			[ "$errors" -lt 10 ] || die "GitHub does not answer. Run the same command again to continue."
		fi
		[ "$SECONDS" -lt "$deadline" ] || die "$wf did not finish in $(($3 / 60)) minutes. Run the same command again to continue."
		pause
	done
}

# ---- steps 7 and 8 ----

wait_release_workflow() {
	step "Waiting for GitHub to build the draft"
	wait_run release.yml push "$RELEASE_LIMIT" ""
	[ "$RUN_RESULT" = success ] || die "release.yml ended $RUN_RESULT: $RUN_URL
Do not sign anything. If it was a flake, choose \"Re-run failed jobs\" there and run this again. If not, fix it and release a new version: a pushed tag is never moved."
	release_state
	[ "$RELEASE_STATE" = draft ] || die "release.yml is green but there is no draft release for $TAG."
	say "release.yml is green and the draft is there"
}

verify_draft() {
	step "Comparing the draft with your build (make release-verify)"
	make -C "$CLONE" release-verify "VERSION=$VERSION" 2>&1 | clean ||
		die "release-verify did not say OK. Do not sign and do not publish. Find out why first (RELEASING.md, \"The required rebuild\")."
}

# ---- step 9: the signatures ----

signature_is_good() {
	openssl dgst -sha256 -verify "$CLONE/internal/release/keys/current.pem" -signature "$2" "$1" >/dev/null 2>&1
}

sign_and_upload() {
	step "Signing your files"
	local m what dist="$CLONE/dist" upload=""
	release_state
	[ "$RELEASE_STATE" = draft ] || die "$TAG is not a draft any more."
	# Shown before the first Touch ID, so there is time to read them.
	if [ -f "$dist/$NEWS" ] && [ ! -f "$dist/$NEWS.sig" ] && [ -z "$(asset_field "$NEWS.sig" name)" ]; then
		say "These lines are what people read before they update. Your signature of $NEWS says they are right:"
		clean <"$dist/$NEWS" || die "cannot read $dist/$NEWS."
	fi
	for m in $(signed_files); do
		what=manifest
		if [ "$m" = "$NEWS" ]; then what="news file"; fi
		if [ -n "$(asset_field "$m.sig" name)" ]; then
			rm -rf "$TMP/dl"
			mkdir "$TMP/dl"
			gh release download "$TAG" -R "$SLUG" --pattern "$m.sig" --dir "$TMP/dl" 2>&1 >/dev/null | clean >&2 || die "cannot download $m.sig from the draft. Run this again."
			signature_is_good "$dist/$m" "$TMP/dl/$m.sig" ||
				die "the draft already holds a $m.sig that does not verify against your $what. Do not publish; find out who uploaded it."
			if [ -f "$dist/$m.sig" ] && ! signature_is_good "$dist/$m" "$dist/$m.sig"; then
				die "$dist/$m.sig does not verify against your $what. Remove it and run this again."
			fi
			cp "$TMP/dl/$m.sig" "$dist/$m.sig"
			say "$m.sig is on the draft and verifies"
			continue
		fi
		if [ -f "$dist/$m.sig" ]; then
			signature_is_good "$dist/$m" "$dist/$m.sig" || die "$dist/$m.sig does not verify against your $what. Remove it and run this again."
			say "Using the signature of $m that is already here"
		else
			say "Touch ID: signing $m"
			"$REPO_DIR/bin/sesign" sign --key "$HOME/.serverdock-release/current.sekey" --in "$dist/$m" --out "$dist/$m.sig" ||
				die "signing $m failed or was cancelled. Run the same command again."
			signature_is_good "$dist/$m" "$dist/$m.sig" ||
				die "the new signature of $m does not verify with internal/release/keys/current.pem. Is current.sekey the current key? Remove $dist/$m.sig before trying again."
		fi
		upload="$upload $m"
	done
	for m in $upload; do
		gh release upload "$TAG" -R "$SLUG" "$dist/$m.sig" 2>&1 >/dev/null | clean >&2 || die "uploading $m.sig failed. Run the same command again."
		say "uploaded $m.sig"
	done
}

# ---- step 10: the preflight ----

job_log() {
	local i
	for i in 1 2 3; do
		if gh run view -R "$SLUG" --job "$1" --log >"$2" 2>/dev/null; then return 0; fi
		pause
	done
	die "cannot read the log of job $1 (tried $i times). Run this again."
}

# log_says FILE TEXT: a line the job printed starts with TEXT. A log line is "job<tab>step<tab>time text";
# the script that GitHub echoes above the output is coloured, so it never matches.
log_says() { grep -q -F -e "Z $2" "$1"; }

need_job() {
	local id
	id=$(jq -r --arg n "$1" '[.jobs[] | select(.name == $n and .conclusion == "success")][0].databaseId // empty' "$TMP/preflight.json")
	[ -n "$id" ] || die "the preflight has no green job \"$1\": $RUN_URL"
	job_log "$id" "$TMP/job.log"
}

# busy_port_log FILE: the job stopped at exactly one thing, the installer refusing because port 80 or 443
# is held. Some GitHub machines run a program of GitHub's own there; another machine does not.
busy_port_log() {
	local esc
	esc=$(printf '\033')
	sed "s/$esc\[[0-9;]*[A-Za-z]//g" "$1" | awk '
		{ t = $0; sub(/^[^\t]*\t[^\t]*\t[^ ]* /, "", t) }
		detail {
			sub(/^ +/, "", t)
			p = "port (80|443) is held by [^;]* \\(process [0-9]+\\)"
			if (t ~ ("^" p "(; " p ")*\\.$")) held = 1
			detail = 0
			next
		}
		t ~ /^x refused / { refused++; if (t == "x refused  Ports 80 and 443") detail = 1; next }
		t ~ /^[0-9]+ ok, [0-9]+ warning, [0-9]+ refused,/ { sums++; if (t !~ /, 1 refused,/) other = 1 }
		t ~ /Nothing was installed/ { stops++; if (t != "install.sh: the pre-flight checks refused (1). Nothing was installed.") other = 1 }
		t ~ /^agent-legs: FAIL/ { other = 1 }
		END { exit !(refused == 1 && held && sums == 1 && stops == 1 && !other) }'
}

# only_busy_ports: every job of the red run RUN_ID that did not succeed failed that way.
only_busy_ports() {
	local ids id
	run_jobs "$RUN_ID" "$TMP/run.json"
	jq -e 'all(.jobs[]; .conclusion == "success" or .conclusion == "failure")' "$TMP/run.json" >/dev/null || return 1
	ids=$(jq -r '.jobs[] | select(.conclusion == "failure") | .databaseId' "$TMP/run.json")
	[ -n "$ids" ] || return 1
	for id in $ids; do
		# A log that cannot be read says so, and the run stays red.
		(job_log "$id" "$TMP/job.log") || return 1
		busy_port_log "$TMP/job.log" || return 1
	done
}

# run_attempt: the attempt number of RUN_ID, and its conclusion once that attempt is completed.
run_attempt() {
	local i
	for i in 1 2 3; do
		if gh run view "$RUN_ID" -R "$SLUG" --json attempt,status,conclusion >"$TMP/attempt.json" 2>/dev/null; then
			jq -r .attempt "$TMP/attempt.json"
			return 0
		fi
		pause
	done
	die "cannot read run $RUN_ID (tried $i times). Run this again."
}

# wait_attempt OLD LIMIT: a re-run keeps the run id, so wait for a later attempt that is completed.
wait_attempt() {
	local deadline=$((SECONDS + $2)) now
	while :; do
		now=$(run_attempt) || exit 1
		if [ "$now" -gt "$1" ] && [ "$(jq -r .status "$TMP/attempt.json")" = completed ]; then
			RUN_RESULT=$(jq -r .conclusion "$TMP/attempt.json")
			return 0
		fi
		[ "$SECONDS" -lt "$deadline" ] || die "the re-run did not finish in $(($2 / 60)) minutes. Run the same command again to continue."
		pause
	done
}

# rerun_busy_ports WHAT LIMIT RED_FUNCTION HINT: a completed run RUN_ID that is red is run again only for
# busy ports, at most 3 times (the attempt number on GitHub counts them). RED_FUNCTION stops the release
# for every other failure; HINT says what to do when the port stays busy.
rerun_busy_ports() {
	local attempt
	while [ "$RUN_RESULT" != success ]; do
		if [ "$RUN_RESULT" != failure ] || ! only_busy_ports; then "$3"; fi
		attempt=$(run_attempt) || exit 1
		[ "$attempt" -le 3 ] || die "$1 still meets a busy port after 3 re-runs: $RUN_URL
$4"
		ask_exact "Every failed job of $1 stopped at one thing: GitHub's machine already held port 80 or 443, and nothing was installed.
$RUN_URL
Run only the failed jobs again (re-run $attempt of 3)?" "rerun"
		gh run rerun "$RUN_ID" -R "$SLUG" --failed 2>&1 >/dev/null | clean >&2 || die "could not run the failed jobs again."
		say "running the failed jobs again"
		wait_attempt "$attempt" "$2"
	done
}

red_preflight() {
	die "the preflight ended $RUN_RESULT: $RUN_URL
Nothing is published. Read it, then run the same command again."
}

check_preflight() {
	local runner shape skipped=""
	run_jobs "$RUN_ID" "$TMP/preflight.json"
	jq -e 'all(.jobs[]; .conclusion == "success")' "$TMP/preflight.json" >/dev/null || die "not every job of the preflight succeeded: $RUN_URL"
	for runner in ubuntu-24.04 ubuntu-24.04-arm; do
		need_job "install ($runner, fresh)"
		log_says "$TMP/job.log" "preflight (fresh): serverdock $VERSION from the draft's assets is running on " ||
			die "the preflight did not test $VERSION: $RUN_URL"
		need_job "install ($runner, upgrade)"
		if log_says "$TMP/job.log" "no earlier release: upgrade leg skipped" || ! log_says "$TMP/job.log" "upgrading from v"; then
			skipped="$skipped server/$runner"
		fi
		for shape in worker edge; do
			need_job "agent ($runner, $shape, fresh)"
			need_job "agent ($runner, $shape, upgrade)"
			if log_says "$TMP/job.log" "agent-legs: agent upgrade leg skipped:" || ! log_says "$TMP/job.log" "agent-legs: upgrade leg ($shape, "; then
				skipped="$skipped agent/$runner/$shape"
			fi
		done
	done
	if [ -z "$skipped" ]; then
		say "The preflight is green: 4 server legs and 8 agent legs, no upgrade leg skipped"
	elif is_final; then
		die "the preflight is green but these upgrade legs were skipped, which proves nothing for a final release:$skipped
$RUN_URL (RELEASING.md, \"The preflight, before publishing\")."
	else
		say "The preflight is green (release candidate). Upgrade legs skipped, which proves nothing about them:$skipped"
	fi
}

preflight() {
	step "The preflight of the draft"
	local since list line status result url attempt start=1
	release_state
	# The newest upload of a signature: a preflight older than that did not see this draft.
	since=$(printf '%s' "$RELEASE_JSON" | jq -r --arg files "$(signed_files)" '($files | split(" ") | map(. + ".sig")) as $sigs
		| [.assets[] | select(.name as $n | any($sigs[]; . == $n)) | .updatedAt] | if length == ($sigs | length) then max else empty end')
	[ -n "$since" ] || die "not every signature is on the draft. Run this again."
	list=$(runs release-preflight.yml) || die "cannot read the preflight runs. Run this again."
	line=$(printf '%s' "$list" | jq -r --arg b "$TAG" --arg s "$since" '[.[] | select(.event == "workflow_dispatch" and .headBranch == $b and .createdAt >= $s)][0] // empty | "\(.databaseId) \(.status) \(.conclusion | if . == null or . == "" then "-" else . end) \(.url)"')
	if [ -n "$line" ]; then
		read -r RUN_ID status result url <<EOF
$line
EOF
		if [ "$status" = completed ] && [ "$result" = failure ]; then
			attempt=$(run_attempt) || exit 1
			# A run that is red only for busy ports is continued, not replaced.
			if [ "$attempt" -le 3 ] && only_busy_ports; then result=busy; fi
		fi
		if [ "$status" != completed ] || [ "$result" = success ] || [ "$result" = busy ]; then
			start=0
		else
			ask_exact "The last preflight of $TAG ended $result: $url
Read it first. Start a new preflight?" "preflight again"
		fi
	fi
	if [ "$start" = 1 ]; then
		# A second of its own, so that the new run is not mistaken for the red one.
		since=$(printf '%s' "$list" | jq -r --arg s "$since" '[$s] + [.[] | .createdAt + "~"] | max')
		gh workflow run release-preflight.yml -R "$SLUG" --ref "$TAG" -f "tag=$TAG" 2>&1 >/dev/null | clean >&2 || die "could not start release-preflight."
		say "started release-preflight for $TAG"
	fi
	wait_run release-preflight.yml workflow_dispatch "$PREFLIGHT_LIMIT" "$since"
	rerun_busy_ports release-preflight "$PREFLIGHT_LIMIT" red_preflight "Run the same command again later."
	check_preflight
}

# ---- step 11: publish ----

# assets_match: the release holds nothing that does not belong there, and every verified file has the bytes
# that are here. When it does not, PROBLEM says what is wrong.
assets_match() {
	local name want have allowed names verified="$VERIFIED_ASSETS"
	PROBLEM=""
	if [ -f "$CLONE/dist/$NEWS" ]; then verified="$verified $NEWS $NEWS.sig"; fi
	allowed=" $verified $OTHER_ASSETS "
	names=$(printf '%s' "$RELEASE_JSON" | jq -r '.assets[].name') || die "GitHub's list of assets cannot be read."
	while IFS= read -r name; do
		case $name in *" "* | "") PROBLEM="it has an asset that does not belong there." ;; esac
		case $allowed in
		*" $name "*) ;;
		*) PROBLEM="it has an asset that does not belong there: $name." ;;
		esac
		[ -z "$PROBLEM" ] || return 1
	done <<EOF
$names
EOF
	for name in $verified; do
		want=sha256:$(sha256_of "$CLONE/dist/$name")
		have=$(asset_field "$name" digest)
		if [ "$have" != "$want" ]; then
			PROBLEM="its $name is not the file that was verified here (GitHub: ${have:-no asset or no digest})."
			return 1
		fi
	done
}

# The release text must be the section of the reviewed commit. GitHub may end lines with CRLF and drops
# trailing empty lines.
check_notes() {
	local want have
	want=$(tr -d '\r' <"$TMP/notes.md")
	have=$(printf '%s' "$RELEASE_JSON" | jq -r '.body // ""' | tr -d '\r')
	[ "$have" = "$want" ] || die "the text of the draft is not the CHANGELOG section of $COMMIT. Do not publish it like this: put that section back in the draft (additions can be made after publishing), then run this again."
}

check_draft_unchanged() {
	release_state
	[ "$RELEASE_STATE" = draft ] || die "$TAG is not a draft any more: someone else changed it."
	remote_tags
	[ "$(remote_ref "refs/tags/$TAG")" = "$LOCAL_TAG" ] || die "$TAG on origin is not the tag that was verified. Do not publish."
	assets_match || die "the draft was changed: $PROBLEM Do not publish."
	check_notes
}

broken() {
	die "$TAG is PUBLISHED AND IS NOT AS IT SHOULD BE: $1
Follow \"Marking a broken release\" in RELEASING.md now."
}

check_prerelease_flag() {
	if is_final && [ "$(printf '%s' "$RELEASE_JSON" | jq -r .isPrerelease)" = true ]; then
		broken "it is a final version but is marked as a pre-release."
	fi
}

# A release that was already published when this run began.
check_published() {
	local m verified=1
	release_state
	check_prerelease_flag
	if clone_is_at_tag && build_matches; then
		for m in $(signed_files); do
			signature_is_good "$CLONE/dist/$m" "$CLONE/dist/$m.sig" || verified=0
		done
	else
		verified=0
	fi
	if [ "$verified" = 0 ]; then
		say "This run did not verify the published files: there is no finished, signed build of $TAG in $CLONE."
		return 0
	fi
	assets_match || broken "$PROBLEM"
	say "The published files are the verified ones in $CLONE/dist."
}

publish() {
	step "Publishing"
	check_draft_unchanged
	say "The draft is still what was verified: same tag, same bytes."
	if [ -z "$(asset_field bench.txt name)" ]; then
		say "Note: the draft has no bench.txt. It cannot be added after publishing (RELEASING.md). To add it, upload it now in another terminal."
	fi
	if ! is_final; then
		say "Note: for a release candidate, RELEASING.md item 7 (the M10b kill matrix on the rc tag) is yours to check."
	fi
	ask_exact "Publishing $TAG cannot be undone: the tag and the files are frozen." "publish $VERSION"
	check_draft_unchanged
	local flags="--draft=false"
	is_final || flags="$flags --prerelease"
	# shellcheck disable=SC2086 # two fixed words
	gh release edit "$TAG" -R "$SLUG" $flags >/dev/null || die "publishing failed. Run the same command again: it looks at what GitHub has."
	release_state
	[ "$RELEASE_STATE" = published ] || die "GitHub still shows $TAG as a draft. Run the same command again."
	# Once more: something may have changed between the last look and the publishing.
	assets_match || broken "$PROBLEM"
	check_prerelease_flag
	say "$TAG is published, with the verified files"
}

# ---- step 12 ----

red_release_check() {
	die "release-check ended $RUN_RESULT: $RUN_URL
$TAG is published and may not install. Read the run, then follow \"Marking a broken release\" in RELEASING.md."
}

# The jobs of release-check.yml: the 2 installs and the 8 agent legs.
check_release_check_jobs() {
	local runner shape name names
	run_jobs "$RUN_ID" "$TMP/run.json"
	names=$(jq -r '.jobs[] | select(.conclusion == "success") | .name' "$TMP/run.json")
	for runner in ubuntu-24.04 ubuntu-24.04-arm; do
		for name in "install ($runner)" "agent ($runner, "{worker,edge}", "{fresh,upgrade}")"; do
			grep -q -x -F -e "$name" <<<"$names" || die "release-check is green but has no green job \"$name\": $RUN_URL
$TAG is published; find out why that job did not run."
		done
	done
}

watch_release_check() {
	step "Waiting for release-check on the published release"
	wait_run release-check.yml release "$CHECK_LIMIT" ""
	rerun_busy_ports release-check "$CHECK_LIMIT" red_release_check "$TAG is published. Later, choose \"Re-run failed jobs\" on that page and run this again."
	check_release_check_jobs
	say "release-check is green."
	say "Release: https://github.com/$SLUG/releases/tag/$TAG"
	say "Next: RELEASING.md step 7, the version in the README and on the website."
}

# ---- main ----

usage() { die "use: make release VERSION=X.Y.Z [CHECK=1]"; }

main() {
	CHECK_ONLY=0
	VERSION=""
	local a
	# Nothing from the calling make or shell may change what the inner make, gh or git do.
	unset MAKEFLAGS MFLAGS MAKEOVERRIDES MAKELEVEL DIST DRAFT_DIR RELEASE_REPO RELEASE_IMAGE GH_REPO GH_HOST GIT_DIR GIT_WORK_TREE
	export GH_PAGER=cat
	for a in "$@"; do
		case $a in
		--check) CHECK_ONLY=1 ;;
		-*) usage ;;
		*)
			[ -z "$VERSION" ] || usage
			VERSION=$a
			;;
		esac
	done
	[[ $VERSION =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z][0-9A-Za-z.-]*)?$ ]] ||
		die "give the version as X.Y.Z or X.Y.Z-rc.N, without a v."
	TAG=v$VERSION
	CACHE=$HOME/.cache/serverdock-release
	CLONE=$CACHE/$TAG
	LOCK_HELD=0
	TICKER=""
	TMP=""
	trap cleanup EXIT
	trap 'exit 130' INT TERM

	preconditions
	[ "$CHECK_ONLY" = 1 ] || take_lock
	TMP=$(mktemp -d)
	find_commit
	check_working_copy
	release_state
	if [ "$RELEASE_STATE" = published ]; then
		say "$TAG is already published."
		check_published
		[ "$CHECK_ONLY" = 1 ] || watch_release_check
		return 0
	fi
	gates
	show_changes
	if [ "$CHECK_ONLY" = 1 ]; then
		if rc_wanted; then say "The agent upgrade code changed since $PREV: RELEASING.md wants a release candidate first."; fi
		step "CHECK=1: the checks passed. Nothing was tagged or started."
		return 0
	fi
	tag_and_push
	rebuild
	wait_release_workflow
	verify_draft
	sign_and_upload
	preflight
	publish
	watch_release_check
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
	main "$@"
fi
