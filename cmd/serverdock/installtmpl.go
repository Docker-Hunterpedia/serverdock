package main

import (
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// The files the installer writes: the unit, server.env and the root wrapper.

// unitHeader is the first line of our unit. A unit without it is not ours and is never replaced.
const unitHeader = checks.UnitHeader

// unitTemplate is the unit of plan 0009 (as step 1 tested it, with Type=notify and the
// Revision 3 memory lines). GROUP is replaced by the checked Docker group; nothing else varies.
// internal/checks' unitWanted must stay true for it (TestUnitMatchesDoctorsExpectations).
// StartLimitBurst: an update that is rolled back is update.MaxAttempts+1 starts. There is room for two of
// those and two other starts; systemd refuses the next one for good, and the panel and every site stay down.
const unitTemplate = unitHeader + `
# Put your changes in a drop-in (systemctl edit serverdock) or in /etc/serverdock/server.env.
[Unit]
Description=ServerDock server manager
Documentation=https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/install.md
Wants=network-online.target docker.service
After=network-online.target docker.service
StartLimitIntervalSec=10min
StartLimitBurst=10

[Service]
Type=notify
NotifyAccess=main
User=serverdock
Group=serverdock
SupplementaryGroups=GROUP
EnvironmentFile=-/etc/serverdock/server.env
Environment=GODEBUG=disablethp=1
ExecStart=/var/lib/serverdock/bin/serverdock server --data /var/lib/serverdock $SERVERDOCK_FLAGS
Restart=always
RestartSec=5s
RestartPreventExitStatus=78
TimeoutStartSec=120s
TimeoutStopSec=60s
MemoryHigh=256M
MemoryMax=384M
OOMPolicy=continue
OOMScoreAdjust=-500
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=yes
ProtectSystem=strict
ReadWritePaths=/var/lib/serverdock
ProtectHome=read-only
PrivateTmp=yes
PrivateDevices=yes
PrivateIPC=yes
RemoveIPC=yes
ProtectProc=invisible
NoExecPaths=/
ExecPaths=/var/lib/serverdock/bin/
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectHostname=yes
ProtectClock=yes
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK
SystemCallArchitectures=native
SystemCallFilter=@system-service
SystemCallErrorNumber=EPERM
UMask=0077

[Install]
WantedBy=multi-user.target
`

// unitText is the unit for a Docker group that already passed validDockerGroup.
func unitText(group string) string {
	return strings.Replace(unitTemplate, "SupplementaryGroups=GROUP", "SupplementaryGroups="+group, 1)
}

// serverEnvTemplate is written once, when /etc/serverdock/server.env is missing, and never touched again.
const serverEnvTemplate = `# ServerDock server flags. Edit, then: sudo systemctl restart serverdock
# One line, flags separated by spaces; values cannot contain spaces.
# Examples: --panel-host panel.example.com   --bind-root /srv/serverdock
# Never put secrets here.
SERVERDOCK_FLAGS=
`

// wrapperScript is /usr/local/bin/serverdock (plan 0009 D4b): POSIX sh, at most 80 lines.
// It is the only way root runs the installed binary (SEC C4). For root it copies every
// signed manifest and signature once into a root-only temp directory under the cache,
// verifies the copies (at most 4 candidates) against /etc/serverdock/keys (minus keys/retired) and takes the
// version and this arch's hash from the same copies, ignores manifests below the floor,
// then runs cache/<sha256> when exactly one manifest verifies and the cache has it, and
// otherwise copies the binary, hashes the copy and caches it. Step 7 tests its behaviour.
const wrapperScript = `#!/bin/sh
# Written by ` + "`serverdock install`" + `; replaced on every install. Root runs the installed program only through this file.
PATH=/usr/sbin:/usr/bin:/sbin:/bin
export PATH
set -eu
DATA=/var/lib/serverdock
CLI=/var/lib/serverdock-cli
KEYS=/etc/serverdock/keys
BIN=$DATA/bin/serverdock
die() { echo "serverdock: $*" >&2; exit 1; }
[ "$(id -u)" -eq 0 ] || exec "$BIN" "$@"
case $(uname -m) in x86_64) A=amd64 ;; aarch64) A=arm64 ;; *) die "unsupported architecture" ;; esac
umask 077
# vlt A B: true when version A is lower than version B (a pre-release is lower than its release).
vlt() { awk -v a="$1" -v b="$2" 'function c(s, r) { sub(/-.*/, "", s); split(s, r, "."); return 0 } BEGIN { c(a, x); c(b, y); for (i = 1; i <= 3; i++) { if (x[i] + 0 < y[i] + 0) exit 0; if (x[i] + 0 > y[i] + 0) exit 1 } if (a ~ /-/ && b !~ /-/) exit 0; exit 1 }'; }
bad() { die "the installed binary does not match a signed manifest; repair with install.sh --reinstall (verify it first: docs/install.md)"; }
[ -d "$CLI" ] && [ ! -L "$CLI" ] && [ "$(stat -c %u:%a "$CLI")" = 0:700 ] || die "$CLI is not a root-only directory"
# Only old temp folders of this wrapper: the second folder is shared, so there only its own name.
find "$CLI" -maxdepth 1 -name 'tmp.*' -mmin +60 -exec rm -rf {} + 2>/dev/null || true
find /run -maxdepth 1 -name 'serverdock-cli.*' -mmin +60 -exec rm -rf {} + 2>/dev/null || true
B=; T=$(mktemp -d "$CLI/tmp.XXXXXX") || T=; trap 'rm -rf $T $B' EXIT; trap 'exit 130' INT TERM
# Only with no room left, the two small manifest files go to /run: "serverdock firewall off" must start on a full disk.
if ! { [ -n "$T" ] && head -c 65536 /dev/zero >"$T/room" 2>/dev/null && rm "$T/room"; }; then
  [ -z "$T" ] || rm -rf "$T"
  T=$(mktemp -d /run/serverdock-cli.XXXXXX)
fi
floor=0.0.0; [ ! -f /etc/serverdock/floor ] || floor=$(head -c 64 /etc/serverdock/floor | tr -d ' \n')
hashes=; sizes=; cnt=0; n=0
for m in "$DATA"/bin/serverdock-release-*.txt; do
  n=$((n + 1))
  [ "$n" -le 4 ] || die "more than 4 manifest files in $DATA/bin; remove the old ones, or repair with install.sh --reinstall (docs/install.md)"
  [ -f "$m" ] && [ ! -L "$m" ] && [ -f "$m.sig" ] && [ ! -L "$m.sig" ] || continue
  { timeout --foreground 5 head -c 16385 "$m" >"$T/$n.txt" && timeout --foreground 5 head -c 81 "$m.sig" >"$T/$n.sig"; } || continue
  [ "$(wc -c <"$T/$n.txt")" -le 16384 ] && [ "$(wc -c <"$T/$n.sig")" -le 80 ] || continue
  for k in "$KEYS"/*.pem; do
    [ -f "$k" ] && [ ! -L "$k" ] || continue
    id=${k##*/}; id=${id%.pem}
    printf %s "$id" | grep -qx '[0-9a-f]\{16\}' || continue
    ! tr -d ' \t\r' 2>/dev/null <"$KEYS/retired" | grep -qxF "$id" || continue
    out=$(openssl dgst -sha256 -verify "$k" -signature "$T/$n.sig" "$T/$n.txt" 2>&1) && [ "$out" = "Verified OK" ] || continue
    # The keys sign other files too (the news file): only a manifest, of any format number, is read.
    head -n 1 "$T/$n.txt" | grep -aqx 'serverdock-release-manifest [0-9][0-9]*' || break
    v=$(sed -n 's/^version \(.*\)$/\1/p' "$T/$n.txt" | head -n 1)
    ! vlt "$v" "$floor" || break
    line=$(sed -n "s/^file serverdock-linux-$A linux $A \([0-9]*\) \([0-9a-f]\{64\}\)\$/\1 \2/p" "$T/$n.txt")
    [ -n "$line" ] && { sizes="$sizes ${line%% *}"; hashes="$hashes ${line##* }"; cnt=$((cnt + 1)); }
    break
  done
done
[ "$cnt" -ge 1 ] || bad
first=${hashes# }; first=${first%% *}
if [ "$cnt" -eq 1 ] && [ -f "$CLI/cache/$first" ] && [ ! -L "$CLI/cache/$first" ]; then
  rm -rf "$T"; trap - EXIT INT TERM; exec "$CLI/cache/$first" "$@"
fi
[ -f "$BIN" ] && [ ! -L "$BIN" ] || die "no installed binary"
cap=0; for s in $sizes; do [ "$s" -le "$cap" ] || cap=$s; done
B=$(mktemp -d "$CLI/tmp.XXXXXX")
timeout --foreground 30 head -c $((2 * cap + 1)) "$BIN" >"$B/bin" || bad
[ "$(wc -c <"$B/bin")" -le $((2 * cap)) ] || bad
chmod 0700 "$B/bin"
g=$(sha256sum "$B/bin" | cut -d' ' -f1)
case $g in *[!0-9a-f]*) bad ;; esac
[ "${#g}" -eq 64 ] || bad
case "$hashes " in *" $g "*) ;; *) bad ;; esac
mkdir -m 0700 "$CLI/cache" 2>/dev/null || [ -d "$CLI/cache" ] || die "cannot create the cache"
mv "$B/bin" "$CLI/cache/$g"
find "$CLI/cache" -type f ! -name "$g" -delete
rm -rf "$T" "$B"; trap - EXIT INT TERM; exec "$CLI/cache/$g" "$@"
`
