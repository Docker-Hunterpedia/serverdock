#!/bin/sh
# The agent legs of the release preflight and the release check (plan 0034 D1, D2). POSIX sh.
#
#   agent-legs.sh selftest
#   sudo agent-legs.sh fresh   --shape worker|edge --tag vX.Y.Z[-pre] --base URL --install-sh FILE --work-dir DIR [--summary FILE]
#   sudo agent-legs.sh upgrade --shape worker|edge --tag vX.Y.Z[-pre] --base URL --install-sh FILE --work-dir DIR [--summary FILE] --repo OWNER/NAME
#
# --base is where the CANDIDATE's files are: https://github.com/OWNER/NAME/releases, or http://127.0.0.1:PORT
# (the loopback server of the preflight). The legs install a throwaway hub, a real agent and (upgrade) the previous
# release's agent on real systemd, and remove nothing they did not make except the test drop-in. It is for
# throwaway machines and CI runners only: it installs and removes services, never run it on a production host.
# It runs DATA/bin/serverdock (the hub and the agent programs) directly as root, bypassing the root wrapper, on
# purpose: that is only acceptable because the machine is thrown away.
#
# Hygiene: umask 077; never traces the shell; the hub's enrollment token is masked before anything could print
# it, kept in a 0600 file in the work dir and removed by the EXIT trap.

umask 077
set -eu

FIRST_AGENT=0.1.1-rc.1 # the first release that ships agent files; an older previous release has nothing to upgrade from
TAG_RE='^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'
SERVER_URL=wss://127.0.0.1:7443/agent/connect
HUB_UNIT=sd-ci-hub
HUB_DATA=/var/lib/sd-ci-hub
HUB_BIN=/var/lib/serverdock/bin/serverdock
AGENT_UNIT=serverdock-agent
AGENT_DATA=/var/lib/serverdock-agent
AGENT_USER=serverdock-agent
CI_DIR=/run/serverdock-ci
DROPIN_DIR=/run/systemd/system/$AGENT_UNIT.service.d
DROPIN=$DROPIN_DIR/ci-crash.conf

GHT=''
SHAPE='' TAG='' BASE='' INSTALL_SH='' WORK='' SUMMARY='' REPO='' VERSION=''
PROXY_FLAG='' AGENT_BIN='' AGENT_SUB=''

say() { printf '%s\n' "agent-legs: $*"; }
die() { printf '%s\n' "agent-legs: FAIL: $*" >&2; exit 1; }
usage_die() { printf '%s\n' "agent-legs: $*" >&2; printf '%s\n' "usage: agent-legs.sh selftest | fresh|upgrade --shape worker|edge --tag vX.Y.Z --base URL --install-sh FILE --work-dir DIR [--summary FILE] [--repo OWNER/NAME]" >&2; exit 2; }
summary() { if [ -n "$SUMMARY" ]; then printf '%s\n' "$*" >>"$SUMMARY"; fi; }

# ---- pure helpers (selftest runs these without root or a network) ----

valid_tag() { printf '%s\n' "$1" | grep -Eq "$TAG_RE"; }
valid_shape() { [ "$1" = worker ] || [ "$1" = edge ]; }
valid_base() { printf '%s\n' "$1" | grep -Eq '^(https://[A-Za-z0-9.-]+(:[0-9]{1,5})?(/[A-Za-z0-9._~-]+)*|http://127\.0\.0\.1:[0-9]{1,5})$'; }
valid_repo() { printf '%s\n' "$1" | grep -Eq '^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$'; }
valid_abs() { printf '%s\n' "$1" | grep -Eq '^/[A-Za-z0-9._/-]+$'; }

