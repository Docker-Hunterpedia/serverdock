package e2e

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/e2e/relset"
)

// The server's firewall (plan 0050) with a real nft and a real systemd. "Outside" is a
// network namespace of its own behind an interface that the rules do not trust.

const (
	fwDir     = "/var/lib/serverdock-host/firewall"
	fwChange  = fwDir + "/pending/change.json"
	fwActive  = fwDir + "/active.json"
	fwOutside = `ip netns exec out timeout 3 bash -c `
)

// fwEcho listens on port 6379, on both families, and answers each line with the same line.
const fwEcho = `import os, socketserver, socket
six = os.path.exists("/proc/net/if_inet6")
class H(socketserver.StreamRequestHandler):
    def handle(self):
        for line in self.rfile:
            self.wfile.write(line)
class S(socketserver.ThreadingTCPServer):
    address_family = socket.AF_INET6 if six else socket.AF_INET
    daemon_threads = True
    allow_reuse_address = True
S(("::" if six else "0.0.0.0", 6379), H).serve_forever()
`

// fwHold keeps one connection open and sends a line over it each time the file "say" is there.
const fwHold = `import os, socket, time
s = socket.create_connection(("10.99.0.1", 6379), 5)
s.settimeout(5)
open("/tmp/fw-hold-up", "w").close()
while True:
    if os.path.exists("/tmp/fw-say"):
        os.remove("/tmp/fw-say")
        s.sendall(b"still\n")
        open("/tmp/fw-heard", "wb").write(s.recv(64))
    time.sleep(0.2)
`

// fwPing asks the server for an echo, over IPv4 or IPv6; the images have no ping.
const fwPing = `import socket, sys
a = sys.argv[1]
six = ":" in a
s = socket.socket(socket.AF_INET6 if six else socket.AF_INET, socket.SOCK_RAW, socket.getprotobyname("ipv6-icmp" if six else "icmp"))
s.settimeout(3)
head = bytes([128 if six else 8, 0, 0 if six else 0xf7, 0 if six else 0xfd, 0, 1, 0, 1])
s.sendto(head, (a, 0))
while True:
    b = s.recv(200)
    if b[0 if six else (b[0] & 15) * 4] == (129 if six else 0):
        break
`

// fwSSH keeps one SSH session from outside open, and sends a line over it each time the file
// "say-ssh" is there.
const fwSSH = `import os, subprocess, time
p = subprocess.Popen(["ssh", "-i", "/root/.ssh/fwtest", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
    "-o", "BatchMode=yes", "root@10.99.0.1", "cat"], stdin=subprocess.PIPE, stdout=subprocess.PIPE)
def echo(word):
    p.stdin.write(word + b"\n")
    p.stdin.flush()
    return p.stdout.readline()
if echo(b"up") == b"up\n":
    open("/tmp/fw-ssh-up", "w").close()
while p.poll() is None:
    if os.path.exists("/tmp/fw-say-ssh"):
        os.remove("/tmp/fw-say-ssh")
        open("/tmp/fw-heard-ssh", "wb").write(echo(b"still"))
    time.sleep(0.2)
`

// fwFull lays a small file system over a folder, with its contents, and fills it.
const fwFull = `set -e
d=$1
rm -rf /tmp/fw-keep-copy
cp -a "$d" /tmp/fw-keep-copy
# Room for what is there, the cached program too, and a little more.
mount -t tmpfs -o size=$(($(du -sk "$d" | cut -f1) + 512))k tmpfs "$d"
cp -a /tmp/fw-keep-copy/. "$d/"
chown --reference=/tmp/fw-keep-copy "$d"
chmod --reference=/tmp/fw-keep-copy "$d"
dd if=/dev/zero of="$d/fill" bs=4096 2>/dev/null || true
! dd if=/dev/zero of="$d/more" bs=4096 count=1 2>/dev/null
`

