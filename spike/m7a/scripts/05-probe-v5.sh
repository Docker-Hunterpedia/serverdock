#!/bin/sh
# V1, V2, V3, V8 per-line effect probe, V5 bind-root checks inside the namespace, V15.
# Run as root with the serverdock service running (03-smoke.sh left a signed-in server).
set -u
say() { printf '\n=== %s\n' "$*"; }
G=$(getent group docker | cut -d: -f3)
UF=/etc/systemd/system/serverdock-probe.service

say "probe 1: baseline, same user and groups, NO sandbox (so ports 80 and 443 fail without the capability)"
systemctl stop serverdock
setpriv --reuid=serverdock --regid=serverdock --groups="$G" /var/lib/serverdock/bin/probe > /home/admin/out/probe-baseline.txt 2>&1
cat /home/admin/out/probe-baseline.txt

say "probe 2: under the unit's sandbox (the draft unit with ExecStart=probe, Type=oneshot; every hardening line unchanged)"
sed -e 's/^Type=simple/Type=oneshot/' -e '/^EnvironmentFile=/d' -e '/^Restart/d' -e '/^StartLimit/d' \
    -e 's|^ExecStart=.*|ExecStart=/var/lib/serverdock/bin/probe|' /home/admin/serverdock.service > $UF
systemctl daemon-reload
systemctl start serverdock-probe.service
journalctl -u serverdock-probe.service --no-pager -o cat --since "-1 min" > /home/admin/out/probe-unit.txt
cat /home/admin/out/probe-unit.txt
say "diff baseline -> unit (lines that differ: the sandbox's effect)"
diff /home/admin/out/probe-baseline.txt /home/admin/out/probe-unit.txt | grep '^[<>]' | cut -c1-200
rm -f $UF; systemctl daemon-reload

say "V8: what the running unit has applied"
systemctl start serverdock; sleep 3
PID=$(systemctl show -p MainPID --value serverdock)
echo "oom_score_adj: $(cat /proc/$PID/oom_score_adj)   oom_score: $(cat /proc/$PID/oom_score)"
echo "GODEBUG in the process environment: $(tr '\0' '\n' < /proc/$PID/environ | grep '^GODEBUG=')"
echo "THP: setting $(cat /sys/kernel/mm/transparent_hugepage/enabled); AnonHugePages of the process: $(grep AnonHugePages /proc/$PID/smaps_rollup)"
grep -E 'NoNewPrivs|Seccomp|Cap(Inh|Prm|Eff|Bnd|Amb)' /proc/$PID/status
echo "--- the unit's effective properties (systemctl show)"
systemctl show serverdock -p Type -p User -p SupplementaryGroupsAsString -p NoNewPrivileges -p ProtectSystem -p ProtectHome -p PrivateTmp -p PrivateDevices -p PrivateIPC -p RemoveIPC -p ProtectProc -p NoExecPaths -p ExecPaths -p ProtectKernelTunables -p ProtectKernelModules -p ProtectKernelLogs -p ProtectControlGroups -p ProtectHostname -p ProtectClock -p RestrictNamespaces -p RestrictRealtime -p RestrictSUIDSGID -p LockPersonality -p MemoryDenyWriteExecute -p SystemCallArchitectures -p SystemCallErrorNumber -p UMask -p MemoryMax -p OOMScoreAdjust -p AmbientCapabilities -p CapabilityBoundingSet -p ReadWritePaths -p RestrictAddressFamilies 2>&1 | sed 's/^/  /'
systemctl show serverdock -p SystemCallFilter | cut -c1-200 | sed 's/^/  /'

say "V5: the mount table as the service sees it (nsenter into the main PID) versus the host"
for m in / /home /srv/sd-bind-t /run /var/lib/serverdock /tmp /etc; do
  printf '%-22s host:      %s\n' $m "$(findmnt -n -o OPTIONS --target $m 2>/dev/null | head -1)"
  printf '%-22s namespace: %s\n' '' "$(findmnt -N "$PID" -n -o OPTIONS --target $m 2>/dev/null | head -1)"
done
echo "--- raw mountinfo lines for those mount points, in the service's namespace (read from /proc/PID/mountinfo)"
awk '$5=="/" || $5=="/home" || $5=="/srv/sd-bind-t" || $5=="/run" || $5=="/var/lib/serverdock" || $5=="/var/lib/docker" {print $5, $6}' /proc/$PID/mountinfo
echo "--- does nsenter -m into the service even work? (exec is denied there by NoExecPaths=/)"
nsenter -t "$PID" -m true 2>&1 | head -2
echo "--- namespace ids on the host: ipc $(readlink /proc/1/ns/ipc)  mnt $(readlink /proc/1/ns/mnt)  (the probe's are in the rows above)"
echo "--- the server's own bind-root warnings and checks at start"
journalctl -u serverdock -n 60 --no-pager -o cat | grep -i 'bind' | cut -c1-260 | tail -4

say "V5: bind-source rules inside the sandbox (services.set_volumes on a throwaway service)"
install -d -m 0750 -o root -g serverdock /srv/sd-bind-t/chk /srv/sd-bind-t/chk2 /home/sd-bind-h/chk
install -d -m 0755 -o root -g root /srv/sd-bind-t/open
install -d -m 0750 -o admin -g admin /home/sd-bind-h/foreign
ln -sfn /srv/sd-bind-t/chk2 /srv/sd-bind-t/link-in
ln -sfn /etc /srv/sd-bind-t/link-out
ln -sfn /srv/sd-bind-t/chk2 /home/sd-bind-h/link-cross
TOK=/home/admin/smoke.state
/home/admin/smoke-linux-amd64 -addr 127.0.0.1:443 -state $TOK bindchecks

say "V15: can the service user statfs Docker's data root?"
echo "as the unit (probe above): see the V15 rows"; grep 'V15' /home/admin/out/probe-unit.txt
echo "as serverdock, no sandbox:"; grep 'V15' /home/admin/out/probe-baseline.txt
echo "perms: $(stat -c '%A %U:%G %n' /var/lib/docker /var/lib/docker/overlay2 /var/lib)"
echo "Docker's /info says: $(curl -s --unix-socket /var/run/docker.sock http://d/info | jq -r '.DockerRootDir')"
