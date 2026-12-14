#!/bin/sh
# Tests for agent-legs.sh: its own selftest (the pure decision logic) and the refusals of its command line.
# No root, no network, no install. Run: .github/scripts/agent-legs_test.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
script=$here/agent-legs.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0
fail() { echo "FAIL: $1" >&2; fails=$((fails + 1)); }

sh "$script" selftest >"$tmp/selftest.out" 2>&1 || { cat "$tmp/selftest.out" >&2; fail "selftest"; }

# The file's own rules: umask first, no tracing.
[ "$(grep -v '^#' "$script" | grep -v '^$' | head -n 1)" = "umask 077" ] || fail "umask 077 must be the first command"
if grep -Eq '^[[:space:]]*set -[a-z]*x|set -o xtrace' "$script"; then fail "the script must never trace (set -x)"; fi

# Static checks, where the tools exist (ubuntu-latest has both; SERVERDOCK_SCRIPT_TOOLS makes a missing one a failure).
for f in agent-legs.sh agent-legs_test.sh; do
	if command -v shellcheck >/dev/null 2>&1; then
		shellcheck -s sh "$here/$f" || fail "shellcheck $f"
	elif [ -n "${SERVERDOCK_SCRIPT_TOOLS:-}" ]; then
		fail "shellcheck is missing"
	fi
	if command -v dash >/dev/null 2>&1; then
		dash -n "$here/$f" || fail "dash -n $f"
	elif [ -n "${SERVERDOCK_SCRIPT_TOOLS:-}" ]; then
		fail "dash is missing"
	fi
done

# A bad command line is refused (exit 2) before anything runs.
: >"$tmp/install.sh"
refuse() { # NAME args...
	name=$1
	shift
	rc=0
	sh "$script" "$@" >"$tmp/out" 2>&1 || rc=$?
	[ "$rc" -eq 2 ] || fail "$name: exit $rc, want 2"
}
rel=https://github.com/o/r/releases
refuse "no command"
refuse "unknown command" bogus
refuse "selftest with options" selftest --x y
refuse "bad shape" fresh --shape proxy --tag v0.1.1 --base "$rel" --install-sh "$tmp/install.sh" --work-dir "$tmp"
refuse "bad tag" fresh --shape worker --tag 'v0.1.1;id' --base "$rel" --install-sh "$tmp/install.sh" --work-dir "$tmp"
refuse "bad base" fresh --shape worker --tag v0.1.1 --base http://example.com --install-sh "$tmp/install.sh" --work-dir "$tmp"
refuse "relative work dir" fresh --shape worker --tag v0.1.1 --base "$rel" --install-sh "$tmp/install.sh" --work-dir relative
refuse "missing work dir" fresh --shape worker --tag v0.1.1 --base "$rel" --install-sh "$tmp/install.sh" --work-dir "$tmp/none"
refuse "missing install.sh" fresh --shape worker --tag v0.1.1 --base "$rel" --install-sh "$tmp/none.sh" --work-dir "$tmp"
refuse "upgrade without a repo" upgrade --shape worker --tag v0.1.1 --base "$rel" --install-sh "$tmp/install.sh" --work-dir "$tmp"
refuse "bad repo" upgrade --shape worker --tag v0.1.1 --base "$rel" --install-sh "$tmp/install.sh" --work-dir "$tmp" --repo 'a b/c'
refuse "unknown option" fresh --shape worker --tag v0.1.1 --base "$rel" --install-sh "$tmp/install.sh" --work-dir "$tmp" --verbose yes
refuse "option without a value" fresh --shape worker --tag v0.1.1 --base "$rel" --install-sh "$tmp/install.sh" --work-dir "$tmp" --summary

if [ "$fails" -ne 0 ]; then
	echo "agent-legs_test: $fails failure(s)" >&2
	exit 1
fi
echo "agent-legs_test: ok"
