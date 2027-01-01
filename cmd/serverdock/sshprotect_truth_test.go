package main

import (
	"os"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// "Off" is said from sshd alone: an account that ServerDock does not count as a way to root
// (in the group docker, from a directory service) may have a password all the same.
func TestSSHAcceptsPasswords(t *testing.T) {
	for _, c := range []struct {
		password bool
		kbd      string
		pam      bool
		methods  []string
		want     string
	}{
		{false, "no", true, nil, hostjob.PasswordOff},
		{true, "no", true, nil, hostjob.PasswordOn},
		{false, "yes", true, nil, hostjob.PasswordOn},
		{false, "yes", false, nil, hostjob.PasswordUnknown},
		{false, "", true, nil, hostjob.PasswordUnknown},
		{true, "yes", true, []string{"publickey"}, hostjob.PasswordOff},
		{true, "no", true, []string{"publickey,password"}, hostjob.PasswordOn},
		{true, "no", true, []string{"publickey", "password"}, hostjob.PasswordOn},
		{false, "yes", true, []string{"publickey,keyboard-interactive:pam"}, hostjob.PasswordOn},
	} {
		s := sshState{conf: hostjob.SSHDConfig{OK: true, PasswordAuth: c.password, KbdInteractive: c.kbd, UsePAM: c.pam, AuthMethods: c.methods}}
		if got := acceptsPasswords(s); got != c.want {
			t.Errorf("%+v: %s", c, got)
		}
		s.unsure = []string{hostjob.UnsureMatch}
		if got := acceptsPasswords(s); got != hostjob.PasswordUnknown {
			t.Errorf("%+v, unsure: %s", c, got)
		}
	}
	r := newSSHRig(t)
	// The only password is of an account that may not use sudo.
	d, _ := r.list()
	if d.SSH.AcceptsPasswords != hostjob.PasswordOn {
		t.Errorf("accepts %q", d.SSH.AcceptsPasswords)
	}
}

// sshd reads "-Df file" as -D -f.
func TestSSHGroupedOptions(t *testing.T) {
	for command, want := range map[string]bool{
		"/usr/sbin/sshd -D": false, "/usr/sbin/sshd -D $SSHD_OPTS": false, "/usr/sbin/sshd -Df /etc/ssh/other.conf": true,
		"/usr/sbin/sshd -f/etc/ssh/other.conf": true, "/usr/sbin/sshd -De -oPasswordAuthentication=yes": true,
		"/usr/sbin/sshd -Do PermitRootLogin=yes": true, "/usr/sbin/sshd -p 22 -D": false, "/usr/sbin/sshd -E/var/log/of.log": false,
		"/usr/sbin/sshd -h /etc/ssh/of_key": false, "/usr/sbin/sshd --foreground": false,
	} {
		if got := setsOptions(command); got != want {
			t.Errorf("%q: %v", command, got)
		}
	}
}

// process puts one process into the fake /proc: its name, parent and the sockets it holds.
func (r *sshRig) process(pid, parent, name string, inodes ...string) {
	r.t.Helper()
	r.shell.file("/proc/"+pid+"/comm", name+"\n", 0o644)
	r.shell.file("/proc/"+pid+"/stat", pid+" ("+name+") S "+parent+" 1 1\n", 0o644)
	if err := os.MkdirAll(r.p("/proc/"+pid+"/fd"), 0o755); err != nil {
		r.t.Fatal(err)
	}
	for i, in := range inodes {
		if err := os.Symlink("socket:["+in+"]", r.p("/proc/"+pid+"/fd/"+string(rune('3'+i)))); err != nil {
			r.t.Fatal(err)
		}
	}
}

// A second sshd is not changed by ServerDock, so nothing is said to be off while one listens.
// What an open session forwards, and an sshd inside a container, are not one.
func TestSSHAnotherServer(t *testing.T) {
	const head = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	row := func(port, inode string) string {
		return "   0: 00000000:" + port + " 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 " + inode + " 1\n"
	}
	for name, c := range map[string]struct {
		set  func(r *sshRig)
		want bool
	}{
		"only SSH's own": {func(r *sshRig) {}, false},
		"a second daemon": {func(r *sshRig) {
			r.process("900", "1", "sshd", "902")
		}, true},
		"a forwarding session": {func(r *sshRig) {
			r.process("500", "1", "sshd", "901")
			r.process("900", "500", "sshd", "902")
		}, false},
		"in a container": {func(r *sshRig) {
			r.process("900", "1", "sshd", "77777")
		}, false},
	} {
		r := newSSHRig(t)
		r.shell.file("/proc/net/tcp", head+row("0016", "901")+row("08AE", "902"), 0o644)
		c.set(r)
		d, _ := r.list()
		if d.SSH.OtherServer != c.want {
			t.Errorf("%s: %v", name, d.SSH.OtherServer)
		}
		if c.want && d.SSH.AcceptsPasswords != hostjob.PasswordUnknown {
			t.Errorf("%s: accepts %q", name, d.SSH.AcceptsPasswords)
		}
	}
}

// With ssh.socket the service is restarted: open sessions stay only with KillMode=process.
func TestSSHKillModeInSocketMode(t *testing.T) {
	r := newSSHRig(t)
	r.killMode = "control-group"
	if got := r.set("off", "own"); got != hostjob.ReasonSSHUnsure {
		t.Errorf("set: %q", got)
	}
	d, _ := r.list()
	if d.Protection.Refusals.PasswordOff == "" {
		t.Error("the page would offer it")
	}
}

// The dialog lists what passed the check, not every account with a key.
func TestSSHProtectionListsWhoPassed(t *testing.T) {
	r := newSSHRig(t)
	line, _ := accessKey(2)
	if err := os.MkdirAll(r.p("/home/plain/.ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	// An account without sudo has a key: it is no way to root.
	r.shell.file("/home/plain/.ssh/authorized_keys", line+"\n", 0o600)
	d, _ := r.list()
	for name, list := range map[string][]hostjob.SSHProver{"password_off": d.Protection.Provers.PasswordOff,
		"root_keys": d.Protection.Provers.RootKeys, "root_off": d.Protection.Provers.RootOff} {
		if len(list) != 1 || list[0].Account != "me" || len(list[0].Fingerprints) != 1 {
			t.Errorf("%s: %+v", name, list)
		}
	}
}