# ver_cmp A B prints -1, 0 or 1 (SemVer precedence, pre-releases included; no build metadata in release tags).
ver_cmp() {
	awk -v a="$1" -v b="$2" '
	function idcmp(x, y,   xn, yn) {
		xn = (x ~ /^[0-9]+$/); yn = (y ~ /^[0-9]+$/)
		if (xn && yn) { x += 0; y += 0; return (x < y) ? -1 : (x > y) ? 1 : 0 }
		if (xn) return -1
		if (yn) return 1
		x = x ""; y = y ""
		return (x < y) ? -1 : (x > y) ? 1 : 0
	}
	BEGIN {
		i = index(a, "-"); ac = i ? substr(a, 1, i - 1) : a; ap = i ? substr(a, i + 1) : ""
		i = index(b, "-"); bc = i ? substr(b, 1, i - 1) : b; bp = i ? substr(b, i + 1) : ""
		split(ac, x, "."); split(bc, y, ".")
		for (k = 1; k <= 3; k++) {
			xv = x[k] + 0; yv = y[k] + 0
			if (xv < yv) { print -1; exit }
			if (xv > yv) { print 1; exit }
		}
		if (ap == "" && bp == "") { print 0; exit }
		if (ap == "") { print 1; exit }
		if (bp == "") { print -1; exit }
		na = split(ap, p, "."); nb = split(bp, q, ".")
		n = (na < nb) ? na : nb
		for (k = 1; k <= n; k++) { c = idcmp(p[k], q[k]); if (c != 0) { print c; exit } }
		print (na < nb) ? -1 : (na > nb) ? 1 : 0
	}'
}

# skip_prev VERSION: true when the previous release is older than the first one with agent files.
skip_prev() { [ "$(ver_cmp "$1" "$FIRST_AGENT")" = -1 ]; }

# may_skip CANDIDATE_VERSION: the upgrade leg may skip for want of an earlier agent release only when the
# candidate is exactly the first agent release. Past it, a missing earlier agent release is a failure.
may_skip() { [ "$(ver_cmp "$1" "$FIRST_AGENT")" = 0 ]; }

# expect_phase FLOOR PREV: the end state of the hub-timeout leg (plan 0032 D5, the floor rule). A previous
# version below the candidate's floor is kept (rolling back would run a version the floor refuses).
expect_phase() {
	if [ "$(ver_cmp "$1" "$2")" = 1 ]; then echo kept_below_floor_risk; else echo rolled_back; fi
}

# pick_prev CANDIDATE_TAG: reads the JSON of `gh release list --json tagName` (newest first, drafts already
# excluded) and prints the first tag that is not the candidate's.
pick_prev() {
	tr '{}[],' '\n' | sed -n 's/^ *"tagName" *: *"\([^"]*\)".*/\1/p' | grep -vxF "$1" | head -n 1
}

# extract_token: the one enrollment token line of `servers add`'s output.
extract_token() { grep -Ex 'sde_[A-Za-z0-9_-]{43}' | head -n 1; }

# json_field KEY: the string value of KEY on one line of JSON (compact, or one key per line).
json_field() { sed -n 's/.*"'"$1"'" *: *"\([^"]*\)".*/\1/p' | head -n 1; }

