#!/bin/bash
# V12 (mount options, exec from staging under /var/lib and from /var/lib/serverdock-cli) and
# V16 (a scratch upgrade flow through the draft wrapper: Shmem, /run and disk use). Run as root.
# The scratch DATA is /var/lib/sd-scratch/data, never the real one; the signing key is a
# throwaway generated here and deleted at the end.
set -u
say() { printf '\n=== %s\n' "$*"; }
OUT=/home/admin/out; mkdir -p $OUT
BIN=/home/admin/serverdock-linux-amd64

say "V12 mount options and sizes (this image)"
for d in /tmp /var/tmp /run /dev/shm /var/lib /var/lib/serverdock-cli /var/lib/docker; do
  printf '%-24s ' $d; findmnt -n -o TARGET,FSTYPE,OPTIONS,SIZE,AVAIL --target $d | tr -s ' '
done
echo "MemTotal: $(grep MemTotal /proc/meminfo)"
df -h /run /tmp /var/lib | sed 's/^/  /'
echo "--- exec tests as root of the same 57 MB binary from each place"
tryexec() { # tryexec DIR
  d=$1; mkdir -p "$d"; f=$(mktemp "$d/x.XXXXXX"); cp "$BIN" "$f"; chmod 0700 "$f"
  out=$("$f" version 2>&1); rc=$?; out=$(printf %s "$out" | head -1)
  printf '%-44s rc=%s %s\n' "$d" "$rc" "${out:0:80}"; rm -f "$f"
}
S=$(mktemp -d /var/lib/.serverdock-install.XXXXXX); chmod 0700 "$S"
tryexec "$S"
tryexec /var/lib/serverdock-cli
tryexec /run
tryexec /tmp
tryexec /dev/shm
rm -rf "$S"
echo "--- /var/lib/serverdock-cli as the serverdock user (the service must not write there)"
setpriv --reuid=serverdock --regid=serverdock --clear-groups sh -c 'ls /var/lib/serverdock-cli 2>&1; touch /var/lib/serverdock-cli/x 2>&1' | head -3

say "V16 scratch upgrade flow through the draft wrapper"
SC=/var/lib/sd-scratch; D=$SC/data; K=/etc/serverdock-scratch/keys; CLI=/var/lib/serverdock-cli
rm -rf $SC "$K" /root/v16.key; mkdir -p $D/bin $K; chmod 0700 $SC
rm -rf $CLI/cache; install -d -m 0700 $CLI
openssl ecparam -name prime256v1 -genkey -noout -out /root/v16.key
openssl ec -in /root/v16.key -pubout -out $K/test.pem 2>/dev/null
V1=$SC/v1; V2=$SC/v2; cp $BIN $V1; cp $BIN $V2; printf '\0' >> $V2   # "today's binary twice"; v2 has one more byte so its hash differs
mkmanifest() { # mkmanifest VERSION FILE OUTDIR
  printf 'serverdock-release-manifest 1\nversion %s\nfloor 0.0.0\nfile serverdock-linux-amd64 linux amd64 %s %s\nfile serverdock-linux-arm64 linux arm64 1 %s\n' \
   "$1" "$(stat -c %s "$2")" "$(sha256sum "$2" | cut -d' ' -f1)" "$(printf y | sha256sum | cut -d' ' -f1)" > "$3/serverdock-release-$1.txt"
  openssl dgst -sha256 -sign /root/v16.key -out "$3/serverdock-release-$1.txt.sig" "$3/serverdock-release-$1.txt"
}
W="env SD_DATA=$D SD_CLI=$CLI SD_KEYS=$K sh /home/admin/wrapper-draft.sh"
df_used() { stat -f -c '%b %f %S' "$1" | awk '{print ($1-$2)*$3}'; }
SAMP=$OUT/v16-samples.txt; : > $SAMP
( while :; do
    printf '%s Shmem_kB=%s run_used=%s lib_used=%s root_used=%s\n' "$(date +%s.%N)" "$(awk '/^Shmem:/{print $2}' /proc/meminfo)" "$(df_used /run)" "$(df_used /var/lib)" "$(df_used /)" >> $SAMP
    sleep 0.02
  done ) &
SP=$!
timeit() { t0=$(date +%s.%N); "$@" | head -1; t1=$(date +%s.%N); echo "   took $(echo "$t1 - $t0" | bc) s"; }
mark() { printf '%s MARK %s\n' "$(date +%s.%N)" "$*" >> $SAMP; echo "-- $*"; sleep 0.5; }

