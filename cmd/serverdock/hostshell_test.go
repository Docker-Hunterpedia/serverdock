//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// shellHost is the fake host with accounts and a systemd that knows the shell's units.
type shellHost struct {
	*fakeHost
	sudo    map[string]string // account -> the answer of `sudo -l`; "" fails
	noSudo  bool
	socket  bool // the socket is listening
	live    []string
	stuck   bool // stopping the shells does nothing
	answers string
	onCall  func(line string)
}

const (
	noSudoAnswer   = "User x is not allowed to run sudo on h.\n"
	passwordAnswer = "Matching Defaults entries for x on h:\n    env_reset\n\nUser x may run the following commands on h:\n    (ALL : ALL) ALL\n"
)

func newShellHost(t *testing.T) *shellHost {
	t.Helper()
	h := &shellHost{fakeHost: newHost(t), sudo: map[string]string{}, answers: "yes"}
	h.users[serviceUser] = userInfo{UID: 998, GID: 998}
	for _, d := range []string{"/bin", "/etc/serverdock", "/run/systemd/system", "/var/run", "/usr/sbin"} {
		if err := os.MkdirAll(h.p(d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.file("/bin/bash", "#!", 0o755)
	h.file("/usr/sbin/nologin", "#!", 0o755)
	h.file(instWrapper, wrapperScript, 0o755)
	h.file("/etc/passwd", strings.Join([]string{
		"root:x:0:0::/root:/bin/bash",
		"ops:x:1000:1000::/home/ops:/bin/bash",
		"cloud:x:1001:1001::/home/cloud:/bin/bash",
		"keyonly:x:1002:1002::/home/keyonly:/bin/bash",
		"locked:x:1003:1003::/home/l:/bin/bash",
		"gone:x:1004:1004::/home/g:/bin/bash",
		"stale:x:1005:1005::/home/s:/bin/bash",
		"mail:x:8:8::/var/mail:/usr/sbin/nologin",
		"toor:x:0:1006::/root:/bin/bash",
		"dock:x:1007:1007::/home/d:/bin/bash",
		"dprim:x:1008:110::/home/d:/bin/bash",
		"disky:x:1009:1009::/home/d:/bin/bash",
		"sock:x:1010:1010::/home/d:/bin/bash",
		"iadmin:x:1011:1011::/home/d:/bin/bash",
		"virt:x:1012:1012::/home/d:/bin/bash",
		"micro:x:1013:1013::/home/d:/bin/bash",
		"blank:x:1014:1014::/home/d:/bin/bash",
		"twin:x:998:998::/home/t:/bin/bash",
		serviceUser + ":x:998:998::/var/lib/serverdock:/bin/bash",
	}, "\n")+"\n", 0o644)
	shadow := []string{}
	for name, pw := range map[string]string{"root": "*", "ops": "$y$j9T$x", "cloud": "!", "keyonly": "*", "locked": "!$y$j9T$x", "gone": "$y$j9T$x",
		"stale": "$y$j9T$x", "mail": "*", "toor": "*", "dock": "!*", "dprim": "!!", "disky": "*", "sock": "*", "twin": "*", "iadmin": "*", "virt": "*", "micro": "*", "blank": "", serviceUser: "!"} {
		changed, max, expire := "20000", "99999", ""
		if name == "gone" {
			expire = "1"
		}
		if name == "stale" {
			changed = "0"
		}
		shadow = append(shadow, strings.Join([]string{name, pw, changed, "0", max, "7", "", expire, ""}, ":"))
	}
	h.file("/etc/shadow", strings.Join(shadow, "\n")+"\n", 0o600)
	h.file("/etc/group", "root:x:0:\nsudo:x:27:ops\ndocker:x:110:dock\nlxd:x:111:\nincus:x:112:\ndisk:x:6:disky\nwheel:x:120:ops\nincus-admin:x:113:iadmin\nlibvirt:x:114:virt\nmicrok8s:x:115:micro\n", 0o644)
	h.env.RootUID = os.Geteuid()
	h.env.Run = h
	h.env.Ask = func(string) (string, bool) { return h.answers, true }
	return h
}

func (h *shellHost) file(abs, text string, mode os.FileMode) {
	h.t.Helper()
	if err := os.MkdirAll(h.p(abs[:strings.LastIndexByte(abs, '/')]), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(h.p(abs), []byte(text), mode); err != nil {
		h.t.Fatal(err)
	}
	if err := os.Chmod(h.p(abs), mode); err != nil {
		h.t.Fatal(err)
	}
}

func (h *shellHost) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	line := name + " " + strings.Join(args, " ")
	switch {
	case name == "sudo":
		if h.noSudo {
			return nil, checks.ErrNotFound
		}
		if strings.Join(args[:3], " ") != "-n -l -U" {
			h.t.Errorf("sudo was run as %q", line)
		}
		out, ok := h.sudo[args[3]]
		if !ok {
			return []byte(noSudoAnswer), nil
		}
		if out == "" {
			return nil, errors.New("exit status 1")
		}
		return []byte(out), nil
	case name != "systemctl":
		return h.fakeHost.Run(ctx, name, args...)
	}
	h.mu.Lock()
	h.calls = append(h.calls, line)
	h.mu.Unlock()
	if h.onCall != nil {
		h.onCall(line)
	}
	for _, f := range h.failCalls {
		if strings.HasPrefix(line, f) {
			return nil, errors.New("exit status 1")
		}
	}
	switch line {
	case "systemctl enable --now " + hostShellSocketName:
		h.socket = true
	case "systemctl disable --now " + hostShellSocketName, "systemctl stop " + hostShellSocketName:
		h.socket = false
	case "systemctl stop " + hostShellInstances:
		if !h.stuck {
			h.live = nil
		}
	case "systemctl is-active " + hostShellSocketName:
		if h.socket {
			return []byte("active\n"), nil
		}
		return []byte("inactive\n"), errors.New("exit status 3")
	case "systemctl list-units --all --plain --no-legend " + hostShellInstances:
		var out string
		for _, u := range h.live {
			out += u + " loaded active running ServerDock: one shell on the server\n"
		}
		return []byte(out), nil
	}
	return nil, nil
}

func (h *shellHost) cmd(action string, o hostShellOpts) (int, string) {
	h.out.Reset()
	code := runHostShellCmd(context.Background(), h.env, action, o)
	return code, h.out.String()
}

func (h *shellHost) on() bool {
	_, err := h.env.readHostShellConfig()
	k1, _, _ := lstatKind(h.p(hostShellSocketUnit))
	k2, _, _ := lstatKind(h.p(hostShellServiceUnit))
	return err == nil && h.socket && k1 == "file" && k2 == "file"
}

func (h *shellHost) nothingLeft() bool {
	for _, p := range []string{hostShellConf, hostShellSocketUnit, hostShellServiceUnit} {
		if k, _, _ := lstatKind(h.p(p)); k != "" {
			return false
		}
	}
	return !h.socket && len(h.live) == 0
}

// Install and upgrade really write the units of a shell that is on again (review S4).
func TestInstallAndUpgradeRefreshTheHostShellUnits(t *testing.T) {
	for _, name := range []string{"upgrade to a newer one", "install again"} {
		t.Run(name, func(t *testing.T) {
			h, o := upgradeHost(t)
			if name == "install again" {
				o = h.release("0.1.0", "0.1.0")
			}
			older := unitHeader + "\nan older text\n"
			for abs := range hostShellUnits() {
				if err := os.MkdirAll(h.p(abs[:strings.LastIndexByte(abs, '/')]), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(h.p(abs), []byte(older), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if code, out := h.run(o); code != 0 {
				t.Fatal(code, out)
			}
			for abs, want := range hostShellUnits() {
				if b, err := os.ReadFile(h.p(abs)); err != nil || string(b) != want {
					t.Error(abs, err, string(b))
				}
			}
		})
	}
}

// The two commands that stop the panel without going through the installer (review S4).
func TestStopAndRestoreRefuseInsideTheHostShell(t *testing.T) {
	h := newShellHost(t)
	fakeProc(h.fakeHost, "0::/system.slice/serverdock-host-shell@0-1.service\n")
	old := ownProc
	ownProc = h.p("/proc")
	t.Cleanup(func() { ownProc = old })
	for name, run := range map[string]func(out, errs io.Writer) int{
		"stop": func(out, errs io.Writer) int { return stopMain(nil, out, errs) },
		"state restore": func(out, errs io.Writer) int {
			return stateRestore([]string{"restore", "--data", t.TempDir(), "x"}, strings.NewReader(""), false, 0, out, errs)
		},
	} {
		var errs bytes.Buffer
		if code := run(io.Discard, &errs); code != 1 || !strings.Contains(errs.String(), "not in the shell from the panel") {
			t.Error(name, code, errs.String())
		}
	}
}

// The permission goes first: nothing new opens while the running shells are ended (review S4).
func TestHostShellDisableRemovesThePermissionFirst(t *testing.T) {
	h := newShellHost(t)
	if code, out := h.cmd("enable", hostShellOpts{User: "ops"}); code != 0 {
		t.Fatal(out)
	}
	asked := 0
	h.onCall = func(line string) {
		if strings.Contains(line, "stop") || strings.Contains(line, "disable") {
			asked++
			if _, err := h.env.readHostShellConfig(); !errors.Is(err, errShellOff) {
				t.Error("still permitted at", line, err)
			}
		}
	}
	if code, out := h.cmd("disable", hostShellOpts{}); code != 0 || asked == 0 {
		t.Fatal(code, asked, out)
	}
}

func TestHostShellEnableStatusDisableTwiceEach(t *testing.T) {
	h := newShellHost(t)
	if code, out := h.cmd("status", hostShellOpts{}); code != 0 || !strings.Contains(out, "is off") {
		t.Fatal(code, out)
	}
	// The panel's account reads the permission file, so its directory is opened to it
	// whatever it was.
	if err := os.Chmod(h.p(instEtc), 0o700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		code, out := h.cmd("enable", hostShellOpts{User: "ops"})
		if code != 0 || !h.on() || !strings.Contains(out, "does not protect") {
			t.Fatal(code, out)
		}
	}
	if st, err := os.Stat(h.p(instEtc)); err != nil || st.Mode().Perm() != 0o755 {
		t.Fatal(st, err)
	}
	for range 2 {
		code, out := h.cmd("status", hostShellOpts{})
		if code != 0 || !strings.Contains(out, "on, as ops") || strings.Contains(out, "without a password") {
			t.Fatal(code, out)
		}
	}
	h.live = []string{"serverdock-host-shell@0-1.service"} // a shell is open
	for i := range 2 {
		code, out := h.cmd("disable", hostShellOpts{})
		if code != 0 || !h.nothingLeft() || !strings.Contains(out, "is off") || !strings.Contains(out, "sudo -i") {
			t.Fatal(i, code, out)
		}
	}
	if !slices.Contains(h.calls, "systemctl stop "+hostShellInstances) {
		t.Fatal(h.calls)
	}
}

func TestHostShellDisableDoesNotSayOffWhileAShellRuns(t *testing.T) {
	h := newShellHost(t)
	if code, out := h.cmd("enable", hostShellOpts{User: "ops"}); code != 0 {
		t.Fatal(out)
	}
	h.live, h.stuck = []string{"serverdock-host-shell@0-1.service"}, true
	code, out := h.cmd("disable", hostShellOpts{})
	if code == 0 || !strings.Contains(out, "NOT fully off") || !strings.Contains(out, "host-shell@0-1") {
		t.Fatal(code, out)
	}
	// No new session opens meanwhile.
	if _, err := h.env.readHostShellConfig(); !errors.Is(err, errShellOff) {
		t.Fatal(err)
	}
	h.stuck = false
	if code, out := h.cmd("disable", hostShellOpts{}); code != 0 || !h.nothingLeft() {
		t.Fatal(out)
	}
}

// The files are gone or changed by hand, and a shell runs: systemd is still asked and told
// to stop (security B1 S2).
func TestHostShellDisableWithoutItsFiles(t *testing.T) {
	for name, spoil := range map[string]func(*shellHost){
		"the units deleted": func(h *shellHost) {
			for abs := range hostShellUnits() {
				_ = os.Remove(h.p(abs))
			}
		},
		"the units changed": func(h *shellHost) {
			for abs := range hostShellUnits() {
				h.file(abs, "[Unit]\n", 0o644)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newShellHost(t)
			if code, out := h.cmd("enable", hostShellOpts{User: "ops"}); code != 0 {
				t.Fatal(out)
			}
			spoil(h)
			_ = os.Remove(h.p(hostShellConf))
			h.live, h.stuck = []string{"serverdock-host-shell@0-1.service"}, true
			if code, out := h.cmd("status", hostShellOpts{}); code == 0 || !strings.Contains(out, "still holds") {
				t.Fatal("status:", code, out)
			}
			if code, out := h.cmd("disable", hostShellOpts{}); code == 0 || !strings.Contains(out, "NOT fully off") {
				t.Fatal("disable while a shell stays:", code, out)
			}
			h.stuck = false
			if code, out := h.cmd("disable", hostShellOpts{}); code != 0 || h.socket || len(h.live) != 0 {
				t.Fatal("disable:", code, out)
			}
			// Somebody else's files of these names stay.
			if k, _, _ := lstatKind(h.p(hostShellSocketUnit)); (k != "") != (name == "the units changed") {
				t.Error("the socket unit:", k)
			}
		})
	}
}

func TestHostShellEnableRefusals(t *testing.T) {
	cases := []struct {
		name string
		do   func(h *shellHost)
		o    hostShellOpts
		want string
	}{
		{"not root", func(h *shellHost) { h.env.EUID = h.env.RootUID + 1 }, hostShellOpts{User: "ops"}, "as root"},
		{"not yes", func(h *shellHost) { h.answers = "y" }, hostShellOpts{User: "ops"}, "not confirmed"},
		{"no terminal", func(h *shellHost) { h.env.Ask = nil }, hostShellOpts{User: "ops"}, "not confirmed"},
		{"no systemd", func(h *shellHost) { os.RemoveAll(h.p("/run/systemd")) }, hostShellOpts{User: "ops"}, "systemd"},
		{"container", func(h *shellHost) { h.file("/.dockerenv", "", 0o644) }, hostShellOpts{User: "ops"}, "container"},
		{"not installed", func(h *shellHost) { os.Remove(h.p(instWrapper)) }, hostShellOpts{User: "ops"}, "not installed"},
		{"a unit that is not ours", func(h *shellHost) { h.file(hostShellSocketUnit, "[Socket]\n", 0o644) }, hostShellOpts{User: "ops"}, "not written by ServerDock"},
		{"can be root", func(*shellHost) {}, hostShellOpts{User: "dock"}, "--allow-root"},
		{"root without the flag", func(*shellHost) {}, hostShellOpts{User: "root"}, "--allow-root"},
		{"serverdock", func(*shellHost) {}, hostShellOpts{User: serviceUser, AllowRoot: true}, "own account"},
		{"serverdock's uid", func(*shellHost) {}, hostShellOpts{User: "twin", AllowRoot: true}, "user id"},
		{"nologin", func(*shellHost) {}, hostShellOpts{User: "mail"}, "no login shell"},
		{"locked", func(*shellHost) {}, hostShellOpts{User: "locked"}, "locked"},
		{"expired", func(*shellHost) {}, hostShellOpts{User: "gone"}, "expired"},
		{"password must change", func(*shellHost) {}, hostShellOpts{User: "stale"}, "changed first"},
		{"unknown", func(*shellHost) {}, hostShellOpts{User: "nobody-here"}, "no account"},
		{"a name that is a flag", func(*shellHost) {}, hostShellOpts{User: "-U"}, "not an account name"},
		{"a name with a line break", func(*shellHost) {}, hostShellOpts{User: "ops\nallow_root=yes"}, "not an account name"},
		{"no shadow", func(h *shellHost) { os.Remove(h.p("/etc/shadow")) }, hostShellOpts{User: "ops"}, "shadow"},
		{"systemd refuses", func(h *shellHost) { h.failCalls = []string{"systemctl enable"} }, hostShellOpts{User: "ops"}, "shell is off"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newShellHost(t)
			c.do(h)
			code, out := h.cmd("enable", c.o)
			if code == 0 || !strings.Contains(out, c.want) {
				t.Fatal(code, out)
			}
			if k, _, _ := lstatKind(h.p(hostShellConf)); k != "" || h.socket {
				t.Fatal("the shell was turned on: ", out)
			}
		})
	}
}

func TestHostShellRootRule(t *testing.T) {
	cases := []struct {
		name, user, sudo, want string // want "": not root
		noSudo                 bool
	}{
		{name: "ordinary", user: "ops", sudo: passwordAnswer},
		{name: "no sudo rules", user: "ops"},
		{name: "no sudo program", user: "ops", noSudo: true},
		{name: "a locked password that means no password", user: "cloud"},
		{name: "key only", user: "keyonly"},
		{name: "NOPASSWD", user: "ops", sudo: "User ops may run the following commands on h:\n    (ALL) NOPASSWD: ALL\n", want: "without a password"},
		{name: "NOPASSWD for one command", user: "ops", sudo: passwordAnswer + "    (root) NOPASSWD: /bin/ls\n", want: "without a password"},
		{name: "!authenticate", user: "ops", sudo: "Matching Defaults entries for ops on h:\n    env_reset, !authenticate\n\n" + passwordAnswer, want: "without a password"},
		{name: "exempt_group", user: "ops", sudo: "Matching Defaults entries for ops on h:\n    exempt_group=wheel, env_reset\n\n" + passwordAnswer, want: "exempt_group wheel"},
		{name: "exempt_group of others", user: "keyonly", sudo: "Matching Defaults entries for keyonly on h:\n    exempt_group=wheel\n\n" + passwordAnswer},
		{name: "sudo fails", user: "ops", sudo: "fail", want: "cannot be read"},
		{name: "an answer that is not understood", user: "ops", sudo: "Benutzer ops darf\n", want: "cannot be read"},
		{name: "uid 0", user: "root", want: "user id 0"},
		{name: "a second uid 0", user: "toor", want: "user id 0"},
		{name: "in docker", user: "dock", want: "group docker"},
		{name: "docker as primary group", user: "dprim", want: "group docker"},
		{name: "in disk", user: "disky", want: "group disk"},
		{name: "in incus-admin", user: "iadmin", want: "group incus-admin"},
		{name: "in libvirt", user: "virt", want: "group libvirt"},
		{name: "in microk8s", user: "micro", want: "group microk8s"},
		{name: "an empty password", user: "blank", sudo: passwordAnswer, want: "empty password"},
		{name: "one sudo password for all terminals", user: "ops", sudo: "Matching Defaults entries for ops on h:\n    timestamp_type=global\n\n" + passwordAnswer, want: "all its terminals"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newShellHost(t)
			h.noSudo = c.noSudo
			if c.sudo == "fail" {
				h.sudo[c.user] = ""
			} else if c.sudo != "" {
				h.sudo[c.user] = c.sudo
			}
			a, err := h.env.shellAccountFor(c.user)
			if err != nil {
				t.Fatal(err)
			}
			why := strings.Join(h.env.canBecomeRoot(context.Background(), a), "; ")
			if c.want == "" && why != "" || c.want != "" && !strings.Contains(why, c.want) {
				t.Fatalf("why = %q, want %q", why, c.want)
			}
		})
	}
	// The Docker socket's group, whatever it is called.
	h := newShellHost(t)
	h.file(dockerSocketPath, "", 0o660)
	st, _ := os.Stat(h.p(dockerSocketPath))
	gid, _ := statGID(st)
	why := h.env.canBecomeRoot(context.Background(), shellAccount{Name: "sock", UID: 1010, GID: gid, Groups: []int{gid}})
	if !strings.Contains(strings.Join(why, ";"), "Docker socket") {
		t.Fatal(why)
	}
}

func TestHostShellAllowRootIsRecordedAndStatusSaysIt(t *testing.T) {
	h := newShellHost(t)
	if code, out := h.cmd("enable", hostShellOpts{User: "dock", AllowRoot: true}); code != 0 || !strings.Contains(out, "without a password") {
		t.Fatal(out)
	}
	cfg, err := h.env.readHostShellConfig()
	if err != nil || cfg != (hostShellConfig{User: "dock", AllowRoot: true, CanRoot: true}) {
		t.Fatal(cfg, err)
	}
	if _, out := h.cmd("status", hostShellOpts{}); !strings.Contains(out, "dock can become root without a password") {
		t.Fatal(out)
	}
	// Turning it on for another account ends the shells of the old one.
	h.live = []string{"serverdock-host-shell@0-1.service"}
	if code, out := h.cmd("enable", hostShellOpts{User: "ops"}); code != 0 || len(h.live) != 0 || !h.on() {
		t.Fatal(out, h.live)
	}
}

func TestHostShellConfigOnlyOfRootCounts(t *testing.T) {
	h := newShellHost(t)
	ok := "user=ops\nallow_root=no\ncan_become_root=no\n"
	h.file(hostShellConf, ok, 0o644)
	if _, err := h.env.readHostShellConfig(); err != nil {
		t.Fatal(err)
	}
	h.file(hostShellConf, ok, 0o664)
	if _, err := h.env.readHostShellConfig(); err == nil {
		t.Fatal("a group-writable file counted")
	}
	h.file(hostShellConf, ok, 0o644)
	h.env.RootUID++
	if _, err := h.env.readHostShellConfig(); err == nil {
		t.Fatal("a file of another user counted")
	}
	h.env.RootUID--
	for _, bad := range []string{"user=ops\nallow_root=maybe\n", "user=ops\nextra=1\n", "allow_root=yes\n", "user=a b\n"} {
		h.file(hostShellConf, bad, 0o644)
		if _, err := h.env.readHostShellConfig(); err == nil {
			t.Fatalf("%q counted", bad)
		}
	}
}

func TestHostShellUpgradeRewritesTheUnitsAndKeepsTheAccount(t *testing.T) {
	h := newShellHost(t)
	// Never turned on: install and upgrade write nothing.
	if err := h.env.refreshHostShellUnits(); err != nil || !h.nothingLeft() {
		t.Fatal(err)
	}
	if code, out := h.cmd("enable", hostShellOpts{User: "ops"}); code != 0 {
		t.Fatal(out)
	}
	h.file(hostShellServiceUnit, unitHeader+"\nan older text\n", 0o644)
	if err := h.env.refreshHostShellUnits(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(h.p(hostShellServiceUnit))
	if string(b) != hostShellUnits()[hostShellServiceUnit] || !h.on() {
		t.Fatal(string(b))
	}
	if cfg, _ := h.env.readHostShellConfig(); cfg.User != "ops" {
		t.Fatal(cfg)
	}
}

func TestHostShellUnitText(t *testing.T) {
	u := hostShellUnits()
	for unit, lines := range map[string][]string{
		hostShellSocketUnit: {"ListenStream=/run/serverdock-host-shell.sock", "SocketUser=root", "SocketGroup=serverdock", "SocketMode=0660", "RemoveOnStop=yes", "Accept=yes", "MaxConnections=1"},
		hostShellServiceUnit: {"ExecStart=/usr/local/bin/serverdock host-shell-session", "StandardInput=socket", "StandardOutput=journal", "StandardError=journal",
			"RuntimeMaxSec=31min", "KillMode=control-group", "CollectMode=inactive-or-failed", "TasksMax=512", "SendSIGHUP=yes", "Environment=HOME=/nonexistent"},
	} {
		if !strings.HasPrefix(u[unit], unitHeader+"\n") {
			t.Errorf("%s is not marked as ours", unit)
		}
		for _, l := range lines {
			if !strings.Contains(u[unit], "\n"+l+"\n") {
				t.Errorf("%s lacks %s", unit, l)
			}
		}
	}
}

// fakeProc writes a /proc with this process and its parents.
func fakeProc(h *fakeHost, cgroup string, parents ...string) {
	write := func(name, text string) {
		if err := os.MkdirAll(h.p(name[:strings.LastIndexByte(name, '/')]), 0o755); err != nil {
			h.t.Fatal(err)
		}
		if err := os.WriteFile(h.p(name), []byte(text), 0o644); err != nil {
			h.t.Fatal(err)
		}
	}
	write("/proc/self/cgroup", cgroup)
	pid := os.Getpid()
	for i, cmdline := range parents {
		ppid := 40000 + i
		if i == len(parents)-1 {
			ppid = 1
		}
		write("/proc/"+strconv.Itoa(pid)+"/cmdline", strings.ReplaceAll(cmdline, " ", "\x00")+"\x00")
		write("/proc/"+strconv.Itoa(pid)+"/stat", strconv.Itoa(pid)+" (a) b) S "+strconv.Itoa(ppid)+" 1 1\n")
		pid = ppid
	}
}

func TestInHostShellRefusesWhatWouldEndIt(t *testing.T) {
	for name, c := range map[string]struct {
		cgroup  string
		parents []string
		in      bool
	}{
		"its control group": {"0::/system.slice/system-serverdock\\x2dhost\\x2dshell.slice/serverdock-host-shell@0-1.service\n", nil, true},
		"after sudo -i or su -, in a scope of its own": {"0::/user.slice/session-3.scope\n",
			[]string{"serverdock install", "-bash", "sudo -i", "-bash", "/var/lib/serverdock-cli/cache/ab host-shell-session"}, true},
		"over SSH":           {"0::/user.slice/session-3.scope\n", []string{"serverdock install", "-bash", "sshd: ops"}, false},
		"the word elsewhere": {"0::/a\n", []string{"grep -r host-shell-session /etc", "-bash"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newShellHost(t)
			fakeProc(h.fakeHost, c.cgroup, c.parents...)
			if got := inHostShell(h.p("/proc"), os.Getpid()); got != c.in {
				t.Fatal(got)
			}
			if !c.in {
				return
			}
			calls := len(h.calls)
			for what, run := range map[string]func() int{
				"install":    func() int { return runInstall(context.Background(), h.env, installOpts{}) },
				"upgrade":    func() int { return runUpgrade(context.Background(), h.env, upgradeOpts{}) },
				"uninstall":  func() int { return runUninstall(context.Background(), h.env, uninstallOpts{Yes: true}) },
				"host-shell": func() int { return runHostShellCmd(context.Background(), h.env, "disable", hostShellOpts{}) },
			} {
				h.out.Reset()
				if code := run(); code != 1 || !strings.Contains(h.out.String(), "not in the shell from the panel") {
					t.Fatal(what, code, h.out.String())
				}
			}
			if len(h.calls) != calls {
				t.Fatal("something ran: ", h.calls[calls:])
			}
		})
	}
}

// ---- the session process ----

type fakeShell struct {
	mu      sync.Mutex
	in      strings.Builder
	sizes   []string
	out     *io.PipeReader
	say     *io.PipeWriter
	exited  chan struct{}
	killed  int
	hang    bool // Write never returns
	release chan struct{}
}

func newFakeShell() *fakeShell {
	r, w := io.Pipe()
	return &fakeShell{out: r, say: w, exited: make(chan struct{}), release: make(chan struct{})}
}

func (s *fakeShell) Read(p []byte) (int, error) { return s.out.Read(p) }
func (s *fakeShell) Write(p []byte) (int, error) {
	if s.hang {
		<-s.release
		return 0, io.ErrClosedPipe
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.in.Write(p)
}
func (s *fakeShell) Close() error { s.say.Close(); close(s.release); return nil }
func (s *fakeShell) Resize(c, r int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sizes = append(s.sizes, strconv.Itoa(c)+"x"+strconv.Itoa(r))
	return nil
}
func (s *fakeShell) Exited() <-chan struct{} { return s.exited }
func (s *fakeShell) Kill()                   { s.mu.Lock(); s.killed++; s.mu.Unlock() }

// orderedConn records the first read.
type orderedConn struct {
	net.Conn
	once sync.Once
	note func(string)
}

func (c *orderedConn) Read(p []byte) (int, error) {
	c.once.Do(func() { c.note("first read") })
	return c.Conn.Read(p)
}

type sessionRun struct {
	panel  net.Conn
	sh     *fakeShell
	done   chan int
	mu     sync.Mutex
	events []string
	logs   []string
}

func startSession(t *testing.T, h *shellHost, peer int, dropErr error) *sessionRun {
	t.Helper()
	panel, server := net.Pipe()
	_ = panel.SetDeadline(time.Now().Add(startWait))
	r := &sessionRun{panel: panel, sh: newFakeShell(), done: make(chan int, 1)}
	note := func(s string) { r.mu.Lock(); r.events = append(r.events, s); r.mu.Unlock() }
	sys := sessionSys{
		PeerUID: func() (int, error) { return peer, nil },
		Start:   func(a shellAccount) (ptyShell, error) { note("start " + a.Name); return r.sh, nil },
		Drop:    func(shellAccount) error { note("drop root"); return dropErr },
	}
	go func() {
		r.done <- runHostSession(context.Background(), h.env, &orderedConn{Conn: server, note: note}, sys,
			func(f string, a ...any) { r.mu.Lock(); r.logs = append(r.logs, f); r.mu.Unlock() })
	}()
	t.Cleanup(func() { panel.Close() })
	return r
}

func (r *sessionRun) frame(t *testing.T) (byte, string) {
	t.Helper()
	typ, p, err := agentops.ReadTTYFrame(r.panel, make([]byte, agentops.TTYMaxPayload))
	if err != nil {
		t.Fatal(err)
	}
	return typ, string(p)
}

func (r *sessionRun) refusal(t *testing.T) string {
	t.Helper()
	b, err := io.ReadAll(r.panel)
	if err != nil {
		t.Fatal(err)
	}
	if code := <-r.done; code != 1 {
		t.Fatal(code)
	}
	if len(b) == 0 {
		return ""
	}
	var v map[string]string
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(string(b))
	}
	return v["refused"]
}

func TestHostShellSessionRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		peer    int
		do      func(h *shellHost)
		dropErr error
		want    string
	}{
		"another uid gets not a byte": {peer: 1000, do: func(*shellHost) {}, want: ""},
		"root gets not a byte":        {peer: 0, do: func(*shellHost) {}, want: ""},
		"off":                         {peer: 998, do: func(h *shellHost) { os.Remove(h.p(hostShellConf)) }, want: shellRefusedOff},
		"locked now":                  {peer: 998, do: func(h *shellHost) { h.file(hostShellConf, "user=locked\nallow_root=no\n", 0o644) }, want: shellRefusedAccount},
		"root in practice now": {peer: 998, do: func(h *shellHost) {
			h.sudo["ops"] = "User ops may run the following commands on h:\n    (ALL) NOPASSWD: ALL\n"
		}, want: shellRefusedRoot},
		"root cannot be given up": {peer: 998, do: func(*shellHost) {}, dropErr: errors.New("no"), want: shellRefusedFailed},
	} {
		t.Run(name, func(t *testing.T) {
			h := newShellHost(t)
			h.file(hostShellConf, "user=ops\nallow_root=no\n", 0o644)
			c.do(h)
			r := startSession(t, h, c.peer, c.dropErr)
			if got := r.refusal(t); got != c.want {
				t.Fatalf("refused %q, want %q", got, c.want)
			}
			if slices.Contains(r.events, "first read") {
				t.Fatal("something of the panel was read: ", r.events)
			}
			if c.dropErr == nil && len(r.events) != 0 {
				t.Fatal(r.events)
			}
			if c.dropErr != nil && r.sh.killed == 0 {
				t.Fatal("the shell was left running")
			}
		})
	}
}

func TestHostShellSessionGivesUpRootBeforeItReads(t *testing.T) {
	h := newShellHost(t)
	h.file(hostShellConf, "user=ops\nallow_root=no\n", 0o644)
	r := startSession(t, h, 998, nil)
	if typ, _ := r.frame(t); typ != agentops.TTYStarted {
		t.Fatal(typ)
	}
	send := func(typ byte, p []byte) {
		t.Helper()
		if err := agentops.WriteTTYFrame(r.panel, typ, p); err != nil {
			t.Fatal(err)
		}
	}
	send(agentops.TTYResize, agentops.TTYSize{Cols: 120, Rows: 40}.Payload())
	send(agentops.TTYData, []byte("ls\n"))
	go func() { _, _ = r.sh.say.Write([]byte("output")) }()
	if typ, p := r.frame(t); typ != agentops.TTYData || p != "output" {
		t.Fatal(typ, p)
	}
	// Input and size reached the shell, in that order.
	got := func() (string, string) {
		r.sh.mu.Lock()
		defer r.sh.mu.Unlock()
		return r.sh.in.String(), strings.Join(r.sh.sizes, ",")
	}
	for deadline := time.Now().Add(startWait); ; time.Sleep(time.Millisecond) {
		in, sizes := got()
		if in == "ls\n" && sizes == "120x40" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the shell got %q and %q", in, sizes)
		}
	}
	send(agentops.TTYEnd, nil)
	if typ, _ := r.frame(t); typ != agentops.TTYEnd {
		t.Fatal(typ)
	}
	if code := <-r.done; code != 0 || r.sh.killed == 0 {
		t.Fatal(code, r.sh.killed)
	}
	if got := strings.Join(r.events, ", "); got != "start ops, drop root, first read" {
		t.Fatal(got)
	}
	// The journal holds the start and the end, and nothing that was typed or shown.
	if got := strings.Join(r.logs, "|"); !strings.Contains(got, "was opened") || !strings.Contains(got, "ended") || strings.Contains(got, "output") {
		t.Fatal(got)
	}
}

func TestHostShellSessionEndsWithTheShellOrTheConnection(t *testing.T) {
	old, oldPeer := shellDrain, shellPeerWait
	shellDrain, shellPeerWait = 50*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { shellDrain, shellPeerWait = old, oldPeer })
	start := func() (*sessionRun, *shellHost) {
		h := newShellHost(t)
		h.file(hostShellConf, "user=ops\nallow_root=no\n", 0o644)
		r := startSession(t, h, 998, nil)
		r.frame(t)
		return r, h
	}
	wait := func(r *sessionRun) {
		t.Helper()
		select {
		case <-r.done:
		case <-time.After(startWait):
			t.Fatal("the session did not end")
		}
		if r.sh.killed == 0 {
			t.Fatal("the shell's group was not ended")
		}
	}
	// The shell exits while a program it left behind holds the terminal open.
	r, _ := start()
	close(r.sh.exited)
	if typ, _ := r.frame(t); typ != agentops.TTYEnd {
		t.Fatal(typ)
	}
	wait(r)
	// The connection is gone.
	r, _ = start()
	r.panel.Close()
	wait(r)
	// A program that does not read its input does not keep "end" from being heard.
	r, _ = start()
	r.sh.hang = true
	big := make([]byte, agentops.TTYMaxPayload)
	go func() { // the notice that input was dropped, then the end frame
		for {
			if _, _, err := agentops.ReadTTYFrame(r.panel, make([]byte, agentops.TTYMaxPayload)); err != nil {
				return
			}
		}
	}()
	for range 20 {
		if err := agentops.WriteTTYFrame(r.panel, agentops.TTYData, big); err != nil {
			t.Fatal(err)
		}
	}
	if err := agentops.WriteTTYFrame(r.panel, agentops.TTYEnd, nil); err != nil {
		t.Fatal(err)
	}
	wait(r)
}

// A real pseudo-terminal and a real shell, as the user the test runs as.
func TestHostShellStartsARealLoginShell(t *testing.T) {
	home := t.TempDir()
	a := shellAccount{Name: "me", Home: home, Shell: "/bin/sh", UID: os.Getuid(), GID: os.Getgid(), Groups: []int{os.Getgid()}}
	t.Setenv("SD_TEST_LEAK", "leaked")
	sh, err := startShell(a, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { sh.Kill(); sh.Close() }()
	if err := sh.Resize(123, 45); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(sh, "stty size; echo \"[$HOME|$USER|$TERM|$SD_TEST_LEAK|$0]\"; tty; umask; exit\n"); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	read := make(chan struct{})
	go func() {
		defer close(read)
		_, _ = io.Copy(&out, sh)
	}()
	select {
	case <-sh.Exited():
	case <-time.After(startWait):
		t.Fatal("the shell did not exit")
	}
	select {
	case <-read:
	case <-time.After(time.Second):
		sh.Close()
		<-read
	}
	for _, want := range []string{"45 123", "[" + home + "|me|xterm-256color||-sh]", "/dev/pts/", "0022"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in %q", want, out.String())
		}
	}
}

func TestHostShellUninstallEndsTheShellAndRemovesTheUnits(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	sh := &shellHost{fakeHost: h}
	sh.file(hostShellConf, "user=ops\nallow_root=no\n", 0o644)
	for abs, text := range hostShellUnits() {
		sh.file(abs, text, 0o644)
	}
	code, out := h.uninstall(uninstallOpts{Yes: true})
	if code != 0 || !strings.Contains(out, "the shell on the server") {
		t.Fatal(code, out)
	}
	for _, p := range []string{hostShellConf, hostShellSocketUnit, hostShellServiceUnit} {
		if k, _, _ := lstatKind(h.p(p)); k != "" {
			t.Fatal(p, "is left")
		}
	}
	// The shells are stopped before the wrapper they run through is removed.
	stop := slices.Index(h.log, "systemctl stop "+hostShellInstances)
	wrapper := slices.IndexFunc(h.log, func(l string) bool { return strings.Contains(l, "step wrapper") })
	if stop < 0 || wrapper >= 0 && wrapper < stop || !slices.Contains(h.calls, "systemctl disable --now "+hostShellSocketName) {
		t.Fatal(h.log)
	}
}
