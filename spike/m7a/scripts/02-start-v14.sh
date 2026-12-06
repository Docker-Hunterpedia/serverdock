#!/bin/sh
# V14 (approximation): time from `systemctl start` to the first successful health request
# through the real path (GET /healthz on the loopback HTTPS listener, Host: 127.0.0.1).
# The binary under test has no sd_notify yet, so this is what step 2's READY will wait for,
# minus resolving interrupted jobs and the migration heartbeat. Run as root.
set -u
N=${N:-5}
install -m 0644 /home/admin/serverdock.service /etc/systemd/system/serverdock.service
systemctl daemon-reload
for i in $(seq 1 "$N"); do
  systemctl stop serverdock 2>/dev/null
  sleep 2
  t0=$(date +%s.%N)
  systemctl start --no-block serverdock
  while :; do
    code=$(curl -sk -o /dev/null -w '%{http_code}' --max-time 1 https://127.0.0.1/healthz 2>/dev/null)
    [ "$code" = 200 ] && break
    sleep 0.05
  done
  t1=$(date +%s.%N)
  ar=$(systemctl show -p ActiveEnterTimestampMonotonic -p ExecMainStartTimestampMonotonic serverdock | tr '\n' ' ')
  echo "run $i: start -> first 200 healthz: $(echo "$t1 - $t0" | bc) s  ($ar)"
done