selftest() {
	fails=0
	eq() { # NAME WANT GOT
		if [ "$2" = "$3" ]; then :; else
			printf '%s\n' "selftest FAIL: $1: want [$2] got [$3]" >&2
			fails=$((fails + 1))
		fi
	}
	isyes() { if "$@"; then :; else printf '%s\n' "selftest FAIL: should pass: $*" >&2; fails=$((fails + 1)); fi; }
	isno() { if "$@"; then printf '%s\n' "selftest FAIL: should fail: $*" >&2; fails=$((fails + 1)); fi; }

	eq "0.1.0 < rc.1" -1 "$(ver_cmp 0.1.0 0.1.1-rc.1)"
	eq "rc.1 < final" -1 "$(ver_cmp 0.1.1-rc.1 0.1.1)"
	eq "final > rc.1" 1 "$(ver_cmp 0.1.1 0.1.1-rc.1)"
	eq "rc.2 < rc.10" -1 "$(ver_cmp 0.1.1-rc.2 0.1.1-rc.10)"
	eq "equal" 0 "$(ver_cmp 0.1.1-rc.1 0.1.1-rc.1)"
	eq "major" 1 "$(ver_cmp 1.0.0 0.9.9)"
	eq "numeric < alnum id" -1 "$(ver_cmp 1.0.0-1 1.0.0-alpha)"
	eq "shorter pre-release is less" -1 "$(ver_cmp 1.0.0-rc 1.0.0-rc.1)"
	eq "10 > 9 as numbers" 1 "$(ver_cmp 0.10.0 0.9.0)"

	isyes skip_prev 0.1.0
	isyes skip_prev 0.0.9
	isyes skip_prev 0.1.1-beta.1
	isno skip_prev 0.1.1-rc.1
	isno skip_prev 0.1.1-rc.2
	isno skip_prev 0.1.1
	isno skip_prev 0.2.0
	isyes may_skip 0.1.1-rc.1
	isno may_skip 0.1.1-rc.2
	isno may_skip 0.1.1
	isno may_skip 0.1.0
	eq "FIRST_AGENT is the constant of the plan" 0.1.1-rc.1 "$FIRST_AGENT"

	eq "floor below the previous version" rolled_back "$(expect_phase 0.1.0 0.1.1-rc.1)"
	eq "floor equal to the previous version" rolled_back "$(expect_phase 0.1.1-rc.1 0.1.1-rc.1)"
	eq "floor above the previous version" kept_below_floor_risk "$(expect_phase 0.1.1 0.1.1-rc.1)"

	list='[{"isDraft":false,"tagName":"v0.1.1","name":"v0.1.1"},{"tagName":"v0.1.1-rc.1"},{"tagName":"v0.1.0"}]'
	eq "pick_prev skips the candidate" v0.1.1-rc.1 "$(printf '%s' "$list" | pick_prev v0.1.1)"
	eq "pick_prev, candidate not first" v0.1.1 "$(printf '%s' "$list" | pick_prev v0.1.1-rc.1)"
	eq "pick_prev, spaced JSON" v0.1.0 "$(printf '[\n  {\n    "tagName": "v0.1.0"\n  }\n]\n' | pick_prev v0.1.1)"
	eq "pick_prev, only the candidate" "" "$(printf '[{"tagName":"v0.1.1"}]' | pick_prev v0.1.1)"
	eq "pick_prev, empty list" "" "$(printf '[]' | pick_prev v0.1.1)"

	tok=sde_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
	# shellcheck disable=SC2016 # the single quotes keep the sample text literal
	eq "extract_token" "$tok" "$(printf 'Server x: a token.\n\numask 077\nT=$(mktemp)\n%s\nrm -f "$T"\n' "$tok" | extract_token)"
	eq "extract_token ignores a line that only holds one" "" "$(printf 'a %s b\n' "$tok" | extract_token)"
	eq "extract_token, none" "" "$(printf 'nothing\n' | extract_token)"

	eq "json_field compact" rolled_back "$(printf '{"from":"0.1.1-rc.1","phase":"rolled_back","floor":"0.1.0"}\n' | json_field phase)"
	eq "json_field floor" 0.1.0 "$(printf '{"phase":"done","floor":"0.1.0"}\n' | json_field floor)"
	eq "json_field pretty" 0.1.1 "$(printf '{\n  "format": 1,\n  "version": "0.1.1",\n  "floor": "0.1.0"\n}\n' | json_field version)"
	eq "json_field absent" "" "$(printf '{"phase":"done"}\n' | json_field floor)"

	isyes valid_tag v0.1.1
	isyes valid_tag v0.1.1-rc.1
	isno valid_tag 0.1.1
	isno valid_tag 'v0.1.1; rm -rf /'
	# shellcheck disable=SC2016 # literal text on purpose
	isno valid_tag 'v0.1.1-$(id)'
	isno valid_tag ''
	isyes valid_shape worker
	isyes valid_shape edge
	isno valid_shape proxy
	isyes valid_base https://github.com/OWNER/NAME/releases
	isyes valid_base http://127.0.0.1:18999
	isno valid_base http://example.com
	isno valid_base http://127.0.0.1.evil.com:80
	isno valid_base 'https://x.com/a b'
	isno valid_base 'https://x.com/?q=1'
	isyes valid_repo Docker-Hunterpedia/serverdock
	isno valid_repo 'a/b/c'
	isno valid_repo 'a b/c'
	isno valid_repo ''
	isyes valid_abs /home/runner/work/_temp
	isno valid_abs relative/path
	isno valid_abs '/tmp/a b'

	if [ "$fails" -ne 0 ]; then
		printf '%s\n' "selftest: $fails check(s) failed" >&2
		return 1
	fi
	say "selftest: all checks passed"
}

# ---- everything below needs root, systemd, Docker and a release to install ----

