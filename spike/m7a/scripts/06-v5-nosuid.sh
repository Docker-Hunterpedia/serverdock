#!/bin/sh
# V5 follow-up: which unit line makes `/` show "nosuid", "ro" and "noexec" in the service's mount
# namespace, so that the server's own nosuid,nodev bind-root warning cannot see the host's real
# flags? A throwaway unit runs findmnt with (a) all hardening lines of the draft unit except
# NoExecPaths/ExecPaths (they would block exec of findmnt), then (b) with each line left out in
# turn, and (c) NoExecPaths=/ alone. Run as root.
set -u
T=/home/sd-bind-h
U=sd-spike-mnt
UF=/etc/systemd/system/$U.service
HARD='^(NoNewPrivileges|ProtectSystem|ReadWritePaths|ProtectHome|PrivateTmp|PrivateDevices|PrivateIPC|RemoveIPC|ProtectProc|ProtectKernel|ProtectControlGroups|ProtectHostname|ProtectClock|RestrictNamespaces|RestrictRealtime|RestrictSUIDSGID|LockPersonality|MemoryDenyWriteExecute|RestrictAddressFamilies|SystemCallArchitectures|SystemCallFilter|SystemCallErrorNumber|UMask|CapabilityBoundingSet|AmbientCapabilities|User|Group|SupplementaryGroups)='
try() { # try LABEL EXCLUDE-REGEX [EXTRA LINE]
  { echo '[Service]'; echo 'Type=oneshot'
    sed -n '/^\[Service\]/,/^\[Install\]/p' /home/admin/serverdock.service | grep -E "$HARD" | grep -Ev "^($2)=" 
    [ -n "${3:-}" ] && echo "$3"
    echo "ExecStart=/usr/bin/findmnt -n -o OPTIONS --target $T"; } > $UF
  systemctl daemon-reload
  systemctl start $U 2>&1 | head -2
  printf '%-52s -> %s\n' "$1" "$(journalctl -u $U --no-pager -o cat --since -20s | grep -E '^(ro|rw)' | tail -1)"
}
echo "host: $(findmnt -n -o OPTIONS --target $T)"
try "all hardening lines (without NoExecPaths)" 'NOMATCHXX'
for x in NoNewPrivileges ProtectSystem ProtectHome PrivateTmp PrivateDevices PrivateIPC ProtectProc ProtectKernelTunables ProtectKernelModules ProtectKernelLogs ProtectControlGroups ProtectHostname ProtectClock RestrictNamespaces RestrictSUIDSGID LockPersonality MemoryDenyWriteExecute ReadWritePaths 'User|Group|SupplementaryGroups|AmbientCapabilities|CapabilityBoundingSet'; do
  try "all, without $x" "$x"
done
try "only NoExecPaths=/ (+ExecPaths=/usr/bin/)" '.*' "$(printf 'NoExecPaths=/\nExecPaths=/usr/bin/ /usr/lib/ /lib/ /lib64/')"
try "only User=serverdock" '.*' 'User=serverdock'
try "only NoNewPrivileges=yes" '.*' 'NoNewPrivileges=yes'
try "only ProtectSystem=strict" '.*' 'ProtectSystem=strict'
rm -f $UF; systemctl daemon-reload
