#!/bin/sh
# V6 and V7: Type=notify behaviour with the throwaway notify helper (spike/m7a/notify) under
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

say "V6a READY after 5 s with STATUS lines; start with --no-block and poll (TimeoutStartSec=120s)"
mk ready 5; stop; T0=$(date +%s); systemctl restart --no-block $U; poll 12
journalctl -u $U --no-pager -o short-precise -n 12 | cut -c1-200
echo "--- notify socket the unit was given:"; systemctl show $U -p NotifyAccess -p Type -p MainPID
echo "--- systemctl stop: STOPPING=1 then exit"; stop; systemctl show $U -p ActiveState -p Result | tr '\n' ' '; echo

say "V6b EXTEND_TIMEOUT_USEC=60 s every 20 s for 150 s, past TimeoutStartSec=120s, then READY"
mk extend 150; stop; T0=$(date +%s); systemctl restart --no-block $U; poll 175
journalctl -u $U --no-pager -o short-precise -n 20 | cut -c1-200
stop

say "V6c messages stop (last EXTEND at 20 s, then silence, no READY): systemd must time out"
mk stall 40; stop; T0=$(date +%s); systemctl restart --no-block $U; poll 110
journalctl -u $U --no-pager -o short-precise -n 20 | cut -c1-200
stop

say "V6d no message at all, TimeoutStartSec=20s (drop-in value shortened for the test only)"
mk silent 0 20s; stop; T0=$(date +%s); systemctl restart --no-block $U; poll 45
journalctl -u $U --no-pager -o short-precise -n 12 | cut -c1-200
stop

say "V6e exit 78: not restarted (RestartPreventExitStatus=78), RestartSec=5s, watch 25 s"
mk exit 78; stop; T0=$(date +%s); systemctl restart --no-block $U; poll 25
journalctl -u $U --no-pager -o short-precise -n 12 | cut -c1-200
systemctl show $U -p NRestarts -p Result -p ExecMainStatus -p ActiveState -p SubState | tr '\n' ' '; echo
stop

say "V7 exit 1 under Restart=always, RestartSec=5s, StartLimitBurst=5 / 10min: watch 50 s"
mk exit 1; stop; T0=$(date +%s); systemctl restart --no-block $U; poll 50
journalctl -u $U --no-pager -o short-precise -n 30 | cut -c1-200
systemctl show $U -p NRestarts -p Result -p ActiveState -p SubState | tr '\n' ' '; echo
echo "--- reset-failed then start again"; systemctl reset-failed $U; systemctl start --no-block $U; sleep 2; systemctl show $U -p ActiveState -p SubState -p NRestarts | tr '\n' ' '; echo
stop

say "cleanup of the helper unit"
rm -f $UF; systemctl daemon-reload