# Cleanup: the EXIT trap. It dumps the state first when the run failed (nothing in it holds the token), then
# removes the token files, the test drop-in and its script, and reloads systemd.
CLEANED=0
on_exit() {
	rc=$?
	if [ "$CLEANED" -eq 1 ]; then exit "$rc"; fi
	CLEANED=1
	trap '' EXIT
	set +e
	if [ "$rc" -ne 0 ] && [ -n "$AGENT_BIN" ]; then dump_state; fi
	if [ -n "$WORK" ] && [ -d "$WORK" ]; then rm -f "$WORK"/sd-token "$WORK"/sd-add.out "$WORK"/sd-prev-install.sh; fi
	if [ -e "$DROPIN" ] || [ -e "$CI_DIR/fail-if-candidate" ]; then
		rm -f "$DROPIN" "$CI_DIR/fail-if-candidate"
		rmdir "$DROPIN_DIR" "$CI_DIR" 2>/dev/null
		systemctl daemon-reload 2>/dev/null
	fi
	exit "$rc"
}

dump_state() {
	say "---- state after a failure ----"
	say "---- the agent's root key set, and what the agent user can read of it"
	namei -l /etc/serverdock-agent/keys/retired 2>&1 || true
	ls -la /etc/serverdock-agent /etc/serverdock-agent/keys 2>&1 || true
	id "$AGENT_USER" 2>&1 || true
	runuser -u "$AGENT_USER" -- ls -la /etc/serverdock-agent/keys 2>&1 || true
	for u in $HUB_UNIT $AGENT_UNIT; do
		say "---- systemctl status $u"
		systemctl status "$u" --no-pager -l 2>&1 | head -n 60
		say "---- journal of $u (last 200 lines)"
		journalctl -u "$u" -n 200 --no-pager -o cat 2>&1
	done
	say "---- $AGENT_DATA/upgrade.json"
	cat "$AGENT_DATA/upgrade.json" 2>&1
	say "---- program version"
	"$AGENT_BIN" version --json 2>&1
	say "---- end of the state dump ----"
}

need_host() {
	[ "$(id -u)" -eq 0 ] || die "run this as root (sudo): it installs and removes services"
	[ -d /run/systemd/system ] || die "systemd is not running here"
	for c in systemctl journalctl systemd-run curl ss runuser sha256sum awk; do
		command -v "$c" >/dev/null 2>&1 || die "$c is needed and is not installed"
	done
}

# connected_now: the CURRENT invocation of the agent unit has logged "connected to hub". An earlier
# invocation's line (before a restart) never satisfies it.
connected_now() {
	c_id=$(systemctl show -p InvocationID --value "$AGENT_UNIT" 2>/dev/null)
	[ -n "$c_id" ] || return 1
	journalctl "_SYSTEMD_INVOCATION_ID=$c_id" --no-pager -o cat 2>/dev/null | grep -qF 'connected to hub'
}

wait_for() { # SECONDS COMMAND...
	w_t=$1
	shift
	w_end=$(($(date +%s) + w_t))
	while :; do
		if "$@"; then return 0; fi
		[ "$(date +%s)" -lt "$w_end" ] || return 1
		sleep 2
	done
}

unit_active() { [ "$(systemctl is-active "$AGENT_UNIT" 2>/dev/null)" = active ]; }
state_phase() { json_field phase <"$AGENT_DATA/upgrade.json" 2>/dev/null; }
phase_is() { [ "$(state_phase)" = "$1" ]; }
state_reason() { json_field reason <"$AGENT_DATA/upgrade.json" 2>/dev/null; }
prev_gone() { [ ! -e "$AGENT_BIN.prev" ] && [ ! -e "$AGENT_DATA/proxy-state.prev.json" ]; }
# gh_list: the one call that gets the token (the rest of the script has none in its environment).
gh_list() {
	if [ -n "$GHT" ]; then GH_TOKEN=$GHT gh release list --repo "$REPO" --exclude-drafts --limit 30 --json tagName; else gh release list --repo "$REPO" --exclude-drafts --limit 30 --json tagName; fi
}
prog_version() { "$AGENT_BIN" version --json 2>/dev/null | json_field version; }
hub_listening() { [ -n "$(ss -H -ltn 'sport = :7443' 2>/dev/null)" ]; }
ca_ready() { [ -s "$HUB_DATA/pki/ca.fingerprint" ]; }

