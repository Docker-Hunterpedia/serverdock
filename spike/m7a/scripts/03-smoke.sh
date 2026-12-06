#!/bin/sh
# V1, V3, V4, V5: the M3a/M3b/M4a smoke under the full draft unit, from an EMPTY data
# directory, with an strace sample attached from the first milliseconds and the unit's
# memory.peak read at the end. Run as root. Output goes to stdout (captured as evidence).
set -u
OUT=${OUT:-/home/admin/out}; mkdir -p "$OUT"
UNIT=serverdock.service
CG=/sys/fs/cgroup/system.slice/$UNIT
say() { printf '\n=== %s\n' "$*"; }

say "fresh DATA (bin/ kept), start, attach strace"
systemctl stop $UNIT 2>/dev/null
find /var/lib/serverdock -mindepth 1 -maxdepth 1 ! -name bin -exec rm -rf {} +
docker ps -aq --filter label=serverdock.managed | xargs -r docker rm -f >/dev/null 2>&1
docker network ls --filter label=serverdock.instance -q | xargs -r docker network rm >/dev/null 2>&1
JC=$(journalctl -u $UNIT -n 0 --show-cursor 2>/dev/null | sed -n 's/^-- cursor: //p')
systemctl start --no-block $UNIT
PID=0
while [ "$PID" = 0 ]; do PID=$(systemctl show -p MainPID --value $UNIT); done
strace -f -qq -Z -tt -s 64 -e trace=all -p "$PID" -o "$OUT/strace-failed.txt" >/dev/null 2>&1 &
STRACE=$!
until [ "$(curl -sk -o /dev/null -w '%{http_code}' --max-time 1 https://127.0.0.1/healthz)" = 200 ]; do sleep 0.1; done
echo "pid $PID healthy; unit memory.peak at once: $(cat $CG/memory.peak)"

say "V3 smoke: sign in, three services (volume, bind on /srv tmpfs root, bind on /home root), redeploys"
TOK=$(mktemp); cat /var/lib/serverdock/setup-token > "$TOK"
S="/home/admin/smoke-linux-amd64 -addr 127.0.0.1:443 -state /home/admin/smoke.state"
$S setup -token-file "$TOK"; rm -f "$TOK"
$S create -image 127.0.0.1:5000/sd-testapp:1 -bind-t /srv/sd-bind-t/app -bind-h /home/sd-bind-h/app
$S persist
say "V3 smoke: a domain on the internal issuer"
$S domain -name spike-app.example.org
echo "--- TLS handshake for spike-app.example.org (internal issuer)"
curl -sk --resolve spike-app.example.org:443:127.0.0.1 -o /dev/null -w 'http %{http_code}\n' https://spike-app.example.org/
echo | openssl s_client -connect 127.0.0.1:443 -servername spike-app.example.org 2>/dev/null | openssl x509 -noout -subject -issuer -dates
echo "--- the app answers through the proxy"
curl -sk --resolve spike-app.example.org:443:127.0.0.1 https://spike-app.example.org/cgi-bin/id

say "V1 part 2: the event stream and a Docker restart"
docker ps --format '{{.Names}} {{.Status}}'
JC1=$(journalctl -u $UNIT -n 0 --show-cursor | sed -n 's/^-- cursor: //p')
T=$(date +%s)
systemctl restart docker
until docker info >/dev/null 2>&1; do sleep 0.5; done
echo "docker back after $(( $(date +%s) - T )) s; serverdock still: $(systemctl is-active $UNIT), main pid $(systemctl show -p MainPID --value $UNIT) (was $PID)"
sleep 8
echo "--- serverdock journal across the Docker restart"
journalctl -u $UNIT --after-cursor="$JC1" --no-pager -o cat | cut -c1-260
docker ps --format '{{.Names}} {{.Status}}'
$S redeploy
curl -s http://127.0.0.1:18080/ ; curl -s http://127.0.0.1:18081/; curl -s http://127.0.0.1:18082/

say "stop strace; memory.peak and accounting"
kill -INT $STRACE 2>/dev/null; wait $STRACE 2>/dev/null
echo "memory.peak (bytes): $(cat $CG/memory.peak)  = $(( $(cat $CG/memory.peak) / 1048576 )) MiB"
echo "memory.current: $(cat $CG/memory.current)   memory.max: $(cat $CG/memory.max)   events: $(tr '\n' ' ' < $CG/memory.events)"
systemctl show $UNIT -p MemoryPeak -p MemoryCurrent -p MemoryMax -p NRestarts -p Result -p ActiveState
echo "--- cgroup members now:"; cat $CG/cgroup.procs | while read p; do printf '%s ' "$p"; tr '\0' ' ' < /proc/$p/cmdline; echo; done

say "V4: journal since the fresh start: EROFS, permission, denied, seccomp"
journalctl -u $UNIT --after-cursor="$JC" --no-pager -o cat > "$OUT/journal-smoke.txt"
wc -l "$OUT/journal-smoke.txt"
grep -ci 'read-only file system\|EROFS' "$OUT/journal-smoke.txt" | sed 's/^/EROFS lines: /'
grep -i 'permission denied\|operation not permitted\|not permitted\|EPERM\|EACCES\|denied' "$OUT/journal-smoke.txt" | cut -c1-240 | head -20
echo "--- kernel/audit messages naming serverdock (seccomp, apparmor)"
journalctl -k --since "-15 min" --no-pager 2>/dev/null | grep -i 'serverdock\|seccomp\|apparmor.*DENIED' | head -10
echo "--- strace: failed syscalls by errno"
awk '{for(i=1;i<=NF;i++) if($i ~ /^E[A-Z0-9]+$/) {c[$i]++; break}} END{for(k in c) print c[k], k}' "$OUT/strace-failed.txt" | sort -rn
echo "--- strace: EROFS, EPERM, EACCES, ENOSYS detail; epoll_ctl EPERM (epoll on a regular file) left out"
grep -E ' (EROFS|EPERM|EACCES|ENOSYS)' "$OUT/strace-failed.txt" | grep -v epoll_ctl | sed -E 's/^[0-9]+ +[0-9:.]+ //' | cut -c1-200 | sort | uniq -c | sort -rn | head -40
echo "--- strace: every distinct path opened for writing or created that failed"
grep -E 'O_WRONLY|O_RDWR|O_CREAT|mkdir|rename|unlink|chmod|chown' "$OUT/strace-failed.txt" | grep -E ' E[A-Z]+' | sed -E 's/^[0-9]+ +[0-9:.]+ //' | cut -c1-200 | sort | uniq -c | sort -rn | head -20
