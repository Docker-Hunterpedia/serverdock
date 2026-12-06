#!/bin/bash
# Footprint: S2-shaped idle RSS (server + embedded proxy + local agent connected to the real
# Docker socket, no apps) under the draft unit versus a plain run of the same binary as the
# same user with the same capability and groups but no sandbox and no GODEBUG. Warm-up 120 s,
# then 30 samples 5 s apart (the bench uses 300 s; this is shorter, labelled so). Run as root.
set -u
WARM=${WARM:-120}; N=${N:-30}
G=$(getent group docker | cut -d: -f3)
echo "THP: $(cat /sys/kernel/mm/transparent_hugepage/enabled)   defrag: $(cat /sys/kernel/mm/transparent_hugepage/defrag)   shmem_enabled: $(cat /sys/kernel/mm/transparent_hugepage/shmem_enabled)"
echo "binary: $(sha256sum /var/lib/serverdock/bin/serverdock | cut -c1-16)  $(stat -c %s /var/lib/serverdock/bin/serverdock) bytes; MemTotal $(awk '/MemTotal/{print $2}' /proc/meminfo) kB"
wipe() { find /var/lib/serverdock -mindepth 1 -maxdepth 1 ! -name bin -exec rm -rf {} +; }
sample() { # sample PID LABEL
  rss=(); anon=(); file=(); shm=(); cpu0=$(awk '{print $14+$15}' /proc/$1/stat)
  for i in $(seq 1 $N); do
    rss+=($(awk '/^VmRSS/{print $2}' /proc/$1/status)); anon+=($(awk '/^RssAnon/{print $2}' /proc/$1/status))
    file+=($(awk '/^RssFile/{print $2}' /proc/$1/status)); shm+=($(awk '/^RssShmem/{print $2}' /proc/$1/status))
    sleep 5
  done
  cpu1=$(awk '{print $14+$15}' /proc/$1/stat)
  med() { printf '%s\n' "$@" | sort -n | awk '{a[NR]=$1} END{print a[int((NR+1)/2)]}'; }
  printf '%-34s VmRSS median %6d kB (%.1f MB)  min %d max %d | RssAnon %d RssFile %d RssShmem %d | threads %s | cpu ticks over window %d (%.3f %% of one core)\n' \
    "$2" "$(med "${rss[@]}")" "$(echo "$(med "${rss[@]}") / 1024" | bc -l)" "$(printf '%s\n' "${rss[@]}" | sort -n | head -1)" "$(printf '%s\n' "${rss[@]}" | sort -n | tail -1)" \
    "$(med "${anon[@]}")" "$(med "${file[@]}")" "$(med "${shm[@]}")" "$(awk '/^Threads/{print $2}' /proc/$1/status)" $((cpu1-cpu0)) "$(echo "($cpu1-$cpu0) / 100 / ($N*5) * 100" | bc -l)"
}
for round in 1 2; do
  echo "=== round $round"
  systemctl stop serverdock 2>/dev/null; wipe
  systemctl start serverdock; sleep $WARM
  PID=$(systemctl show -p MainPID --value serverdock)
  sample $PID "under the unit (hardened)"
  echo "   unit memory.current: $(cat /sys/fs/cgroup/system.slice/serverdock.service/memory.current) B; THP AnonHugePages: $(awk '/AnonHugePages/{print $2}' /proc/$PID/smaps_rollup) kB"
  systemctl stop serverdock; wipe
  setpriv --reuid=serverdock --regid=serverdock --groups="$G" --inh-caps=+net_bind_service --ambient-caps=+net_bind_service \
    env -i HOME=/var/lib/serverdock PATH=/usr/bin:/bin /var/lib/serverdock/bin/serverdock server --data /var/lib/serverdock \
    --tls-issuer internal --allow-loopback-registry --bind-root /srv/sd-bind-t --bind-root /home/sd-bind-h > /home/admin/out/plain-run.log 2>&1 &
  sleep $WARM
  PID=$(pgrep -u serverdock -f 'serverdock server' | head -1)
  sample "$PID" "plain run (no sandbox, no GODEBUG)"
  echo "   THP AnonHugePages: $(awk '/AnonHugePages/{print $2}' /proc/$PID/smaps_rollup) kB; GODEBUG in env: '$(tr '\0' '\n' < /proc/$PID/environ | grep -c '^GODEBUG=')' entries"
  kill "$PID"; sleep 3; wipe
done
systemctl start serverdock