hub_start() {
	systemd-run --quiet --unit "$HUB_UNIT" --collect --property=Restart=no \
		"$HUB_BIN" server --data "$HUB_DATA" --listen 127.0.0.1:18080 --https-listen 127.0.0.1:18443 \
		--agent-listen 127.0.0.1:7443 --agent-san 127.0.0.1 || die "could not start the throwaway hub"
	wait_for 90 hub_listening || die "the throwaway hub is not listening on 127.0.0.1:7443"
}

hub_stop() {
	systemctl stop "$HUB_UNIT" 2>/dev/null || true
	systemctl reset-failed "$HUB_UNIT" 2>/dev/null || true
	wait_for 30 hub_down || die "the throwaway hub did not stop"
}
hub_down() { ! hub_listening; }

# hub_setup TOKEN_FILE: the candidate's server, then a throwaway hub next to it and one enrollment token.
hub_setup() {
	say "installing the candidate server $VERSION (the throwaway hub)"
	sh "$INSTALL_SH" --version "$VERSION" --base-url "$BASE" --yes
	systemctl disable --now serverdock
	mkdir -p "$HUB_DATA"
	hub_start
	wait_for 60 ca_ready || die "the hub made no CA"
	hub_stop
	"$HUB_BIN" servers add "ci-$SHAPE" --data "$HUB_DATA" --expires 15m --server "$SERVER_URL" >"$WORK/sd-add.out" || die "servers add failed"
	tok=$(extract_token <"$WORK/sd-add.out")
	[ -n "$tok" ] || die "servers add printed no enrollment token"
	printf '::add-mask::%s\n' "$tok"
	printf '%s\n' "$tok" >"$1"
	tok=
	rm -f "$WORK/sd-add.out"
	hub_start
	FP=$(tr -d ' \t\r\n' <"$HUB_DATA/pki/ca.fingerprint")
	printf '%s\n' "$FP" | grep -Eq '^sha256:[0-9a-f]{64}$' || die "the hub CA fingerprint is not in the expected form"
}

# agent_install SCRIPT VERSION [BASE_URL_FLAGS...]: install an agent with the given install.sh.
agent_install() {
	a_script=$1 a_ver=$2
	shift 2
	# shellcheck disable=SC2086 # PROXY_FLAG is empty or one fixed word
	sh "$a_script" --agent --version "$a_ver" "$@" --server "$SERVER_URL" --ca-fingerprint "$FP" --enroll-token-file "$TOKFILE" $PROXY_FLAG
}

set_shape() {
	if [ "$SHAPE" = edge ]; then
		AGENT_BIN=$AGENT_DATA/bin/serverdock AGENT_SUB=agent PROXY_FLAG=--proxy
	else
		AGENT_BIN=$AGENT_DATA/bin/serverdock-agent AGENT_SUB='' PROXY_FLAG=''
	fi
}

# by_hand_upgrade ARGS...: the documented upgrade, as the agent user (it replaces its own file).
# shellcheck disable=SC2086 # AGENT_SUB is empty or one fixed word
by_hand_upgrade() { runuser -u "$AGENT_USER" -- "$AGENT_BIN" $AGENT_SUB upgrade "$@"; }

check_running() { # WANT_VERSION
	unit_active || die "$AGENT_UNIT is not active"
	got=$(prog_version)
	[ "$got" = "$1" ] || die "the program reports version [$got], expected [$1]"
}

edge_ports() {
	socks=$(ss -H -ltnp 2>/dev/null)
	for p in 80 443; do
		printf '%s\n' "$socks" | awk -v p="$p" '$4 ~ (":" p "$") && /serverdock/ {f = 1} END {exit !f}' || die "the edge agent does not hold TCP $p"
	done
}

# ---- the legs ----