mark "A baseline"
mark "B install v1: staging copy (the download), verify, place pair + binary, remove staging"
ST=$(mktemp -d /var/lib/.serverdock-install.XXXXXX); chmod 0700 $ST
cp $V1 $ST/serverdock; sha256sum $ST/serverdock | cut -c1-16
mkmanifest 0.0.1 $V1 $D/bin
cp $ST/serverdock $D/bin/.serverdock.new.1 && chmod 0755 $D/bin/.serverdock.new.1 && sync && mv $D/bin/.serverdock.new.1 $D/bin/serverdock
rm -rf $ST
mark "C first root command (cache miss: copy + hash + rename into the cache)"
timeit $W version
mark "D second root command (cache hit)"
timeit $W version
mark "E upgrade to v2: staging copy of v2 while the wrapper runs v1 (the nested status --json would be a cache hit)"
ST=$(mktemp -d /var/lib/.serverdock-install.XXXXXX); chmod 0700 $ST
$W version | head -1
cp $V2 $ST/serverdock; sha256sum $ST/serverdock | cut -c1-16
mkmanifest 0.0.2 $V2 $D/bin
cp $ST/serverdock $D/bin/.serverdock.new.2 && chmod 0755 $D/bin/.serverdock.new.2 && sync && mv $D/bin/.serverdock.new.2 $D/bin/serverdock
rm -f $D/bin/serverdock-release-0.0.1.txt $D/bin/serverdock-release-0.0.1.txt.sig; rm -rf $ST
mark "G first root command after the update (cache holds v1; v2 copied in, v1 deleted: two copies exist for an instant)"
ls $CLI/cache | cut -c1-12 | tr '\n' ' '; echo "<- before"
timeit $W version
ls $CLI/cache | cut -c1-12 | tr '\n' ' '; echo "<- after"
mark "F two signed pairs present (an interrupted placement, or M7b's swap window): every root command copies and hashes"
mkmanifest 0.0.1 $V1 $D/bin
timeit $W version; timeit $W version
rm -f $D/bin/serverdock-release-0.0.1.txt $D/bin/serverdock-release-0.0.1.txt.sig
mark "H three parallel root commands (cache hits): Shmem must not move"
SH0=$(awk '/^Shmem:/{print $2}' /proc/meminfo)
$W version >/dev/null & p1=$!; $W version >/dev/null & p2=$!; $W version >/dev/null & p3=$!; wait $p1 $p2 $p3
mark "I1 the installed binary is tampered with, the cache still holds the verified copy: the cache-hit path never reads DATA/bin/serverdock"
printf 'x' >> $D/bin/serverdock
$W version 2>&1 | head -2; echo "wrapper rc=${PIPESTATUS[0]}  (0 = it ran the verified cached copy)"
mark "I2 same, cache empty: copy + hash finds no signed manifest listing the hash, so it must refuse"
rm -rf $CLI/cache
$W version 2>&1 | head -2; echo "wrapper rc=${PIPESTATUS[0]}  (1 = refused)"
mark "J end"
sleep 1; kill $SP 2>/dev/null; wait $SP 2>/dev/null

say "V16 summary (samples every ~0.03 s: $(grep -vc MARK $SAMP))"
python3 - "$SAMP" <<'PY'
import sys,re
rows=[];marks=[]
for l in open(sys.argv[1]):
    p=l.split()
    if p[1]=="MARK": marks.append((float(p[0])," ".join(p[2:]))); continue
    d=dict(x.split("=") for x in p[1:]); rows.append((float(p[0]),int(d["Shmem_kB"]),int(d["run_used"]),int(d["lib_used"]),int(d["root_used"])))
base=rows[0]
print("baseline: Shmem %d kB, /run used %.1f MiB, /var/lib used %.1f MiB, / used %.1f MiB"%(base[1],base[2]/1048576,base[3]/1048576,base[4]/1048576))
print("%-100s %10s %10s %12s %12s"%("phase (from its mark to the next)","Shmem max","/run max","/var/lib +max","/ +max"))
for i,(t,name) in enumerate(marks):
    t2=marks[i+1][0] if i+1<len(marks) else rows[-1][0]
    r=[x for x in rows if t<=x[0]<t2] or [rows[0]]
    print("%-100s %7d kB %7.1f MiB %9.1f MiB %9.1f MiB"%(name[:100],max(x[1] for x in r),max(x[2] for x in r)/1048576,(max(x[3] for x in r)-base[3])/1048576,(max(x[4] for x in r)-base[4])/1048576))
print("whole run: Shmem min/max %d/%d kB (delta %d kB); /run max %.1f MiB (base %.1f); /var/lib peak above baseline %.1f MiB; / peak above baseline %.1f MiB"%(min(x[1] for x in rows),max(x[1] for x in rows),max(x[1] for x in rows)-base[1],max(x[2] for x in rows)/1048576,base[2]/1048576,(max(x[3] for x in rows)-base[3])/1048576,(max(x[4] for x in rows)-base[4])/1048576))
PY
echo "--- the scratch cache and data at the end"; du -sh $CLI/cache $D/bin 2>/dev/null; df -h / | tail -1
echo "--- wrapper size: $(wc -l < /home/admin/wrapper-draft.sh) lines (the plan's limit: 80), $(wc -c < /home/admin/wrapper-draft.sh) bytes"

say "cleanup of the V16 scratch"
shred -u /root/v16.key 2>/dev/null || rm -f /root/v16.key
rm -rf $SC /etc/serverdock-scratch $CLI/cache
ls -la $CLI
