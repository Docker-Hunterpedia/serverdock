package hostfw

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fake is a server in a directory: its programs are answered here.
type fake struct {
	t    *testing.T
	root string
	h    *Host

	loaded string // the rules the kernel holds ("" none)
	armed  bool
	calls  []string
	mono   int64
	boot   string
	out    map[string]string // answers by the command's text
	fail   map[string]bool
	ufw    bool
	wg     bool
	// forward is the FORWARD policy by program; stubborn: setting it changes nothing.
	forward  map[string]string
	stubborn bool
	// disableDies: `ufw disable` flushes and then fails.
	disableDies bool
	// ufwOff: the package is there and ufw is off.
	ufwOff bool
	nextSock    int
	tcp         []string
}

const testHeader = "# Written by ServerDock"

func newFake(t *testing.T) *fake {
	f := &fake{t: t, root: t.TempDir(), mono: 1000, boot: "boot-1", out: map[string]string{}, fail: map[string]bool{}, nextSock: 100,
		forward: map[string]string{"iptables": "ACCEPT", "ip6tables": "ACCEPT"}}
	sys := &Sys{Root: f.root, RootUID: os.Getuid(), GID: os.Getgid(), Run: f.run,
		Has: func(n string) bool {
			return n == "nft" || n == "ufw" && (f.ufw || f.ufwOff) || n == "wg" && f.out["wg show all listen-port"] != "" || n == "wg" && f.wg
		}}
	f.h = &Host{Sys: sys, Header: testHeader, BootID: func() string { return f.boot }, Mono: func() int64 { f.mono += 10; return f.mono }}
	f.write("/proc/net/tcp", "  sl  local_address rem_address   st\n")
	f.write("/usr/sbin/sshd", "x")
	f.out["/usr/sbin/sshd -T"] = "port 22\nlistenaddress 0.0.0.0:22\n"
	f.out["ip -4 -j route show table all"] = `[{"dst":"default","dev":"eth0"}]`
	f.out["ip -6 -j route show table all"] = `[]`
	f.listen("sshd", "/usr/sbin/sshd", 700, 22, 0, "0.0.0.0")
	f.out["systemctl show --property=MainPID --value ssh.service"] = "700\n"
	f.listen("serverdock", "/var/lib/serverdock/bin/serverdock", 800, 443, 998, "0.0.0.0")
	f.listen("serverdock", "/var/lib/serverdock/bin/serverdock", 800, 8443, 998, "::")
	f.out["systemctl show --property=MainPID --value serverdock.service"] = "800\n"
	return f
}

func (f *fake) write(path, text string) {
	f.t.Helper()
	p := filepath.Join(f.root, path)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o755); err != nil {
		f.t.Fatal(err)
	}
}

func procAddr(s string, port int) string {
	a := netip.MustParseAddr(s)
	b := a.AsSlice()
	for i := 0; i < len(b); i += 4 {
		binary.LittleEndian.PutUint32(b[i:], binary.BigEndian.Uint32(b[i:]))
	}
	return strings.ToUpper(hex.EncodeToString(b)) + fmt.Sprintf(":%04X", port)
}

// listen adds a process that listens on a TCP port.
func (f *fake) listen(comm, exe string, pid, port, uid int, addr string) {
	f.t.Helper()
	f.nextSock++
	f.write(exe, "x")
	base := fmt.Sprintf("/proc/%d", pid)
	f.write(base+"/comm", comm+"\n")
	_ = os.MkdirAll(filepath.Join(f.root, base, "fd"), 0o755)
	link := filepath.Join(f.root, base, "exe")
	_ = os.Remove(link)
	if err := os.Symlink(filepath.Join(f.root, exe), link); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Symlink(fmt.Sprintf("socket:[%d]", f.nextSock), filepath.Join(f.root, base, "fd", fmt.Sprint(f.nextSock))); err != nil {
		f.t.Fatal(err)
	}
	remote := "0.0.0.0"
	file := "/proc/net/tcp"
	if netip.MustParseAddr(addr).Is6() {
		remote, file = "::", "/proc/net/tcp6"
	}
	line := fmt.Sprintf("   0: %s %s 0A 00000000:00000000 00:00000000 00000000 %5d        0 %d 1\n", procAddr(addr, port), procAddr(remote, 0), uid, f.nextSock)
	old, _ := os.ReadFile(filepath.Join(f.root, file))
	f.write(file, string(old)+line)
}