leg_fresh() {
	TOKFILE=$WORK/sd-token
	hub_setup "$TOKFILE"
	say "installing the $SHAPE agent $VERSION with the candidate's install.sh"
	agent_install "$INSTALL_SH" "$VERSION" --base-url "$BASE"
	# Installed under this script's umask 077: the key directories must still be 0755 for the agent user.
	for d in /etc/serverdock-agent /etc/serverdock-agent/keys; do
		[ "$(stat -c %a "$d")" = 755 ] || die "$d is $(stat -c %a "$d") after an install under umask 077, expected 755"
	done
	wait_for 90 unit_active || die "$AGENT_UNIT is not active after the install"
	wait_for 90 connected_now || die "no \"connected to hub\" line after the install"
	check_running "$VERSION"
	[ ! -e "$TOKFILE" ] || die "the token file is still there after the install"
	if [ "$SHAPE" = edge ]; then edge_ports; fi
	say "installed and connected; checking that the upgrade refuses what it should"
	sum_before=$(sha256sum "$AGENT_BIN" | cut -d' ' -f1)
	for v in "$VERSION" 99.0.0; do
		if by_hand_upgrade --version "$v" --base-url "$BASE"; then die "upgrade --version $v should have been refused"; fi
	done
	[ "$(sha256sum "$AGENT_BIN" | cut -d' ' -f1)" = "$sum_before" ] || die "a refused upgrade changed the program"
	[ ! -e "$AGENT_BIN.prev" ] && [ ! -e "$AGENT_BIN.new" ] || die "a refused upgrade left a .prev or .new file"
	if [ -e "$AGENT_DATA/upgrade.json" ] && phase_is trial; then die "a refused upgrade left a live trial"; fi
	check_running "$VERSION"
	say "fresh leg ($SHAPE, $(uname -m)): $VERSION installs, connects and refuses a non-upgrade"
	summary "agent fresh leg ($SHAPE, $(uname -m)): $VERSION installed, connected, upgrade refusals held."
}

# resolve_prev prints the previous tag, or says why the leg skips (and returns 3).
resolve_prev() {
	command -v gh >/dev/null 2>&1 || die "gh is needed to find the previous release"
	json=$(gh_list) || die "could not list the releases of $REPO"
	PREV=$(printf '%s' "$json" | pick_prev "$TAG")
	if [ -z "$PREV" ]; then
		may_skip "$VERSION" || die "the candidate is past $FIRST_AGENT but no earlier agent release was found"
		skip_leg "there is no earlier release; nothing to upgrade from."
		return 3
	fi
	valid_tag "$PREV" || die "the previous release is not a release tag: $PREV"
	PREV_VER=${PREV#v}
	[ "$(ver_cmp "$PREV_VER" "$VERSION")" = -1 ] || die "the newest other release $PREV is not older than $TAG: this leg would not be an upgrade (the same rule as the server upgrade leg)"
	code=$(curl --proto '=https' --tlsv1.2 -sSL -r 0-0 -o /dev/null -w '%{http_code}' "https://github.com/$REPO/releases/download/$PREV/serverdock-agent-release.txt") || die "could not reach GitHub to look for the previous release's agent files"
	case $code in
	200 | 206) return 0 ;;
	404)
		if skip_prev "$PREV_VER"; then
			may_skip "$VERSION" || die "the candidate is past $FIRST_AGENT but no earlier agent release was found ($PREV is older than $FIRST_AGENT)"
			skip_leg "$PREV_VER is older than the first release with agents ($FIRST_AGENT); nothing to upgrade from."
			return 3
		fi
		die "$PREV has no serverdock-agent-release.txt, but a release from $FIRST_AGENT on must have agent files"
		;;
	*) die "looking for $PREV's agent files answered HTTP $code" ;;
	esac
}

skip_leg() {
	printf '%s\n' "::notice::agent upgrade leg skipped: $1"
	say "agent upgrade leg skipped: $1"
	summary "agent upgrade leg ($SHAPE, $(uname -m)) SKIPPED: $1 A skipped run closes no blocker."
}

leg_upgrade() {
	rc=0
	resolve_prev || rc=$?
	if [ "$rc" -eq 3 ]; then return 0; fi
	[ "$rc" -eq 0 ] || exit "$rc"
	say "upgrading the $SHAPE agent from $PREV_VER to $VERSION"
	TOKFILE=$WORK/sd-token
	hub_setup "$TOKFILE"
	curl --proto '=https' --tlsv1.2 -fsSL -o "$WORK/sd-prev-install.sh" "https://github.com/$REPO/releases/download/$PREV/install.sh" || die "could not download $PREV's install.sh"
	# A plain admin's umask (022): installers up to 0.1.1-rc.2 left /etc/serverdock-agent at 0700 under a
	# stricter one and their agent could not upgrade itself. The fresh leg keeps 077 and checks the fix.
	(umask 022 && agent_install "$WORK/sd-prev-install.sh" "$PREV_VER" --base-url "https://github.com/$REPO/releases")
	rm -f "$WORK/sd-prev-install.sh"
	wait_for 90 unit_active || die "the previous agent is not active"
	wait_for 90 connected_now || die "the previous agent did not connect"
	check_running "$PREV_VER"
	say "the previous agent $PREV_VER is installed and connected"

	crash_rollback
	timeout_rollback
	success_upgrade
	say "upgrade leg ($SHAPE, $(uname -m)): $PREV_VER -> $VERSION held, both rollbacks included"
	summary "agent upgrade leg ($SHAPE, $(uname -m)): $PREV_VER -> $VERSION; crash rollback ok ($PREV's guard), hub-timeout state $EXPECT ok, upgrade done."
}

