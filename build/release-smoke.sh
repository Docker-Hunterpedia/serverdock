#!/bin/sh
# Release smoke (plan 0009 D21 item 2): runs one built binary and says READY only after systemd
# reports the unit active. Usage: release-smoke.sh BINARY VERSION [COMMIT]
#   1. `version --json` names VERSION (and COMMIT when given) and this machine's architecture;
#   2. a transient systemd unit of Type=notify starts `serverdock server` on loopback high ports with a
#      throwaway data directory; systemd-run returns only when the server has sent READY=1 (or failed);
#   3. the unit is active, then it is stopped and removed.
# Needs root and systemd (the CI runners have both). Nothing is printed as passed before it has passed.
set -eu
PATH=/usr/sbin:/usr/bin:/sbin:/bin
export PATH

bin=${1:?usage: release-smoke.sh BINARY VERSION [COMMIT]}
want_version=${2:?usage: release-smoke.sh BINARY VERSION [COMMIT]}
want_commit=${3:-}
unit=serverdock-smoke-$$
data=$(mktemp -d /var/tmp/serverdock-smoke.XXXXXX)

cleanup() {
	systemctl stop "$unit.service" >/dev/null 2>&1 || true
	systemctl reset-failed "$unit.service" >/dev/null 2>&1 || true
	rm -rf -- "$data"
}
trap cleanup EXIT

case $(uname -m) in x86_64) arch=amd64 ;; aarch64 | arm64) arch=arm64 ;; *) echo "smoke: unsupported architecture $(uname -m)" >&2; exit 1 ;; esac

[ -x "$bin" ] || chmod 0755 "$bin"
json=$("$bin" version --json)
printf '%s\n' "$json"
printf '%s\n' "$json" | grep -q "\"version\": *\"$want_version\"" || { echo "smoke: version is not $want_version" >&2; exit 1; }
printf '%s\n' "$json" | grep -q "\"arch\": *\"$arch\"" || { echo "smoke: the binary is not built for $arch" >&2; exit 1; }
printf '%s\n' "$json" | grep -q '"ui": *"spa"' || { echo "smoke: the binary does not embed the app (ui is not spa)" >&2; exit 1; }
if [ -n "$want_commit" ]; then
	printf '%s\n' "$json" | grep -q "\"commit\": *\"$want_commit\"" || { echo "smoke: the binary was not built from commit $want_commit" >&2; exit 1; }
fi

chmod 0700 "$data"
# systemd-run waits for a Type=notify unit's start job: it returns 0 only after READY=1, and fails
# when the unit exits first or does not become ready within TimeoutStartSec.
timeout 150 systemd-run --quiet --unit="$unit" --collect \
	--property=Type=notify --property=NotifyAccess=main --property=TimeoutStartSec=120 \
	"$bin" server --data "$data" --listen 127.0.0.1:18080 --https-listen 127.0.0.1:18443 \
	--docker-socket /nonexistent/serverdock-smoke.sock \
	|| { echo "smoke: the server did not reach READY" >&2; journalctl -u "$unit.service" --no-pager -n 40 >&2 || true; exit 1; }

state=$(systemctl show -p ActiveState --value "$unit.service")
[ "$state" = active ] || { echo "smoke: the unit is $state, not active" >&2; journalctl -u "$unit.service" --no-pager -n 40 >&2 || true; exit 1; }
echo "smoke: READY on $arch (unit $unit is active)"