// The exe links of the fake point into its own directory: scan compares without it.
func (f *fake) run(ctx context.Context, argv ...string) ([]byte, error) {
	cmd := strings.ReplaceAll(strings.Join(argv, " "), f.root, "")
	f.calls = append(f.calls, cmd)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.fail[cmd] {
		return []byte("failed"), errors.New("exit 1")
	}
	for prefix := range f.fail {
		if strings.HasPrefix(cmd, prefix) {
			return []byte("failed"), errors.New("exit 1")
		}
	}
	if out, ok := f.out[cmd]; ok {
		return []byte(out), nil
	}
	switch {
	case cmd == "nft list tables":
		if f.loaded != "" {
			return []byte("table ip filter\ntable inet serverdock\n"), nil
		}
		return []byte("table ip filter\n"), nil
	case strings.HasPrefix(cmd, "nft -j -f "):
		b, err := os.ReadFile(argv[3])
		if err != nil {
			return nil, err
		}
		f.loaded = ""
		if strings.Contains(string(b), `"chain"`) {
			f.loaded = string(b)
		}
	case cmd == "nft delete table inet serverdock":
		f.loaded = ""
	case strings.HasPrefix(cmd, "systemd-run "):
		f.armed = true
	case cmd == "systemctl stop "+UndoTimer:
		f.armed = false
	case cmd == "systemctl start "+Unit:
		f.restore()
	case cmd == "ufw status":
		if f.ufw {
			return []byte("Status: active\n"), nil
		}
		return []byte("Status: inactive\n"), nil
	case cmd == "ufw disable":
		// What the real one does: ufw off, and FORWARD left at ACCEPT.
		f.ufw, f.ufwOff = false, true
		f.forward = map[string]string{"iptables": "ACCEPT", "ip6tables": "ACCEPT"}
		if f.disableDies {
			return []byte("failed"), errors.New("exit 1")
		}
	case len(argv) == 3 && argv[1] == "-S" && argv[2] == "FORWARD":
		return []byte("-P FORWARD " + f.forward[argv[0]] + "\n-A FORWARD -j DOCKER-USER\n"), nil
	case len(argv) == 4 && argv[1] == "-P" && argv[2] == "FORWARD":
		if !f.stubborn {
			f.forward[argv[0]] = argv[3]
		}
	}
	return nil, nil
}

// restore is what the boot unit and the timer do.
func (f *fake) restore() {
	b, err := os.ReadFile(filepath.Join(f.root, Dir, ActiveFile))
	if err != nil {
		f.t.Fatalf("nothing to restore: %v", err)
	}
	f.loaded = ""
	if strings.Contains(string(b), `"chain"`) {
		f.loaded = string(b)
	}
	_ = os.RemoveAll(filepath.Join(f.root, PendingDir))
}

func (f *fake) ran(prefix string) bool {
	return slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, prefix) })
}

func (f *fake) waiting() bool {
	_, _, ok, _ := f.h.pending()
	return ok
}

func (f *fake) read() Data { return f.h.Read(context.Background()) }

func rule(t *testing.T, on bool, ssh string, addrs, keep []string) Rule {
	t.Helper()
	r, err := CheckRule(on, ssh, addrs, keep)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

const (
	idA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	idB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func (f *fake) apply(id string, r Rule) string {
	return f.h.Apply(context.Background(), ApplyInput{Rule: r, ID: id, Session: "sess1"})
}