# Step 3: the drop-in fails every start while the program on disk is the candidate, so the guard of the
# PREVIOUS release rolls back at the fourth start. It proves that guard, upgrader and unit limits, not that
# a crash inside the new program trips the guard (a unit test does).
crash_rollback() {
	say "crash rollback: the candidate's start is made to fail from outside"
	mkdir -p "$CI_DIR"
	chmod 0755 "$CI_DIR"
	cat >"$CI_DIR/fail-if-candidate" <<EOF
#!/bin/sh
# Test only (agent-legs.sh): fails while the program on disk is the candidate $VERSION.
case \$("$AGENT_BIN" version --json 2>/dev/null | tr -d ' \\n') in
*'"version":"$VERSION"'*) exit 1 ;;
esac
exit 0
EOF
	chmod 0755 "$CI_DIR/fail-if-candidate"
	mkdir -p "$DROPIN_DIR"
	printf '[Service]\nExecStartPre=+/bin/sh %s/fail-if-candidate\n' "$CI_DIR" >"$DROPIN"
	chmod 0644 "$DROPIN"
	systemctl daemon-reload
	t_crash=$(date +%s)
	by_hand_upgrade --version "$VERSION" --base-url "$BASE"
	systemctl reset-failed "$AGENT_UNIT" 2>/dev/null || true
	systemctl restart "$AGENT_UNIT" || true
	wait_for 180 phase_is rolled_back || die "the guard did not roll back (phase [$(state_phase)])"
	wait_for 90 unit_active || die "$AGENT_UNIT did not come back after the rollback"
	check_running "$PREV_VER"
	reason=$(state_reason)
	case $reason in
	*'failed to start 3 times'*) ;;
	*) die "the rollback reason is [$reason], expected it to say the new program failed to start 3 times" ;;
	esac
	tr -d ' \n\t' <"$AGENT_DATA/upgrade.json" | grep -qF '"attempts":3' || die "upgrade.json does not record attempts 3"
	wait_for 90 connected_now || die "no \"connected to hub\" line after the rollback"
	if [ "$SHAPE" = edge ]; then edge_ports; fi
	n=$(systemctl show -p NRestarts --value "$AGENT_UNIT")
	[ "$n" = 3 ] || die "NRestarts is [$n], expected exactly 3 (three failed starts, the guard acts at the fourth)"
	if journalctl -u "$AGENT_UNIT" --since "@$t_crash" --no-pager 2>/dev/null | grep -qi 'start-limit-hit\|Start request repeated too quickly'; then die "the unit hit its start limit"; fi
	rm -f "$DROPIN" "$CI_DIR/fail-if-candidate"
	rmdir "$DROPIN_DIR" "$CI_DIR" 2>/dev/null || true
	systemctl daemon-reload
	say "crash rollback ok: rolled back after 3 failed starts, $PREV_VER running"
}

