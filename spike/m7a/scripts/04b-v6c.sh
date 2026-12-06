#!/bin/sh
# V6c rerun (04-v6-v7.sh polled too short): Type=notify behaviour with the throwaway notify helper (spike/m7a/notify) under
# the draft unit's shape (hardening lines unchanged; only Type, NotifyAccess, ExecStart and
# the EnvironmentFile line differ). Run as root. The real serverdock unit is stopped first.
set -u
U=serverdock-notify
UF=/etc/systemd/system/$U.service
say() { printf '\n=== %s\n' "$*"; }
systemctl stop serverdock 2>/dev/null
mk() { # mk MODE ARG [TimeoutStartSec]
  sed -e 's/^Type=simple/Type=notify\nNotifyAccess=main/' \
      -e '/^EnvironmentFile=/d' -e '/^Environment=GODEBUG/d' \
      -e "s|^ExecStart=.*|ExecStart=/var/lib/serverdock/bin/notify $1 $2|" \
      -e "s|^TimeoutStartSec=.*|TimeoutStartSec=${3:-120s}|" /home/admin/serverdock.service > $UF
  systemctl daemon-reload
}
poll() { # poll SECONDS: print state once a second while it changes
  end=$(( $(date +%s) + $1 )); last=
  while [ "$(date +%s)" -lt "$end" ]; do
    cur=$(systemctl show $U -p ActiveState -p SubState -p Result -p StatusText -p ExecMainStatus -p NRestarts | tr '\n' ' ')
    [ "$cur" != "$last" ] && echo "$(date +%T) +$(( $(date +%s) - T0 ))s  $cur" && last=$cur
    sleep 1
  done
}
stop() { systemctl stop $U 2>/dev/null; systemctl reset-failed $U 2>/dev/null; }

say "V6c messages stop: EXTEND at 0,20,40,60,80 s (last at 80 s), then silence, no READY; TimeoutStartSec=120s"
mk stall 90; stop; T0=$(date +%s); systemctl restart --no-block $U; poll 175
journalctl -u $U --no-pager -o short-precise --since "-4 min" | cut -c1-200
echo "expected if the timeout is max(TimeoutStartSec, last EXTEND + 60 s) = max(120, 140) s; a shorter rule would fire at 80 + 60 = 140 s too, so also run the case below"
stop

say "V6c2 EXTEND at 0 and 20 s only (last at 20 s: last+60 = 80 s < TimeoutStartSec 120 s): does systemd time out at 80 s or at 120 s?"
mk stall 40; stop; T0=$(date +%s); systemctl restart --no-block $U; poll 140
journalctl -u $U --no-pager -o short-precise --since "-3 min" | grep -v 'sent "EXTEND' | cut -c1-200
stop
rm -f $UF; systemctl daemon-reload
