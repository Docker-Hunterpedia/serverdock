#!/bin/sh
# Written by `serverdock install`; replaced on every install. Root runs the installed program only through this file.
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
find "$CLI" -maxdepth 1 -name 'tmp.*' -mmin +60 -exec rm -rf {} + 2>/dev/null || true
T=$(mktemp -d "$CLI/tmp.XXXXXX"); trap 'rm -rf "$T"' EXIT; trap 'exit 130' INT TERM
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
timeout --foreground 30 head -c $((2 * cap + 1)) "$BIN" >"$T/bin" || bad
[ "$(wc -c <"$T/bin")" -le $((2 * cap)) ] || bad
chmod 0700 "$T/bin"
g=$(sha256sum "$T/bin" | cut -d' ' -f1)
case $g in *[!0-9a-f]*) bad ;; esac
[ "${#g}" -eq 64 ] || bad
case "$hashes " in *" $g "*) ;; *) bad ;; esac
mkdir -m 0700 "$CLI/cache" 2>/dev/null || [ -d "$CLI/cache" ] || die "cannot create the cache"
mv "$T/bin" "$CLI/cache/$g"
find "$CLI/cache" -type f ! -name "$g" -delete
rm -rf "$T"; trap - EXIT INT TERM; exec "$CLI/cache/$g" "$@"
