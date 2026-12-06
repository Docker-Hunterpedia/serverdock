#!/bin/sh
# Draft of plan 0009 D4b (the root path only) for the step 1 spike (V12, V16). It is NOT the
# product's wrapper: the SD_* overrides exist only so the spike can run it on a scratch DATA;
# the product's wrapper has none. It leaves out the floor comparison (needs a version compare;
# not what V16 measures) and the key-retirement list is only a name match.
set -eu
DATA=${SD_DATA:-/var/lib/serverdock}
CLI=${SD_CLI:-/var/lib/serverdock-cli}
KEYS=${SD_KEYS:-/etc/serverdock/keys}
BIN=$DATA/bin/serverdock
die() { echo "serverdock: $*" >&2; exit 1; }
[ "$(id -u)" -eq 0 ] || exec "$BIN" "$@"
case $(uname -m) in x86_64) A=amd64 ;; aarch64) A=arm64 ;; *) die "unsupported architecture" ;; esac
umask 077
[ -d "$CLI" ] && [ ! -L "$CLI" ] && [ "$(stat -c %u:%a "$CLI")" = 0:700 ] || die "$CLI is not a root-only directory"
find "$CLI" -maxdepth 1 -name 'tmp.*' -mmin +60 -exec rm -rf {} + 2>/dev/null || true
T=$(mktemp -d "$CLI/tmp.XXXXXX"); trap 'rm -rf "$T"' EXIT INT TERM
hashes=; cnt=0; n=0
for m in "$DATA"/bin/serverdock-release-*.txt; do
  [ -f "$m" ] && [ ! -L "$m" ] && [ -f "$m.sig" ] && [ ! -L "$m.sig" ] || continue
  [ "$(stat -c %s "$m")" -le 16384 ] && [ "$(stat -c %s "$m.sig")" -le 80 ] || continue
  n=$((n + 1)); cat <"$m" >"$T/$n.txt"; cat <"$m.sig" >"$T/$n.sig"
  for k in "$KEYS"/*.pem; do
    [ -f "$k" ] || continue
    ! grep -qx "$(basename "$k" .pem)" "$KEYS/retired" 2>/dev/null || continue
    [ "$(openssl dgst -sha256 -verify "$k" -signature "$T/$n.sig" "$T/$n.txt" 2>&1)" = "Verified OK" ] || continue
    h=$(sed -n "s/^file serverdock-linux-$A linux $A [0-9]* \([0-9a-f]\{64\}\)\$/\1/p" "$T/$n.txt")
    [ -n "$h" ] && { hashes="$hashes $h"; cnt=$((cnt + 1)); }
    break
  done
done
[ "$cnt" -ge 1 ] || die "the installed binary does not match a signed manifest; repair with install.sh --reinstall"
first=${hashes# }; first=${first%% *}
if [ "$cnt" -eq 1 ] && [ -f "$CLI/cache/$first" ] && [ ! -L "$CLI/cache/$first" ]; then
  rm -rf "$T"; trap - EXIT INT TERM; exec "$CLI/cache/$first" "$@"
fi
[ -f "$BIN" ] && [ ! -L "$BIN" ] || die "no installed binary"
cat <"$BIN" >"$T/bin"; chmod 0700 "$T/bin"
g=$(sha256sum "$T/bin" | cut -d' ' -f1)
case "$hashes " in *" $g "*) ;; *) die "the installed binary does not match a signed manifest; repair with install.sh --reinstall" ;; esac
mkdir -p -m 0700 "$CLI/cache"
mv "$T/bin" "$CLI/cache/$g"
find "$CLI/cache" -type f ! -name "$g" -delete
rm -rf "$T"; trap - EXIT INT TERM; exec "$CLI/cache/$g" "$@"
