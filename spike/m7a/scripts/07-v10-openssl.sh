#!/bin/bash
# V10: `openssl dgst -sha256 -verify` exit status and output for good, bad and malformed
# signatures, with a throwaway P-256 key generated here for this test only. The private key
# stays in $W and is deleted at the end; only the public key, the manifest and the signatures
# are copied back. Needs bash only for the C-style loops; the commands under test are plain.
set -u
W=${W:-$HOME/v10}; rm -rf "$W"; mkdir -p "$W"; cd "$W" || exit 1
umask 077
echo "host: $(. /etc/os-release; echo "$PRETTY_NAME")  $(openssl version)"
openssl ecparam -name prime256v1 -genkey -noout -out key.pem
openssl ec -in key.pem -pubout -out pub.pem 2>/dev/null
openssl ecparam -name prime256v1 -genkey -noout -out other.pem
openssl ec -in other.pem -pubout -out other-pub.pem 2>/dev/null
printf 'serverdock-release-manifest 1\nversion 0.0.0-spike\nfloor 0.0.0\nfile serverdock-linux-amd64 linux amd64 56664224 %s\nfile install.sh any any 1 %s\n' \
  "$(sha256sum /home/admin/serverdock-linux-amd64 | cut -d' ' -f1)" "$(printf x | sha256sum | cut -d' ' -f1)" > manifest.txt
openssl dgst -sha256 -sign key.pem -out good.sig manifest.txt
echo "signature: $(stat -c %s good.sig) bytes DER; key id (first 16 hex of sha256 of the SPKI DER): $(openssl ec -in key.pem -pubout -outform DER 2>/dev/null | sha256sum | cut -c1-16)"
# derived inputs
cp manifest.txt tampered.txt; printf ' ' >> tampered.txt
python3 - <<'PY'
import os
s = open("good.sig", "rb").read()
def w(n, b): open(n, "wb").write(b)
w("flipped-mid.sig", s[:30] + bytes([s[30] ^ 1]) + s[31:])          # still valid DER, wrong signature
w("flipped-hdr.sig", bytes([s[0] ^ 0xff]) + s[1:])                   # broken DER header
w("truncated.sig", s[: len(s) // 2])
w("empty.sig", b"")
w("random72.sig", os.urandom(72))
w("text.sig", b"not a signature\n")
w("big4k.sig", s + b"\0" * 4096)
w("trailing.sig", s + b"garbage")
w("raw64.sig", s[4:36].rjust(32, b"\0")[-32:] + s[-32:])           # r||s without DER
w("zeros.sig", b"\0" * 70)
PY
openssl dgst -sha512 -sign key.pem -out sha512.sig manifest.txt
openssl dgst -sha256 -sign other.pem -out wrongkey.sig manifest.txt
: > empty.txt

t() { # t LABEL KEYFILE SIGFILE MANIFEST
  out=$(openssl dgst -sha256 -verify "$2" -signature "$3" "$4" 2>&1); rc=$?
  printf '%-44s exit=%-3s output=%s\n' "$1" "$rc" "$(printf '%s' "$out" | tr '\n' '|' | cut -c1-110)"
}
echo
t "good" pub.pem good.sig manifest.txt
t "good signature, checked with another key" other-pub.pem good.sig manifest.txt
t "tampered manifest (one byte appended)" pub.pem good.sig tampered.txt
t "empty manifest" pub.pem good.sig empty.txt
t "signature by another key" pub.pem wrongkey.sig manifest.txt
t "SHA-512 signature checked as SHA-256" pub.pem sha512.sig manifest.txt
t "one bit flipped inside the DER body" pub.pem flipped-mid.sig manifest.txt
t "DER header byte destroyed" pub.pem flipped-hdr.sig manifest.txt
t "truncated to half" pub.pem truncated.sig manifest.txt
t "empty signature file" pub.pem empty.sig manifest.txt
t "72 random bytes" pub.pem random72.sig manifest.txt
t "text instead of a signature" pub.pem text.sig manifest.txt
t "valid DER + 4096 zero bytes" pub.pem big4k.sig manifest.txt
t "valid DER + 7 trailing garbage bytes" pub.pem trailing.sig manifest.txt
t "raw r||s (64 bytes, no DER)" pub.pem raw64.sig manifest.txt
t "70 zero bytes" pub.pem zeros.sig manifest.txt
t "signature file missing" pub.pem nosuch.sig manifest.txt
t "manifest file missing" pub.pem good.sig nosuch.txt
t "public key file missing" nosuch.pem good.sig manifest.txt
printf 'not a key\n' > garbage.pem
t "public key file is garbage" garbage.pem good.sig manifest.txt
echo
echo "--- the \"exit status 0 AND Verified OK\" rule: which cases print Verified OK with a nonzero exit, or exit 0 without it?"
for s in good flipped-mid flipped-hdr truncated empty random72 text big4k trailing raw64 zeros sha512 wrongkey; do
  out=$(openssl dgst -sha256 -verify pub.pem -signature $s.sig manifest.txt 2>&1); rc=$?
  ok=no; [ "$out" = "Verified OK" ] && ok=yes
  flag=""; [ "$rc" = 0 ] && [ "$ok" = no ] && flag="  <-- exit 0 without Verified OK"; [ "$rc" != 0 ] && [ "$ok" = yes ] && flag="  <-- Verified OK with a nonzero exit"
  printf '%-14s exit=%s verified_ok=%s%s\n' "$s" "$rc" "$ok" "$flag"
done
echo
echo "--- openssl present and its package: $(command -v openssl) $(dpkg -S "$(command -v openssl)" 2>/dev/null | head -1)"
echo "--- copy back: public key, manifest, good signature (no private key)"
mkdir -p "$W/export"; cp pub.pem manifest.txt good.sig "$W/export/"; ls -l "$W/export"
shred -u key.pem other.pem 2>/dev/null || rm -f key.pem other.pem
ls "$W" | grep -c 'key.pem' | sed 's/^/private key files left in work dir: /'