func TestE2EHostFirewall(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	h.useSocketClient()

	n := 500
	ask := func(socket, job string, values map[string]string) helperAnswer {
		h.t.Helper()
		n++
		req := map[string]any{"id": jobID(n), "job": job}
		if values != nil {
			req["values"] = values
		}
		b, err := json.Marshal(req)
		if err != nil {
			h.t.Fatal(err)
		}
		a, out := h.send("serverdock", socket, string(b), false)
		if a.State == "" {
			h.t.Fatalf("%s: no answer\n%s", job, out)
		}
		return a
	}
	set := func(state, ssh, addresses string) helperAnswer {
		h.t.Helper()
		v := map[string]string{"state": state, "ssh": ssh, "session": "s1"}
		if addresses != "" {
			v["addresses"] = addresses
		}
		return ask(jobSocket, "firewall.set", v)
	}
	waits := func() bool { return h.exists(fwChange) }
	changeID := func() string {
		var c struct{ ID string }
		if err := json.Unmarshal([]byte(h.readRoot(fwChange)), &c); err != nil {
			h.t.Fatal(err)
		}
		return c.ID
	}
	goneBack := func(what string) {
		h.t.Helper()
		start := time.Now()
		if !h.waitFor(what, 2*time.Minute, time.Second, func() bool { return !waits() }) {
			h.t.Fatal(h.rootSh("systemctl list-timers --all; systemctl status --no-pager 'serverdock-firewall*'; nft list ruleset").All())
		}
		h.summary("%s after %s", what, time.Since(start).Round(time.Second))
	}
	// A kernel without IPv6 is tested over IPv4 alone, and says so.
	addresses := []string{"10.99.0.1"}
	if h.exists("/proc/net/if_inet6") {
		addresses = append(addresses, "fd99::1")
	} else {
		h.summary("this kernel has no IPv6: nothing is tested over IPv6")
	}
	table := func() result { return h.rootSh("nft list table inet serverdock") }
	open := func(address string, port int) bool {
		return h.rootSh(fwOutside+shq("exec 3<>/dev/tcp/"+address+"/"+strconv.Itoa(port))).Code == 0
	}
	reach := func(what string, want map[int]bool) {
		h.t.Helper()
		for _, address := range addresses {
			for port, w := range want {
				if got := open(address, port); got != w {
					h.t.Errorf("%s: %s port %d reachable %v, want %v", what, address, port, got, w)
				}
			}
		}
	}
	all := map[int]bool{22: true, 2222: true, 80: true, 443: true, 6379: true}
	guarded := map[int]bool{22: true, 2222: true, 80: true, 443: true, 6379: false}

	h.sub("a-server-with-an-outside", func() {
		h.must(h.rootSh(`set -e
ip netns add out
ip link add ext0 type veth peer name in0
ip link set in0 netns out
ip addr add 10.99.0.1/24 dev ext0
[ ! -e /proc/net/if_inet6 ] || ip -6 addr add fd99::1/64 dev ext0 nodad
ip link set ext0 up
ip -n out addr add 10.99.0.2/24 dev in0
[ ! -e /proc/net/if_inet6 ] || ip -n out -6 addr add fd99::2/64 dev in0 nodad
ip -n out link set in0 up
ip -n out link set lo up
mkdir -p /etc/ssh/sshd_config.d
printf 'Port 22\nPort 2222\nPermitRootLogin prohibit-password\n' > /etc/ssh/sshd_config.d/05-e2e-ports.conf
install -d -m 0700 /root/.ssh
[ -e /root/.ssh/fwtest ] || ssh-keygen -q -t ed25519 -N '' -f /root/.ssh/fwtest
cat /root/.ssh/fwtest.pub >> /root/.ssh/authorized_keys
chmod 0600 /root/.ssh/authorized_keys
ssh-keygen -A
systemctl daemon-reload
if systemctl is-enabled ssh.socket >/dev/null 2>&1; then systemctl restart ssh.socket; else systemctl restart ssh; fi
printf %s `+shq(fwEcho)+` > /usr/local/lib/fw-echo.py
printf %s `+shq(fwHold)+` > /usr/local/lib/fw-hold.py
printf %s `+shq(fwPing)+` > /usr/local/lib/fw-ping.py
printf %s `+shq(fwSSH)+` > /usr/local/lib/fw-ssh.py
printf %s `+shq(fwFull)+` > /usr/local/lib/fw-full.sh
# A bridge of Docker's naming and one that is not, each with a neighbour of its own.
for b in "br-e2e0 box 10.98.0" "lanbr0 lan 10.97.0"; do
  set -- $b
  ip link add $1 type bridge
  ip addr add $3.1/24 dev $1
  ip link set $1 up
  ip netns add $2
  ip link add v$2 type veth peer name in1
  ip link set in1 netns $2
  ip link set v$2 master $1
  ip link set v$2 up
  ip -n $2 addr add $3.2/24 dev in1
  ip -n $2 link set in1 up
done
systemd-run --unit fw-echo python3 /usr/local/lib/fw-echo.py
`), "the outside")
		h.waitFor("the listeners", time.Minute, time.Second, func() bool { return open("10.99.0.1", 22) && open("10.99.0.1", 6379) })
		reach("before", all)
	})

	h.sub("another-table-and-an-open-session", func() {
		h.must(h.sudo("systemd-run", "--unit", "fw-hold", "ip", "netns", "exec", "out", "python3", "/usr/local/lib/fw-hold.py"), "the open connection")
		h.waitFor("the open connection", 30*time.Second, time.Second, func() bool { return h.exists("/tmp/fw-hold-up") })
		h.must(h.sudo("systemd-run", "--unit", "fw-ssh", "ip", "netns", "exec", "out", "python3", "/usr/local/lib/fw-ssh.py"), "the SSH session")
		if !h.waitFor("the SSH session", 30*time.Second, time.Second, func() bool { return h.exists("/tmp/fw-ssh-up") }) {
			h.t.Log(h.rootSh("journalctl --no-pager -u fw-ssh -u ssh -u 'ssh@*' | tail -40").All())
		}
	})

	var other string
	h.sub("on-without-keep-goes-back", func() {
		if a := set("on", "everybody", ""); a.State != "succeeded" {
			h.t.Fatalf("%+v\n%s", a, h.rootSh("journalctl -u 'serverdock-host-job@*' --no-pager | tail -40").All())
		}
		// nft is there now; a table of somebody else's must stay as it is.
		h.must(h.rootSh("nft add table inet other && nft add chain inet other in '{ type filter hook input priority 0; policy accept; }' && nft add rule inet other in tcp dport 9 counter drop"), "another table")
		other = h.rootSh("nft list table inet other").Out
		if !waits() {
			h.t.Fatal("nothing waits for Keep")
		}
		h.expectText(table(), "the rules", "policy accept", "drop", "2222")
		reach("while it waits", guarded)
		for _, address := range addresses {
			h.expectCode(h.rootSh("ip netns exec out python3 /usr/local/lib/fw-ping.py "+address), 0, "ping "+address)
		}
		h.must(h.rootSh("timeout 3 bash -c 'exec 3<>/dev/tcp/127.0.0.1/6379'"), "the server itself")
		h.must(h.rootSh("touch /tmp/fw-say"), "speak")
		h.waitFor("the open connection to answer", 20*time.Second, time.Second, func() bool { return h.exists("/tmp/fw-heard") })
		h.expectText(h.rootSh("cat /tmp/fw-heard"), "the open connection", "still")
		h.expectText(h.sd("upgrade"), "upgrade while it waits", "waits for Keep")
		goneBack("on: gone back by the timer")
		if table().Code == 0 {
			h.t.Error("the table is left, and the firewall was off before")
		}
		reach("after the go-back", all)
	})

	h.sub("keep", func() {
		if a := set("on", "everybody", ""); a.State != "succeeded" {
			h.t.Fatalf("%+v", a)
		}
		id := changeID()
		if a := ask(jobSocket, "firewall.keep", map[string]string{"id": id, "session": "s2"}); a.State == "succeeded" {
			h.t.Errorf("another session kept it: %+v", a)
		}
		if a := ask(jobSocket, "firewall.keep", map[string]string{"id": id, "session": "s1"}); a.State != "succeeded" {
			h.t.Fatalf("keep: %+v", a)
		}
		time.Sleep(70 * time.Second)
		reach("70 seconds after Keep", guarded)
		a := ask(jobSocket, "firewall.read", nil)
		if a.State != "succeeded" || !strings.Contains(string(a.Data), `"state":"on"`) {
			h.t.Errorf("read: %+v %s", a, a.Data)
		}
		if got := h.rootSh("nft list table inet other").Out; got != other {
			h.t.Errorf("another table changed:\n%s", got)
		}
	})

	h.sub("a-bridge-of-containers-gets-in-and-another-does-not", func() {
		from := func(netns, address string) int {
			return h.rootSh("ip netns exec " + netns + " timeout 3 bash -c " + shq("exec 3<>/dev/tcp/"+address+"/6379")).Code
		}
		h.expectCode(h.rootSh("ip netns exec box timeout 3 bash -c "+shq("exec 3<>/dev/tcp/10.98.0.1/6379")), 0, "from a br- bridge")
		if from("lan", "10.97.0.1") == 0 {
			h.t.Error("another bridge reaches a closed port")
		}
	})

	h.sub("boot-brings-the-kept-rules", func() {
		h.expectText(h.rootSh("systemctl show -p After serverdock-firewall.service"), "the order at boot", "nftables.service")
		h.expectText(h.rootSh("systemctl is-enabled serverdock-firewall.service"), "the unit", "enabled")
		h.must(h.rootSh("nft delete table inet serverdock && systemctl restart serverdock-firewall.service"), "as after a boot")
		reach("after the restore", guarded)
		if got := h.rootSh("nft list table inet other").Out; got != other {
			h.t.Errorf("another table changed:\n%s", got)
		}
	})

	h.sub("a-restart-during-the-wait-brings-the-old-rules", func() {
		if a := set("on", "these", "203.0.113.9"); a.State != "succeeded" {
			h.t.Fatalf("%+v", a)
		}
		reach("SSH for somebody else only", map[int]bool{22: false, 2222: false, 443: true})
		h.must(h.rootSh("touch /tmp/fw-say-ssh"), "speak over SSH")
		h.waitFor("the open SSH session to answer", 20*time.Second, time.Second, func() bool { return h.exists("/tmp/fw-heard-ssh") })
		h.expectText(h.rootSh("cat /tmp/fw-heard-ssh"), "the open SSH session", "still")
		// Whoever holds the lock for a while is waited for: the server is not opened for it.
		h.must(h.sudo("systemd-run", "--unit", "fw-lock", "flock", "/run/serverdock-firewall.lock", "sleep", "40"), "holding the lock")
		h.must(h.rootSh("systemctl restart serverdock-firewall.service"), "restart")
		if waits() {
			h.t.Error("it still waits")
		}
		reach("the old rules", guarded)
	})

	h.sub("old-rules-that-cannot-load-leave-it-open", func() {
		saved := h.readRoot(fwActive)
		if a := set("on", "these", "10.99.0.2"); a.State != "succeeded" {
			h.t.Fatalf("%+v", a)
		}
		h.must(h.rootSh("echo broken > "+fwActive), "breaking the confirmed rules")
		h.waitFor("the table to go", 2*time.Minute, time.Second, func() bool { return table().Code != 0 })
		reach("open", all)
		h.must(h.rootSh("printf %s "+shq(saved)+" > "+fwActive+" && systemctl reset-failed; systemctl restart serverdock-firewall.service"), "the confirmed rules again")
		reach("restored", guarded)
	})

	h.sub("off-does-not-wait", func() {
		if a := set("off", "everybody", ""); a.State != "succeeded" {
			h.t.Fatalf("%+v", a)
		}
		if waits() || table().Code == 0 {
			h.t.Error("still on or waiting")
		}
		reach("off", all)
	})

	h.sub("the-console", func() {
		if a := set("on", "everybody", ""); a.State != "succeeded" {
			h.t.Fatalf("%+v", a)
		}
		h.expectCode(h.sd("firewall", "off"), 0, "firewall off")
		reach("after firewall off", all)
		if a := set("on", "everybody", ""); a.State == "succeeded" || a.Reason != "firewall_console_off" {
			h.t.Errorf("after firewall off: %+v", a)
		}
		h.expectCode(h.sd("firewall", "enable"), 0, "firewall enable")
		if a := set("on", "everybody", ""); a.State != "succeeded" {
			h.t.Fatalf("%+v", a)
		}
		if a := ask(jobSocket, "firewall.keep", map[string]string{"id": changeID(), "session": "s1"}); a.State != "succeeded" {
			h.t.Fatalf("keep: %+v", a)
		}
		h.expectText(h.sd("firewall", "status"), "status", "on")
	})

	h.sub("off-on-a-full-disk", func() {
		turnOn := func() {
			h.t.Helper()
			if a := set("on", "everybody", ""); a.State != "succeeded" {
				h.t.Fatalf("%+v", a)
			}
			if a := ask(jobSocket, "firewall.keep", map[string]string{"id": changeID(), "session": "s1"}); a.State != "succeeded" {
				h.t.Fatalf("keep: %+v", a)
			}
		}
		full := func(dir string) {
			h.t.Helper()
			h.must(h.rootSh("sh /usr/local/lib/fw-full.sh "+dir), "filling "+dir)
		}
		gone := func(what string) {
			h.t.Helper()
			if table().Code == 0 {
				h.t.Error(what + ": the rules are still loaded")
			}
			if got := h.rootSh("systemctl is-enabled serverdock-firewall.service").Out; !strings.Contains(got, "disabled") {
				h.t.Errorf("%s: the unit is %q", what, got)
			}
		}
		free := func(dir string) {
			h.t.Helper()
			h.must(h.rootSh("umount "+dir), "unmounting "+dir)
		}

		turnOn()
		full("/var/lib/serverdock-host")
		h.expectCode(h.sd("firewall", "off"), 0, "firewall off with the state's disk full")
		gone("state full")
		free("/var/lib/serverdock-host")

		h.expectCode(h.sd("firewall", "enable"), 0, "firewall enable")
		turnOn()
		full("/etc/serverdock")
		h.expectCode(h.sd("firewall", "off"), 0, "firewall off with /etc full")
		gone("/etc full")
		h.must(h.rootSh("test -e /etc/serverdock/firewall.off"), "the marker")
		free("/etc/serverdock")

		h.expectCode(h.sd("firewall", "enable"), 0, "firewall enable")
		turnOn()
		full("/var/lib/serverdock-cli")
		h.expectCode(h.sd("firewall", "off"), 0, "firewall off with no room beside the program")
		gone("wrapper's disk full")
		free("/var/lib/serverdock-cli")
		h.expectCode(h.sd("firewall", "off"), 0, "firewall off again")
		h.expectCode(h.sd("firewall", "enable"), 0, "firewall enable again")
		reach("after the full disk", all)
	})

	h.sub("ufw-stays-on-until-keep", func() {
		if a := set("off", "everybody", ""); a.State != "succeeded" {
			h.t.Fatalf("%+v", a)
		}
		h.must(h.rootSh("ufw allow 22/tcp && ufw allow 2222/tcp && ufw allow 80/tcp && ufw allow 443/tcp && ufw --force enable"), "ufw")
		forward := h.rootSh("iptables -S FORWARD | head -1; ip6tables -S FORWARD | head -1").Out
		replace := func() {
			h.t.Helper()
			var data struct {
				UFW struct {
					Seen  string
					Lost  []string
					Ports []struct {
						Port      string
						Everybody bool
					}
				}
			}
			a := ask(jobSocket, "firewall.read", nil)
			if err := json.Unmarshal(a.Data, &data); err != nil || data.UFW.Seen == "" {
				h.t.Fatalf("read: %v %+v %s", err, a, a.Data)
			}
			var wider []string
			for _, p := range data.UFW.Ports {
				if !p.Everybody {
					wider = append(wider, p.Port)
				}
			}
			v := map[string]string{"state": "on", "ssh": "everybody", "session": "s1", "ufw": "yes", "ufw_seen": data.UFW.Seen, "ufw_lost": strconv.Itoa(len(data.UFW.Lost))}
			if len(wider) > 0 {
				v["ufw_wider"] = strings.Join(wider, ",")
			}
			if a := ask(jobSocket, "firewall.set", v); a.State != "succeeded" {
				h.t.Fatalf("%+v", a)
			}
			h.expectText(h.rootSh("ufw status"), "ufw while it waits", "Status: active")
		}
		replace()
		h.must(h.rootSh("systemctl restart serverdock-firewall.service"), "a restart before Keep")
		h.expectText(h.rootSh("ufw status"), "ufw after the restart", "Status: active")
		replace()
		if a := ask(jobSocket, "firewall.keep", map[string]string{"id": changeID(), "session": "s1"}); a.State != "succeeded" {
			h.t.Fatalf("keep: %+v", a)
		}
		h.expectText(h.rootSh("ufw status"), "ufw after Keep", "Status: inactive")
		if got := h.rootSh("iptables -S FORWARD | head -1; ip6tables -S FORWARD | head -1").Out; got != forward {
			h.t.Errorf("FORWARD was %q and is %q", forward, got)
		}
		reach("after ufw", guarded)
	})

	h.sub("uninstall-removes-it", func() {
		h.expectCode(h.sd("uninstall", "--yes"), 0, "uninstall")
		if table().Code == 0 || h.exists(fwDir) || h.exists(unitDir+"serverdock-firewall.service") {
			h.t.Error("something of the firewall is left")
		}
		// ServerDock and its proxy are gone, so only the others still listen.
		reach("after uninstall", map[int]bool{22: true, 2222: true, 6379: true})
		if got := h.rootSh("nft list table inet other").Out; got != other {
			h.t.Errorf("another table changed:\n%s", got)
		}
	})
}
