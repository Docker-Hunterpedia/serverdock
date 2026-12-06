#!/bin/sh
# Plan 0009 step 1, host preparation (run as root on the test host). Creates what the
# unit needs: the serverdock user, DATA, the bind roots, a local registry holding the
# test app image. Idempotent. Everything it creates is removed by 99-cleanup.sh.
set -eu
SRC=${SRC:-/home/admin}
id serverdock >/dev/null 2>&1 || useradd --system --user-group --home-dir /var/lib/serverdock --no-create-home --shell /usr/sbin/nologin serverdock
install -d -m 0700 -o serverdock -g serverdock /var/lib/serverdock
install -d -m 0755 -o serverdock -g serverdock /var/lib/serverdock/bin
install -m 0755 -o serverdock -g serverdock "$SRC/serverdock-linux-amd64" /var/lib/serverdock/bin/serverdock
install -m 0755 -o serverdock -g serverdock "$SRC/notify-linux-amd64" /var/lib/serverdock/bin/notify
install -m 0755 -o serverdock -g serverdock "$SRC/probe-linux-amd64" /var/lib/serverdock/bin/probe
install -d -m 0755 /etc/serverdock
[ -e /etc/serverdock/server.env ] || /bin/cat > /etc/serverdock/server.env <<'ENV'
# ServerDock server flags. Edit, then: sudo systemctl restart serverdock
# One line, flags separated by spaces; values cannot contain spaces.
SERVERDOCK_FLAGS=--tls-issuer internal --allow-loopback-registry --bind-root /srv/sd-bind-t --bind-root /home/sd-bind-h
ENV
install -d -m 0700 /var/lib/serverdock-cli
# Bind roots: /srv on a nosuid,nodev tmpfs; /home on the ordinary root file system.
install -d -m 0750 -o root -g serverdock /srv/sd-bind-t /home/sd-bind-h
mountpoint -q /srv/sd-bind-t || mount -t tmpfs -o nosuid,nodev,size=64m,mode=0750,gid="$(id -g serverdock)" tmpfs /srv/sd-bind-t
install -d -m 0750 -o root -g serverdock /srv/sd-bind-t/app /home/sd-bind-h/app
# Markers the probe looks for from inside the sandbox (PrivateTmp, PrivateIPC).
: > /tmp/sd-host-marker
: > /dev/shm/sd-host-marker
# Local registry and the test app image (the bench's shape).
docker inspect sd-spike-registry >/dev/null 2>&1 || docker run -d --name sd-spike-registry --restart=no -p 127.0.0.1:5000:5000 registry:2 >/dev/null
if ! docker image inspect 127.0.0.1:5000/sd-testapp:1 >/dev/null 2>&1; then
  docker build -q -t 127.0.0.1:5000/sd-testapp:1 "$SRC/testapp" >/dev/null
fi
docker push -q 127.0.0.1:5000/sd-testapp:1 >/dev/null
echo "setup done"
