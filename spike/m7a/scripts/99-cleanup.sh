#!/bin/bash
# Puts host back as the step 1 spike found it (Docker with no containers and no images,
# only SSH listening). Run as root. It prints what it removes and what is left.
set -u
say() { printf '\n=== %s\n' "$*"; }
say "unit"
systemctl stop serverdock serverdock-notify serverdock-probe 2>/dev/null
systemctl disable serverdock 2>/dev/null
rm -f /etc/systemd/system/serverdock.service /etc/systemd/system/serverdock-notify.service /etc/systemd/system/serverdock-probe.service /etc/systemd/system/sd-spike-mnt.service
rm -rf /etc/systemd/system/multi-user.target.wants/serverdock.service /etc/systemd/system/serverdock.service.d
systemctl daemon-reload; systemctl reset-failed 2>/dev/null
say "docker: containers, networks, volumes, images, build cache (the host had none of them at the start)"
docker ps -aq | xargs -r docker rm -f -v
docker network ls --format '{{.Name}}' | grep -vx 'bridge\|host\|none' | xargs -r docker network rm
docker volume ls -q | xargs -r docker volume rm
docker image ls -aq | sort -u | xargs -r docker rmi -f
docker builder prune -af 2>&1 | tail -1
say "bind roots, directories, user"
umount /srv/sd-bind-t 2>/dev/null; rm -rf /srv/sd-bind-t /home/sd-bind-h
rm -rf /var/lib/serverdock /var/lib/serverdock-cli /etc/serverdock /etc/serverdock-scratch /var/lib/sd-scratch /var/lib/.serverdock-install.* /root/v16.key
rm -f /tmp/sd-host-marker /dev/shm/sd-host-marker
userdel serverdock 2>&1; getent group serverdock >/dev/null && groupdel serverdock
say "spike files in /home/admin"
rm -rf /home/admin/{serverdock-linux-amd64,smoke-linux-amd64,notify-linux-amd64,probe-linux-amd64,serverdock.service,wrapper-draft.sh,smoke.state,out,v10,testapp} /home/admin/0*.sh /home/admin/9*.sh
ls -A /home/admin
say "what is left: state check"
echo "unit files: $(ls /etc/systemd/system | grep -ci 'serverdock\|sd-spike')"; systemctl list-units --all --no-legend 'serverdock*' | wc -l | sed 's/^/loaded serverdock units: /'
echo "user: $(getent passwd serverdock || echo none)   group: $(getent group serverdock || echo none)"
ls -ld /var/lib/serverdock /var/lib/serverdock-cli /etc/serverdock /srv/sd-bind-t /home/sd-bind-h 2>&1 | sed 's/^/  /'
echo "mounts: $(mount | grep -c sd-bind)   docker:"; docker ps -a --format '{{.Names}}' | wc -l | sed 's/^/  containers: /'; docker images -a -q | wc -l | sed 's/^/  images: /'; docker volume ls -q | wc -l | sed 's/^/  volumes: /'; docker network ls --format '{{.Name}}' | tr '\n' ' '; echo
echo "listening:"; ss -ltn | awk 'NR>1{print "  "$4}' | sort
echo "docker.service: $(systemctl is-active docker) (restarted by V1; not otherwise changed)"
echo "sudoers.d: $(ls /etc/sudoers.d | tr '\n' ' ')"
echo "ufw: $(ufw status 2>/dev/null | head -1)"
