package e2e

import (
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/e2e/relset"
)

// The shell on the server (plan 0047 B1) on a real systemd: the units, the session process
// and the commands at the console. The runner's own account has passwordless sudo, which is
// one of the accounts the root rule names.

const (
	shellClientPath = "/tmp/sd-shell-client.py"
	shellSocket     = "/run/serverdock-host-shell.sock"
	shellUnitDir    = "/etc/systemd/system/serverdock-host-shell"
)

// shellClient speaks the terminal's frames on the socket, as the panel will.
const shellClient = `import socket, struct, sys, time
s = socket.socket(socket.AF_UNIX); s.connect('` + shellSocket + `'); s.settimeout(1)
def send(t, p=b''): s.sendall(bytes([t]) + struct.pack('>H', len(p)) + p)
buf = b''
def drain(sec):
    global buf
    end = time.time() + sec
    while time.time() < end:
        try:
            d = s.recv(65536)
        except socket.timeout:
            continue
        except OSError:
            return False
        if not d: return False
        buf += d
    return True
drain(5)
if buf[:1] == b'{' or not buf:
    print('ANSWER', buf); sys.exit(0)
for line in sys.argv[2:]:
    send(1, line.encode() + b'\n'); drain(3)
out, i = b'', 0
while i + 3 <= len(buf):
    n = struct.unpack('>H', buf[i+1:i+3])[0]
    if buf[i] == 1: out += buf[i+3:i+3+n]
    i += 3 + n
print(out.decode(errors='replace'), flush=True)
if sys.argv[1] == 'hold':
    print('HOLDING', flush=True); print('STILL' if drain(600) else 'CLOSED', flush=True)
else:
    send(5); drain(3)
`

func TestE2EHostShell(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	h.must(h.run(opts{Stdin: shellClient}, "sudo", "-n", "sh", "-c", "cat > "+shellClientPath+" && chmod 0644 "+shellClientPath), "writing the client")
	h.must(h.rootSh("id sdops >/dev/null 2>&1 || useradd -m -s /bin/bash sdops"), "making the account")

	enable := func(args string) result {
		return h.rootSh(`echo yes | script -qec "` + wrapper + ` host-shell enable ` + args + `" /dev/null`)
	}
	client := func(lines ...string) result {
		return h.sudoO(opts{Timeout: 3 * time.Minute}, append([]string{"runuser", "-u", "serverdock", "--", "python3", shellClientPath, "end"}, lines...)...)
	}
	// hold opens a shell and keeps it, in the background.
	hold := func() {
		h.must(h.rootSh("rm -f /tmp/sd-shell-hold.log; nohup runuser -u serverdock -- python3 "+shellClientPath+" hold 'setsid sleep 1003 &' >/tmp/sd-shell-hold.log 2>&1 &"), "opening a shell")
		h.waitFor("an open shell", time.Minute, time.Second, func() bool {
			return strings.Contains(h.rootSh("cat /tmp/sd-shell-hold.log").All(), "HOLDING")
		})
	}
	closed := func(what string) {
		h.t.Helper()
		h.waitFor(what+": the shell to end", time.Minute, time.Second, func() bool {
			return strings.Contains(h.rootSh("cat /tmp/sd-shell-hold.log").All(), "CLOSED")
		})
		if r := h.rootSh("pgrep -af 'host-shell-session$|^sleep 1003'"); r.Code == 0 {
			h.t.Errorf("%s: still running: %s", what, r.Out)
		}
		if h.exists(shellUnitDir+".socket") || h.exists(shellSocket) {
			h.t.Errorf("%s: the socket or its unit is left", what)
		}
	}

	h.sub("off-by-default", func() {
		h.expectText(h.sd("host-shell", "status"), "status", "is off")
		if h.exists(shellUnitDir + ".socket") {
			h.t.Error("an install wrote the shell's units")
		}
	})
	h.sub("root-rule", func() {
		h.expectText(enable("--user runner"), "enable for a passwordless account", "--allow-root", "Nothing was changed")
		h.expectText(enable("--user serverdock"), "enable for the service account", "Nothing was changed")
	})
	h.sub("enable-twice-and-a-session", func() {
		for range 2 {
			h.expectText(enable("--user sdops"), "enable", "is on, as sdops")
			h.expectText(h.sd("host-shell", "status"), "status", "on, as sdops")
		}
		h.expectText(client("id", "grep -E '^Uid' /proc/$PPID/status"), "a session", "(sdops)", "Uid:")
		h.expectText(h.rootSh("runuser -u sdops -- python3 "+shellClientPath+" end id"), "another user on the socket", "PermissionError")
		h.waitFor("no process at rest", time.Minute, time.Second, func() bool {
			return h.rootSh("pgrep -af 'host-shell-session$'").Code != 0
		})
	})
	h.sub("commands-inside-refuse", func() {
		h.must(h.rootSh("echo 'sdops ALL=(ALL) NOPASSWD: ALL' >/etc/sudoers.d/sdops && chmod 0440 /etc/sudoers.d/sdops"), "a sudo rule")
		h.expectText(client("id"), "an account that became root in practice", "account_can_become_root")
		h.expectText(enable("--user sdops --allow-root"), "enable with --allow-root", "without a password", "is on")
		h.expectText(client("sudo -i", "serverdock stop", "exit"), "after sudo -i", "not in the shell from the panel")
		h.expectText(client("sudo su -", "serverdock uninstall --yes", "exit"), "after su -", "not in the shell from the panel")
		if h.active() != "active" {
			h.t.Error("the panel was stopped from inside the shell")
		}
	})
	h.sub("disable-ends-an-open-shell", func() {
		hold()
		for range 2 {
			h.expectText(h.sd("host-shell", "disable"), "disable", "is off")
		}
		closed("disable")
	})
	h.sub("uninstall-ends-an-open-shell", func() {
		h.expectText(enable("--user sdops --allow-root"), "enable", "is on")
		hold()
		h.expectCode(h.sd("uninstall", "--yes"), 0, "uninstall")
		closed("uninstall")
	})
}