# Step 4: no hub for the whole trial (5 minutes): the new program exits 75, the guard decides at the next start.
timeout_rollback() {
	say "hub-timeout rollback: the hub is stopped for the whole 5-minute trial"
	hub_stop
	by_hand_upgrade --version "$VERSION" --base-url "$BASE"
	floor=$(json_field floor <"$AGENT_DATA/upgrade.json")
	[ -n "$floor" ] || die "upgrade.json holds no floor"
	EXPECT=$(expect_phase "$floor" "$PREV_VER")
	say "the candidate's floor is $floor and the previous version is $PREV_VER: expecting $EXPECT"
	systemctl reset-failed "$AGENT_UNIT" 2>/dev/null || true
	t_trial=$(date +%s)
	systemctl restart "$AGENT_UNIT" || true
	wait_for 540 phase_is "$EXPECT" || die "expected phase $EXPECT, found [$(state_phase)]"
	waited=$(($(date +%s) - t_trial))
	[ "$waited" -ge 300 ] || die "the phase changed to $EXPECT after $waited s; the trial must last the full 300 s"
	reason=$(state_reason)
	if [ "$EXPECT" = rolled_back ]; then want='did not answer within five minutes'; else want='kept, because'; fi
	case $reason in
	*"$want"*) ;;
	*) die "the reason is [$reason], expected it to contain [$want]" ;;
	esac
	wait_for 60 unit_active || die "$AGENT_UNIT is not active after the trial"
	if [ "$EXPECT" = rolled_back ]; then check_running "$PREV_VER"; else check_running "$VERSION"; fi
	hub_start
	wait_for 180 unit_active || die "$AGENT_UNIT is not active after the hub came back"
	wait_for 180 connected_now || die "no \"connected to hub\" line after the hub came back"
	if [ "$EXPECT" != rolled_back ]; then
		wait_for 120 phase_is 'done' || die "kept path: expected phase done after the hub came back, found [$(state_phase)]"
		wait_for 10 prev_gone || die "kept path: a .prev file is still there after phase done"
	fi
	say "hub-timeout ok: $EXPECT"
}

# Step 5: the upgrade that works.
success_upgrade() {
	if [ "$EXPECT" != rolled_back ]; then
		say "the candidate is already running (kept below the floor); no separate success upgrade"
		return 0
	fi
	by_hand_upgrade --version "$VERSION" --base-url "$BASE"
	systemctl restart "$AGENT_UNIT"
	wait_for 120 phase_is 'done' || die "expected phase done, found [$(state_phase)]"
	check_running "$VERSION"
	wait_for 10 prev_gone || die "a .prev file or proxy-state.prev.json is still there after a successful upgrade"
	wait_for 90 unit_active || die "$AGENT_UNIT is not active after the upgrade"
	wait_for 90 connected_now || die "no \"connected to hub\" line after the upgrade"
	if [ "$SHAPE" = edge ]; then edge_ports; fi
	say "successful upgrade ok: done, $VERSION running"
}

# ---- command line ----

main() {
	GHT=${GH_TOKEN:-}
	unset GH_TOKEN
	[ $# -ge 1 ] || usage_die "a command is needed"
	mode=$1
	shift
	case $mode in
	selftest)
		[ $# -eq 0 ] || usage_die "selftest takes no options"
		selftest
		exit $?
		;;
	fresh | upgrade) ;;
	*) usage_die "unknown command: $mode" ;;
	esac
	while [ $# -gt 0 ]; do
		[ $# -ge 2 ] || usage_die "$1 needs a value"
		case $1 in
		--shape) SHAPE=$2 ;;
		--tag) TAG=$2 ;;
		--base) BASE=$2 ;;
		--install-sh) INSTALL_SH=$2 ;;
		--work-dir) WORK=$2 ;;
		--summary) SUMMARY=$2 ;;
		--repo) REPO=$2 ;;
		*) usage_die "unknown option: $1" ;;
		esac
		shift 2
	done
	valid_shape "$SHAPE" || usage_die "--shape must be worker or edge"
	valid_tag "$TAG" || usage_die "--tag is not a release tag"
	valid_base "$BASE" || usage_die "--base must be https://... or http://127.0.0.1:PORT"
	valid_abs "$INSTALL_SH" && [ -f "$INSTALL_SH" ] && [ ! -L "$INSTALL_SH" ] || usage_die "--install-sh must be an absolute path to a regular file"
	valid_abs "$WORK" && [ -d "$WORK" ] || usage_die "--work-dir must be an existing absolute directory"
	if [ -n "$SUMMARY" ]; then valid_abs "$SUMMARY" && [ ! -L "$SUMMARY" ] || usage_die "--summary must be an absolute path"; fi
	if [ "$mode" = upgrade ]; then valid_repo "$REPO" || usage_die "--repo must be OWNER/NAME"; fi
	VERSION=${TAG#v}
	set_shape
	trap on_exit EXIT
	trap 'exit 130' INT
	trap 'exit 143' TERM
	need_host
	if [ "$mode" = fresh ]; then leg_fresh; else leg_upgrade; fi
}

main "$@"
