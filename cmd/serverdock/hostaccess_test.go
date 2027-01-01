//go:build linux

package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

func accessKey(seed byte) (line, fp string) {
	s := make([]byte, ed25519.SeedSize)
	s[0] = seed
	pub, err := ssh.NewPublicKey(ed25519.NewKeyFromSeed(s).Public())
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))), ssh.FingerprintSHA256(pub)
}

var sshdLines = []string{"pubkeyauthentication yes", "passwordauthentication no", "permitrootlogin prohibit-password",
	"authorizedkeysfile .ssh/authorized_keys .ssh/authorized_keys2", "authorizedkeyscommand none", "kbdinteractiveauthentication no", "strictmodes yes", "authenticationmethods any"}

const myKeys = "/home/me/.ssh/authorized_keys"

// accessRig is a job rig with accounts, sshd's answers and a systemd that holds sockets.
type accessRig struct {
	*jobRig
	shell *shellHost
	// before runs in the key child just before the file is replaced.
	before func()
	chowns []string
}

func newAccessRig(t *testing.T) *accessRig {
	t.Helper()
	h := newShellHost(t)
	h.users[serviceUser] = userInfo{UID: jobSvcUID, GID: os.Getegid()}
	h.users[checks.JournalUser] = userInfo{UID: jobReadUID, GID: 190}
	j := &jobRig{fakeHost: h.fakeHost, prog: &fakeProg{out: map[string][]string{}, exit: map[string]int{}}, peer: jobSvcUID}
	r := &accessRig{jobRig: j, shell: h}
	j.env = &hostJobEnv{Install: h.env, Prog: j.prog, PeerUID: func() (int, error) { return j.peer, nil },
		Geteuid: os.Geteuid, Getegid: os.Getegid, Pause: func(context.Context, time.Duration) {},
		AsUser: func(_ context.Context, task keysTask) (keysAnswer, error) {
			b, err := json.Marshal(doKeys(task, r.before))
			if err != nil {
				return keysAnswer{}, err
			}
			return decodeKeysAnswer(b)
		},
		Chown: func(f *os.File, uid, gid int) error {
			r.chowns = append(r.chowns, fmt.Sprintf("%s %d", f.Name(), uid))
			return nil
		}}
	// t.TempDir is made with 0777 less the umask: with 0002, root's walk rightly refuses a
	// folder that its group may write.
	if err := os.Chmod(h.root, 0o755); err != nil {
		t.Fatal(err)
	}
	me := func(name, home string) string {
		return fmt.Sprintf("%s:x:%d:%d::%s:/bin/bash", name, os.Geteuid(), os.Getegid(), home)
	}
	h.file("/etc/passwd", "root:x:0:0::/root:/bin/bash\n"+me("me", "/home/me")+"\n"+me("plain", "/home/plain")+"\n", 0o644)
	h.file("/etc/shadow", "root:*:20000:0:99999:7:::\nme:$y$j9T$x:20000:0:99999:7:::\nplain:$y$j9T$x:20000:0:99999:7:::\n", 0o600)
	h.file("/proc/sys/kernel/random/boot_id", rigBoot+"\n", 0o644)
	h.file("/etc/ssh/sshd_config", "# nothing\n", 0o644)
	h.sudo["me"] = passwordAnswer
	j.prog.out["sshd -T"] = sshdLines
	j.prog.out["docker info --format {{.DockerRootDir}}"] = []string{"/var/lib/docker"}
	j.prog.out["systemctl is-active -- serverdock.service"] = []string{"active"}
	for _, d := range []string{"/home/me", "/home/plain", "/srv", "/mnt"} {
		if err := os.MkdirAll(r.p(d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func (r *accessRig) add(account, key string) string {
	return r.job(hostjob.JobKeyAdd, map[string]string{"account": account, "key": key})
}

func (r *accessRig) remove(account, fp string) string {
	return r.job(hostjob.JobKeyRemove, map[string]string{"account": account, "fingerprint": fp})
}

func (r *accessRig) mode(abs string) os.FileMode {
	r.t.Helper()
	st, err := os.Lstat(r.p(abs))
	if err != nil {
		r.t.Fatal(err)
	}
	return st.Mode()
}

func (r *accessRig) list() (hostjob.SSHData, hostjob.Result) {
	r.t.Helper()
	_, res, err := r.run(`{"id":"0123456789abcdef0123456789abcdef","job":"sshkeys.list"}`)
	if err != nil {
		r.t.Fatal(err)
	}
	var d hostjob.SSHData
	if res.Data != nil {
		if err := json.Unmarshal(res.Data, &d); err != nil {
			r.t.Fatal(err)
		}
	}
	return d, res
}

// Every job and read of the table has its implementation, and no other has one.
func TestEveryJobAndReadIsImplemented(t *testing.T) {
	sorted := func(s []string) []string { s = slices.Clone(s); slices.Sort(s); return s }
	if got, want := slices.Sorted(maps.Keys(jobRuns)), sorted(hostjob.Jobs()); !slices.Equal(got, want) {
		t.Errorf("jobs %v, table %v", got, want)
	}
	if got, want := slices.Sorted(maps.Keys(rootReads)), sorted(hostjob.RootReads()); !slices.Equal(got, want) {
		t.Errorf("reads of root %v, table %v", got, want)
	}
	for _, name := range hostjob.Reads() {
		if name != "ping" && hostReads[name] == nil {
			t.Errorf("no read %s", name)
		}
	}
}

func TestSSHKeyAddAndRemove(t *testing.T) {
	r := newAccessRig(t)
	one, oneFP := accessKey(1)
	two, twoFP := accessKey(2)
	if got := r.add("me", one+" laptop-of-me"); got != "" {
		t.Fatal(got, r.out.String())
	}
	if r.read(myKeys) != one+" laptop-of-me\n" || r.mode(myKeys) != 0o600 || r.mode("/home/me/.ssh").Perm() != 0o700 {
		t.Errorf("%q %v %v", r.read(myKeys), r.mode(myKeys), r.mode("/home/me/.ssh"))
	}
	if strings.Contains(r.out.String(), "laptop-of-me") || strings.Contains(r.out.String(), strings.Fields(one)[1]) || !strings.Contains(r.out.String(), oneFP) {
		t.Errorf("the journal: %s", r.out.String())
	}
	// Again: nothing changes.
	if got := r.add("me", one+" another name"); got != "" || r.read(myKeys) != one+" laptop-of-me\n" {
		t.Errorf("%q %q", got, r.read(myKeys))
	}
	// What the person wrote stays byte for byte, with the mode, also without a last line break.
	mine := "# my own\r\n\n  " + one + " laptop-of-me  \nnot a key at all\nfrom=\"10.0.0.1\" " + twoLine(3) + "\n#end"
	r.shell.file(myKeys, mine, 0o644)
	if got := r.add("me", two+" ci"); got != "" {
		t.Fatal(got)
	}
	if r.read(myKeys) != mine+"\n"+two+" ci\n" || r.mode(myKeys) != 0o644 {
		t.Errorf("%q %v", r.read(myKeys), r.mode(myKeys))
	}
	data, _ := r.list()
	i := slices.IndexFunc(data.Accounts, func(a hostjob.SSHAccount) bool { return a.Name == "me" })
	if i < 0 || !data.SSH.Changeable || data.SSH.PasswordLogin != hostjob.PasswordOff {
		t.Fatalf("%+v", data)
	}
	if a := data.Accounts[i]; !a.Sudo || len(a.Keys) != 3 || a.OtherLines != 1 || !a.Keys[1].Restricted || !a.Keys[2].Removable || a.Keys[2].Name != "ci" {
		t.Errorf("%+v", a)
	}
	if r.record() == nil || r.record().Jobs[len(r.record().Jobs)-1].Job != hostjob.JobKeyAdd {
		t.Errorf("the read of keys left a record: %+v", r.record())
	}
	if got := r.remove("me", twoFP); got != "" {
		t.Fatal(got)
	}
	if r.read(myKeys) != mine+"\n" {
		t.Errorf("%q", r.read(myKeys))
	}
	if got := r.remove("me", twoFP); got != hostjob.ReasonNoKey {
		t.Errorf("twice: %q", got)
	}
	if r.has("/home/me/.ssh/" + keysTemp) {
		t.Error("a temporary file is left")
	}
}

func twoLine(seed byte) string { l, _ := accessKey(seed); return l }

func TestSSHLastWayIn(t *testing.T) {
	one, oneFP := accessKey(1)
	two, twoFP := accessKey(2)
	both := one + "\n" + two + "\n"
	for name, c := range map[string]struct {
		set    func(r *accessRig)
		remove string
		want   string
	}{
		"one of two": {func(*accessRig) {}, oneFP, ""},
		"the last":   {func(r *accessRig) { r.shell.file(myKeys, one+"\n", 0o600) }, oneFP, hostjob.ReasonLastKey},
		"the other has options": {func(r *accessRig) { r.shell.file(myKeys, one+"\nrestrict "+two+"\n", 0o600) }, oneFP,
			hostjob.ReasonLastKey},
		"the other is of an account without sudo": {func(r *accessRig) {
			r.shell.file(myKeys, one+"\n", 0o600)
			r.shell.file("/home/plain/.ssh/authorized_keys", two+"\n", 0o600)
		}, oneFP, hostjob.ReasonLastKey},
		"the other is of another admin": {func(r *accessRig) {
			r.shell.file(myKeys, one+"\n", 0o600)
			r.shell.file("/home/plain/.ssh/authorized_keys", two+"\n", 0o600)
			r.shell.sudo["plain"] = passwordAnswer
		}, oneFP, ""},
		"the other is ignored for its mode": {func(r *accessRig) {
			r.shell.file(myKeys, one+"\n", 0o600)
			r.shell.file("/home/plain/.ssh/authorized_keys", two+"\n", 0o666)
			r.shell.sudo["plain"] = passwordAnswer
		}, oneFP, hostjob.ReasonLastKey},
		"passwords are on": {func(r *accessRig) {
			r.shell.file(myKeys, one+"\n", 0o600)
			r.prog.out["sshd -T"] = append(slices.Clone(sshdLines[2:]), "pubkeyauthentication yes", "passwordauthentication yes")
		}, oneFP, ""},
		"passwords are on but nobody has one": {func(r *accessRig) {
			r.shell.file(myKeys, one+"\n", 0o600)
			r.shell.file("/etc/shadow", "me:*:20000:0:99999:7:::\n", 0o600)
			r.shell.sudo["me"] = "User me may run the following commands on h:\n    (ALL) NOPASSWD: ALL\n"
			r.prog.out["sshd -T"] = append(slices.Clone(sshdLines[2:]), "pubkeyauthentication yes", "passwordauthentication yes")
		}, oneFP, hostjob.ReasonLastKey},
		"a Match block": {func(r *accessRig) {
			r.shell.file("/etc/ssh/sshd_config", "Include conf.d/*.conf\n", 0o644)
			r.shell.file("/etc/ssh/conf.d/a.conf", "Match User me\n  PasswordAuthentication yes\n", 0o644)
		}, oneFP, hostjob.ReasonUnsureKey},
		"arguments of the daemon": {func(r *accessRig) {
			r.shell.file("/etc/default/ssh", "SSHD_OPTS=\"-o AuthorizedKeysFile=/x\"\n", 0o644)
		}, twoFP, hostjob.ReasonUnsureKey},
		"the same key twice": {func(r *accessRig) { r.shell.file(myKeys, one+"\n"+two+"\n"+one+" again\n", 0o600) }, oneFP, hostjob.ReasonKeyTwice},
		"a key of the second file": {func(r *accessRig) {
			r.shell.file("/home/me/.ssh/authorized_keys2", twoLine(3)+"\n", 0o600)
		}, func() string { _, fp := accessKey(3); return fp }(), hostjob.ReasonKeyFixed},
		"a command names the keys": {func(r *accessRig) {
			r.prog.out["sshd -T"] = append(slices.Clone(sshdLines[:4]), "authorizedkeyscommand /usr/bin/keys %u")
		}, oneFP, hostjob.ReasonKeysElsewhere},
		"keys elsewhere": {func(r *accessRig) {
			r.prog.out["sshd -T"] = append(slices.Clone(sshdLines), "authorizedkeysfile /etc/ssh/keys/%u")
		}, oneFP, hostjob.ReasonKeysElsewhere},
		"sshd does not answer": {func(r *accessRig) { r.prog.exit["sshd -T"] = 1 }, oneFP, hostjob.ReasonSSHUnknown},
	} {
		r := newAccessRig(t)
		r.shell.file(myKeys, both, 0o600)
		if err := os.Chmod(r.p("/home/me/.ssh"), 0o700); err != nil {
			t.Fatal(err)
		}
		c.set(r)
		for _, d := range []string{"/home/plain/.ssh"} {
			_ = os.Chmod(r.p(d), 0o700)
		}
		before := r.read(myKeys)
		got := r.remove("me", c.remove)
		if got != c.want || c.want != "" && r.read(myKeys) != before {
			t.Errorf("%s: %q, want %q; %q", name, got, c.want, r.read(myKeys))
		}
	}
}

func TestSSHAddRefusals(t *testing.T) {
	one, _ := accessKey(1)
	for name, c := range map[string]struct {
		account string
		set     func(r *accessRig)
		want    string
	}{
		"no such account": {"nobody", func(*accessRig) {}, hostjob.ReasonAccount},
		"ServerDock's":    {serviceUser, func(*accessRig) {}, hostjob.ReasonAccount},
		"root that sshd does not let in": {"root", func(r *accessRig) {
			r.prog.out["sshd -T"] = append(slices.Clone(sshdLines), "permitrootlogin no")
		}, hostjob.ReasonAccount},
		"keys are off": {"me", func(r *accessRig) {
			r.prog.out["sshd -T"] = append(slices.Clone(sshdLines), "pubkeyauthentication no")
		}, hostjob.ReasonPubkeyOff},
		"a home others write":     {"me", func(r *accessRig) { _ = os.Chmod(r.p("/home/me"), 0o775) }, hostjob.ReasonKeyModes},
		"a file others write":     {"me", func(r *accessRig) { r.shell.file(myKeys, "", 0o620) }, hostjob.ReasonKeyModes},
		"only with options there": {"me", func(r *accessRig) { r.shell.file(myKeys, "restrict "+one+"\n", 0o600) }, hostjob.ReasonKeyThere},
		"a file with a zero byte": {"me", func(r *accessRig) { r.shell.file(myKeys, "a\x00\n", 0o600) }, hostjob.ReasonKeyFile},
		"a file too large": {"me", func(r *accessRig) {
			r.shell.file(myKeys, strings.Repeat("#", hostjob.MaxKeyFile+1), 0o600)
		}, hostjob.ReasonKeyFile},
		"no home": {"me", func(r *accessRig) { _ = os.Remove(r.p("/home/me")) }, hostjob.ReasonKeyFile},
	} {
		r := newAccessRig(t)
		c.set(r)
		before := r.read(myKeys)
		if got := r.add(c.account, one); got != c.want || r.read(myKeys) != before {
			t.Errorf("%s: %q, want %q\n%s", name, got, c.want, r.out.String())
		}
	}
}

// A name in a home directory is never followed, also when it is exchanged during the write.
func TestSSHKeysFollowNoLink(t *testing.T) {
	one, oneFP := accessKey(1)
	secret := "root:$y$secret\n"
	link := func(r *accessRig, target, at string) {
		t.Helper()
		_ = os.RemoveAll(r.p(at))
		if err := os.Symlink(target, r.p(at)); err != nil {
			t.Fatal(err)
		}
	}
	untouched := func(r *accessRig, what string) {
		t.Helper()
		if r.read("/etc/secret") != secret {
			t.Errorf("%s: the file of root changed: %q", what, r.read("/etc/secret"))
		}
		if r.has("/etc/authorized_keys") || r.has("/home/me/.ssh/"+keysTemp) {
			t.Errorf("%s: something was left", what)
		}
	}
	setup := func() *accessRig {
		r := newAccessRig(t)
		r.shell.file("/etc/secret", secret, 0o600)
		if err := os.MkdirAll(r.p("/home/me/.ssh"), 0o700); err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := setup()
	link(r, r.p("/etc"), "/home/me/.ssh")
	if got := r.add("me", one); got != hostjob.ReasonKeyFile {
		t.Errorf("a linked .ssh: %q", got)
	}
	untouched(r, "a linked .ssh")

	r = setup()
	link(r, r.p("/etc/secret"), myKeys)
	if got := r.add("me", one); got != hostjob.ReasonKeyFile {
		t.Errorf("a linked file: %q", got)
	}
	data, res := r.list()
	if strings.Contains(string(res.Data), "secret") || !slices.ContainsFunc(data.Accounts, func(a hostjob.SSHAccount) bool { return a.Problem == hostjob.ProblemUnreadable }) {
		t.Errorf("%s", res.Data)
	}
	untouched(r, "a linked file")

	r = setup()
	if err := syscall.Mkfifo(r.p(myKeys), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := r.add("me", one); got != hostjob.ReasonKeyFile {
		t.Errorf("a FIFO: %q", got)
	}

	mine := "# mine\n"
	for name, exchange := range map[string]func(r *accessRig){
		"a link in its place": func(r *accessRig) { link(r, r.p("/etc/secret"), myKeys) },
		"the person wrote it": func(r *accessRig) { r.shell.file(myKeys, mine+"# more\n", 0o600) },
		"the temporary file is a link": func(r *accessRig) {
			r.shell.file(myKeys, mine+"x\n", 0o600)
			link(r, r.p("/etc/secret"), "/home/me/.ssh/"+keysTemp)
		},
	} {
		r = setup()
		r.shell.file(myKeys, mine, 0o600)
		r.before = func() { exchange(r) }
		if got := r.add("me", one); got != hostjob.ReasonKeyFile {
			t.Errorf("%s: %q", name, got)
		}
		if strings.Contains(r.read(myKeys), one) {
			t.Errorf("%s: written after all", name)
		}
		untouched(r, name)
	}

	// The directory is exchanged while the file is written: the write stays in the one that
	// was opened.
	r = setup()
	r.before = func() {
		if err := os.Rename(r.p("/home/me/.ssh"), r.p("/home/me/old")); err != nil {
			t.Fatal(err)
		}
		link(r, r.p("/etc"), "/home/me/.ssh")
	}
	if got := r.add("me", one); got != hostjob.ReasonNotAsAsked {
		t.Errorf("an exchanged directory: %q", got)
	}
	untouched(r, "an exchanged directory")

	// A temporary file that a killed job left, even a link, does not stop the next change.
	r = setup()
	link(r, r.p("/etc/secret"), "/home/me/.ssh/"+keysTemp)
	if got := r.add("me", one); got != "" || !strings.Contains(r.read(myKeys), one) {
		t.Errorf("after a killed job: %q", got)
	}
	untouched(r, "after a killed job")

	// Root's home is walked from / through root's directories only.
	r = setup()
	link(r, r.p("/home/me"), "/root")
	if got := r.add("root", one); got != hostjob.ReasonKeyFile {
		t.Errorf("a linked home of root: %q", got)
	}
	if got := r.remove("root", oneFP); got == "" {
		t.Error("removed through a link")
	}
}

func TestDecodeKeysAnswer(t *testing.T) {
	_, fp := accessKey(1)
	if _, err := decodeKeysAnswer([]byte(`{"files":[{"name":".ssh/authorized_keys","keys":[{"Fingerprint":"` + fp + `"}]}]}`)); err != nil {
		t.Error(err)
	}
	for _, s := range []string{``, `x`, `{"reason":"rm -rf"}`, `{"files":[{"name":"/etc/shadow"}]}`, `{"other":1}`,
		`{"files":[{"name":".ssh/authorized_keys","keys":[{"Fingerprint":"x"}]}]}`} {
		if _, err := decodeKeysAnswer([]byte(s)); err == nil {
			t.Errorf("%q was believed", s)
		}
	}
}

func TestSSHKeyListRefusals(t *testing.T) {
	r := newAccessRig(t)
	r.shell.file(checks.HostJobsOffMarker, "off\n", 0o644)
	if _, res := r.list(); res.State != hostjob.StateRefused || res.Reason != hostjob.ReasonConsoleOff || r.ran("sshd") {
		t.Errorf("%+v", res)
	}
	// Another user gets no answer at all, and sshd is not asked.
	r = newAccessRig(t)
	r.peer = 1
	if _, _, err := r.run(`{"id":"0123456789abcdef0123456789abcdef","job":"sshkeys.list"}`); err == nil || r.ran("sshd") {
		t.Errorf("another user: %v", r.prog.joined())
	}
}

const (
	socketOn = "systemctl enable --now " + hostShellSocketName
)

func (r *accessRig) terminal(state, account, allow string) string {
	v := map[string]string{"state": state}
	if account != "" {
		v["account"], v["allow_root"] = account, allow
	}
	return r.job(hostjob.JobTerminalSet, v)
}

func (r *accessRig) shellIs(account string) bool {
	c, err := r.shell.env.readHostShellConfig()
	return err == nil && c.User == account && r.shell.socket
}

func TestTerminalJob(t *testing.T) {
	r := newAccessRig(t)
	if got := r.terminal("on", "plain", "no"); got != "" {
		t.Fatal(got, r.out.String())
	}
	enable := slices.Index(r.shell.calls, socketOn)
	if !r.shellIs("plain") || enable < 1 || !slices.Contains(r.shell.calls[:enable], "systemctl reset-failed "+hostShellSocketName) {
		t.Errorf("%v", r.shell.calls)
	}
	// An account that is root in practice needs to be said so.
	if got := r.terminal("on", "me", "no"); got != "" {
		t.Errorf("sudo with a password is not root without it: %q", got)
	}
	r.shell.sudo["me"] = "User me may run the following commands on h:\n    (ALL) NOPASSWD: ALL\n"
	if got := r.terminal("on", "me", "no"); got != hostjob.ReasonNeedsRoot {
		t.Errorf("%q", got)
	}
	if got := r.terminal("on", "root", "no"); got != hostjob.ReasonNeedsRoot {
		t.Errorf("root: %q", got)
	}
	if got := r.terminal("on", serviceUser, "yes"); got != hostjob.ReasonAccount {
		t.Errorf("ServerDock's account: %q", got)
	}
	if got := r.terminal("on", "me", "yes"); got != "" || !r.shellIs("me") {
		t.Errorf("%q", got)
	}
	// Off: the dashboard's own marker, and it can be turned on again.
	if got := r.terminal("off", "", ""); got != "" || r.shell.socket || r.has(hostShellConf) || r.has(hostShellSocketUnit) {
		t.Errorf("%q %v", got, r.shell.socket)
	}
	if !strings.HasPrefix(r.read(checks.HostShellOffMarker), checks.HostShellPanelOff+"\n") || r.shell.env.shellOffAtConsole() {
		t.Errorf("marker %q", r.read(checks.HostShellOffMarker))
	}
	if got := r.terminal("on", "plain", "no"); got != "" || r.has(checks.HostShellOffMarker) {
		t.Errorf("after the dashboard's off: %q", got)
	}
	// The console's marker wins: nothing is turned on, and off does not overwrite it.
	console := "# Written by the console.\n"
	r.shell.file(checks.HostShellOffMarker, console, 0o644)
	r.shell.calls = nil
	if got := r.terminal("on", "me", "yes"); got != hostjob.ReasonShellConsole || slices.Contains(r.shell.calls, socketOn) {
		t.Errorf("%q %v", got, r.shell.calls)
	}
	if got := r.terminal("off", "", ""); got != "" || r.read(checks.HostShellOffMarker) != console {
		t.Errorf("%q %q", got, r.read(checks.HostShellOffMarker))
	}
}

func TestTerminalJobFailures(t *testing.T) {
	// Turning on fails: it is off, as before, and the marker of the dashboard stays.
	r := newAccessRig(t)
	r.shell.file(checks.HostShellOffMarker, hostShellPanelText, 0o644)
	r.shell.failCalls = []string{socketOn}
	if got := r.terminal("on", "plain", "no"); got == "" || r.has(hostShellConf) || r.has(hostShellSocketUnit) || !r.has(checks.HostShellOffMarker) {
		t.Errorf("%q", got)
	}
	// Changing the account fails: the earlier account's terminal comes back.
	r = newAccessRig(t)
	if got := r.terminal("on", "plain", "no"); got != "" {
		t.Fatal(got)
	}
	fail := true
	r.shell.onCall = func(line string) {
		if line == socketOn {
			if fail {
				r.shell.failCalls = []string{socketOn}
				fail = false
			} else {
				r.shell.failCalls = nil
			}
		}
	}
	if got := r.terminal("on", "me", "no"); got == "" || !r.shellIs("plain") {
		t.Errorf("%q %s", got, r.read(hostShellConf))
	}
	// A shell that does not end: not reported as off.
	r = newAccessRig(t)
	if got := r.terminal("on", "plain", "no"); got != "" {
		t.Fatal(got)
	}
	r.shell.live, r.shell.stuck = []string{"serverdock-host-shell@0.service"}, true
	if got := r.terminal("off", "", ""); got != hostjob.ReasonShellLeft || r.has(hostShellConf) {
		t.Errorf("%q", got)
	}
	// Units of somebody else.
	r = newAccessRig(t)
	r.shell.file(hostShellSocketUnit, "[Socket]\n", 0o644)
	if got := r.terminal("on", "plain", "no"); got != hostjob.ReasonForeignFile || r.read(hostShellSocketUnit) != "[Socket]\n" {
		t.Errorf("%q", got)
	}
}

func (r *accessRig) allow(p string) string {
	return r.job(hostjob.JobFolderAdd, map[string]string{"path": p})
}

func (r *accessRig) drop(p string) string {
	return r.job(hostjob.JobFolderDrop, map[string]string{"path": p})
}

const restartServerDockCall = "systemctl restart -- serverdock.service"

func TestFolderJobs(t *testing.T) {
	r := newAccessRig(t)
	if got := r.allow("/srv/backups"); got != "" {
		t.Fatal(got, r.out.String())
	}
	want := foldersDropIn([]string{"/srv/backups"})
	if r.read(checks.HostFoldersDropIn) != want || !strings.HasPrefix(want, unitHeader+"\n") || !strings.Contains(want, "\nReadWritePaths=-/srv/backups\n") {
		t.Errorf("%q", r.read(checks.HostFoldersDropIn))
	}
	if r.read(checks.HostFoldersPath) != foldersHeader+"/srv/backups\n" || r.mode("/srv/backups").Perm() != 0o700 ||
		!slices.Equal(r.chowns, []string{fmt.Sprintf("backups %d", jobSvcUID)}) {
		t.Errorf("%q %v", r.read(checks.HostFoldersPath), r.chowns)
	}
	calls := r.prog.joined()
	i := slices.Index(calls, restartServerDockCall)
	if i < 2 || calls[i-1] != "systemctl reset-failed -- serverdock.service" || !slices.Contains(calls[:i], "systemctl daemon-reload") {
		t.Errorf("%v", calls)
	}
	// A job killed after the list leaves no drop-in: the repeat writes it.
	if err := os.Remove(r.p(checks.HostFoldersDropIn)); err != nil {
		t.Fatal(err)
	}
	if got := r.allow("/srv/backups"); got != "" || r.read(checks.HostFoldersDropIn) != want {
		t.Errorf("repeat: %q", got)
	}
	if got := r.allow("/mnt/disk"); got != "" || r.read(checks.HostFoldersDropIn) != foldersDropIn([]string{"/mnt/disk", "/srv/backups"}) {
		t.Errorf("a second: %q", got)
	}
	if got := r.drop("/mnt/disk"); got != "" || r.read(checks.HostFoldersDropIn) != want || !r.has("/mnt/disk") {
		t.Errorf("remove: %q", got)
	}
	if got := r.drop("/mnt/disk"); got != hostjob.ReasonNoFolder {
		t.Errorf("remove again: %q", got)
	}
	// Uninstall takes ours away and leaves the folder.
	if !r.shell.env.foldersLeft() {
		t.Error("uninstall would not see it")
	}
	if got := r.drop("/srv/backups"); got != "" || r.has(checks.HostFoldersDropIn) || r.has(checks.HostFoldersPath) || !r.has("/srv/backups") {
		t.Errorf("the last: %q", got)
	}
	if r.shell.env.foldersLeft() {
		t.Error("something is left")
	}
	if got := r.allow("/srv/backups"); got != "" {
		t.Fatal(got)
	}
	if err := r.shell.env.removeFolders(context.Background()); err != nil || r.shell.env.foldersLeft() || !r.has("/srv/backups") {
		t.Errorf("uninstall: %v", err)
	}
}

func TestFolderRefusals(t *testing.T) {
	mkdir := func(r *accessRig, p string, mode os.FileMode) {
		if err := os.MkdirAll(r.p(p), 0o755); err != nil {
			r.t.Fatal(err)
		}
		if err := os.Chmod(r.p(p), mode); err != nil {
			r.t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		path string
		set  func(r *accessRig)
		want string
	}{
		"not below a base":      {"/etc/x", func(*accessRig) {}, hostjob.ReasonBadValue},
		"no parent":             {"/srv/a/b", func(*accessRig) {}, hostjob.ReasonFolderPath},
		"a parent others write": {"/srv/open/b", func(r *accessRig) { mkdir(r, "/srv/open", 0o777) }, hostjob.ReasonFolderPath},
		"a linked parent": {"/srv/l/b", func(r *accessRig) {
			mkdir(r, "/elsewhere", 0o755)
			_ = os.Symlink(r.p("/elsewhere"), r.p("/srv/l"))
		}, hostjob.ReasonFolderPath},
		"a link": {"/srv/l", func(r *accessRig) {
			mkdir(r, "/elsewhere", 0o755)
			_ = os.Symlink(r.p("/elsewhere"), r.p("/srv/l"))
		}, hostjob.ReasonFolderPath},
		"a file":             {"/srv/f", func(r *accessRig) { r.shell.file("/srv/f", "x", 0o644) }, hostjob.ReasonFolderPath},
		"with files of root": {"/srv/b", func(r *accessRig) { r.shell.file("/srv/b/x", "x", 0o644) }, hostjob.ReasonFolderFull},
		"in Docker's data": {"/data/docker/x", func(r *accessRig) {
			mkdir(r, "/data/docker", 0o755)
			r.prog.out["docker info --format {{.DockerRootDir}}"] = []string{"/data/docker"}
		}, hostjob.ReasonFolderTaken},
		"holds Docker's data": {"/data/d", func(r *accessRig) {
			mkdir(r, "/data", 0o755)
			r.prog.out["docker info --format {{.DockerRootDir}}"] = []string{"/data/d/docker"}
		}, hostjob.ReasonFolderTaken},
		"Docker does not answer": {"/srv/b", func(r *accessRig) { r.prog.exit["docker info --format {{.DockerRootDir}}"] = 1 }, hostjob.ReasonDockerRoot},
		"a bind root": {"/srv/b/sub", func(r *accessRig) {
			mkdir(r, "/srv/b", 0o755)
			r.shell.file(instServerEnv, "SERVERDOCK_FLAGS=\"--bind-root /srv/b\"\n", 0o644)
		}, hostjob.ReasonFolderTaken},
		"a backup root by another name": {"/srv/b", func(r *accessRig) {
			mkdir(r, "/srv/b", 0o755)
			_ = os.Symlink("b", r.p("/srv/alias"))
			r.shell.file(instServerEnv, "SERVERDOCK_FLAGS=\"--backup-root=/srv/alias\"\n", 0o644)
		}, hostjob.ReasonFolderTaken},
		"in another folder of the list": {"/srv/b/in", func(r *accessRig) {
			mkdir(r, "/srv/b", 0o755)
			r.shell.file(checks.HostFoldersPath, "/srv/b\n", 0o644)
		}, hostjob.ReasonFolderTaken},
		"a list that is not ours": {"/srv/b", func(r *accessRig) { r.shell.file(checks.HostFoldersPath, "/etc\n", 0o644) }, hostjob.ReasonForeignFile},
		"a drop-in that is not ours": {"/srv/b", func(r *accessRig) {
			r.shell.file(checks.HostFoldersDropIn, "[Service]\n", 0o644)
		}, hostjob.ReasonForeignFile},
	} {
		r := newAccessRig(t)
		c.set(r)
		before := r.read(checks.HostFoldersDropIn)
		had := r.has(c.path)
		if got := r.allow(c.path); got != c.want || r.ran(restartServerDockCall) || r.read(checks.HostFoldersDropIn) != before || r.has(c.path) != had {
			t.Errorf("%s: %q, want %q\n%s", name, got, c.want, r.out.String())
		}
	}
}

// failRestarts makes the first n restarts of ServerDock fail.
func (r *accessRig) failRestarts(n int) {
	r.prog.during = func(argv []string) {
		if strings.Join(argv, " ") == restartServerDockCall {
			r.prog.exit[restartServerDockCall] = 0
			if n > 0 {
				r.prog.exit[restartServerDockCall] = 1
				n--
			}
		}
	}
}

// ServerDock does not come back: the old bytes and the folder's absence return, and it is
// started again.
func TestFolderRestartFails(t *testing.T) {
	r := newAccessRig(t)
	// The first folder: nothing was there, and nothing is afterwards.
	r.failRestarts(1)
	if got := r.allow("/srv/first"); got != hostjob.ReasonRestart || r.has(checks.HostFoldersDropIn) || r.has(checks.HostFoldersPath) || r.has("/srv/first") {
		t.Errorf("the first: %q", got)
	}
	r.failRestarts(0)
	if got := r.allow("/srv/one"); got != "" {
		t.Fatal(got)
	}
	drop, list := r.read(checks.HostFoldersDropIn)+"# as it was\n", r.read(checks.HostFoldersPath)
	r.shell.file(checks.HostFoldersDropIn, drop, 0o644)
	same := func(what string) {
		t.Helper()
		if r.read(checks.HostFoldersDropIn) != drop || r.read(checks.HostFoldersPath) != list {
			t.Errorf("%s: %q %q", what, r.read(checks.HostFoldersDropIn), r.read(checks.HostFoldersPath))
		}
	}
	r.failRestarts(1)
	if got := r.allow("/srv/two"); got != hostjob.ReasonRestart || r.has("/srv/two") || r.restartsOfServerDock() != 2 {
		t.Errorf("allow: %q %d", got, r.restartsOfServerDock())
	}
	same("allow")
	r.failRestarts(1)
	if got := r.drop("/srv/one"); got != hostjob.ReasonRestart {
		t.Errorf("remove: %q", got)
	}
	same("remove")
	// It does not start with the earlier settings either: that is what is said.
	r.failRestarts(2)
	if got := r.allow("/srv/three"); got != hostjob.ReasonRestartLeft || !r.has("/srv/three") {
		t.Errorf("left: %q", got)
	}
	same("left")
}

func (r *accessRig) restartsOfServerDock() (n int) {
	for _, c := range r.prog.joined() {
		if c == restartServerDockCall {
			n++
		}
	}
	return n
}

// A job that is killed between the two files leaves a folder that is writable and not
// listed, never one that is listed and not writable.
func TestFolderFilesOrder(t *testing.T) {
	r := newAccessRig(t)
	e := r.shell.env
	// The list cannot be written: a directory is in its place.
	if err := os.MkdirAll(r.p(checks.HostFoldersPath+"/x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := e.writeFolders([]string{"/srv/b"}, true); err == nil || !r.has(checks.HostFoldersDropIn) {
		t.Errorf("allow: %v", err)
	}
	if err := os.Remove(r.p(checks.HostFoldersDropIn)); err != nil {
		t.Fatal(err)
	}
	if err := e.writeFolders([]string{"/srv/b"}, false); err == nil || r.has(checks.HostFoldersDropIn) {
		t.Errorf("remove: %v", err)
	}
}

func TestFolderWithoutDocker(t *testing.T) {
	r := newAccessRig(t)
	r.prog.errs = map[string]error{"docker info --format {{.DockerRootDir}}": checks.ErrNotFound}
	if got := r.allow("/srv/b"); got != hostjob.ReasonDockerRoot || r.has("/srv/b") {
		t.Fatal(got)
	}
	jobs := r.record().Jobs
	if got := jobs[len(jobs)-1].Detail; got != hostjob.DetailNoDocker {
		t.Errorf("detail %q", got)
	}
}

// Two accounts that read one file, by their ids, their home or a link, are one.
func TestSSHSharedKeys(t *testing.T) {
	one, oneFP := accessKey(1)
	passwd := func(r *accessRig, otherUID int, home string) {
		line := func(name string, uid int, home string) string {
			return fmt.Sprintf("%s:x:%d:%d::%s:/bin/bash\n", name, uid, os.Getegid(), home)
		}
		r.shell.file("/etc/passwd", line("me", os.Geteuid(), "/home/me")+line("other", otherUID, home), 0o644)
		r.shell.file("/etc/shadow", "me:$y$j9T$x:20000:0:99999:7:::\nother:$y$j9T$x:20000:0:99999:7:::\n", 0o600)
		r.shell.sudo["other"] = passwordAnswer
	}
	for name, c := range map[string]struct {
		uid  int
		home string
		set  func(r *accessRig)
		want string
	}{
		"the same user id": {os.Geteuid(), "/home/other", func(r *accessRig) {
			r.shell.file("/home/other/.ssh/authorized_keys", one+"\n", 0o600)
		}, hostjob.ReasonLastKey},
		"the same home": {os.Geteuid() + 1, "/home/me", func(*accessRig) {}, hostjob.ReasonLastKey},
		"a linked home": {os.Geteuid() + 1, "/home/other", func(r *accessRig) {
			if err := os.Symlink(r.p("/home/me"), r.p("/home/other")); err != nil {
				r.t.Fatal(err)
			}
		}, hostjob.ReasonLastKey},
		"a file of its own": {os.Geteuid() + 1, "/home/other", func(r *accessRig) {
			// Owned by this user, which is the rig's root: sshd accepts that.
			r.shell.file("/home/other/.ssh/authorized_keys", one+"\n", 0o600)
		}, ""},
	} {
		r := newAccessRig(t)
		passwd(r, c.uid, c.home)
		r.shell.file(myKeys, one+"\n", 0o600)
		c.set(r)
		if got := r.remove("me", oneFP); got != c.want {
			t.Errorf("%s: %q, want %q\n%s", name, got, c.want, r.out.String())
		}
	}
}

// A key of an account that is no way to act as root can go when it has another one. Its last
// one stays: the owner may become root by su.
func TestSSHKeyOfAPlainAccount(t *testing.T) {
	one, oneFP := accessKey(1)
	two, _ := accessKey(2)
	for name, c := range map[string]struct {
		home string
		set  func(r *accessRig)
		want string
	}{
		"nothing unsure": {"/home/plain", func(*accessRig) {}, ""},
		"its only key": {"/home/plain", func(r *accessRig) {
			r.shell.file("/home/plain/.ssh/authorized_keys", one+"\n", 0o600)
		}, hostjob.ReasonLastKey},
		"the other has options": {"/home/plain", func(r *accessRig) {
			r.shell.file("/home/plain/.ssh/authorized_keys", one+"\ncommand=\"true\" "+two+"\n", 0o600)
		}, hostjob.ReasonLastKey},
		"a Match block": {"/home/plain", func(r *accessRig) {
			r.shell.file("/etc/ssh/sshd_config", "Match all\n", 0o644)
		}, hostjob.ReasonUnsureKey},
		"sudo cannot be asked": {"/home/plain", func(r *accessRig) { r.shell.sudo["plain"] = "" }, hostjob.ReasonLastKey},
		"an admin reads the same file": {"/home/me", func(r *accessRig) {
			r.shell.file("/home/me/.ssh/authorized_keys", one+"\n", 0o600)
		}, hostjob.ReasonLastKey},
	} {
		r := newAccessRig(t)
		r.shell.file("/etc/passwd", fmt.Sprintf("me:x:%d:%d::/home/me:/bin/bash\nplain:x:%d:%d::%s:/bin/bash\n",
			os.Geteuid()+1, os.Getegid(), os.Geteuid(), os.Getegid(), c.home), 0o644)
		r.shell.file(c.home+"/.ssh/authorized_keys", one+"\n"+two+"\n", 0o600)
		c.set(r)
		if got := r.remove("plain", oneFP); got != c.want {
			t.Errorf("%s: %q, want %q\n%s", name, got, c.want, r.out.String())
		}
	}
}

// Without PAM, sshd refuses an account whose password is locked with "!".
func TestSSHLockedPasswordWithoutPAM(t *testing.T) {
	one, oneFP := accessKey(1)
	two, _ := accessKey(2)
	for usepam, want := range map[string]string{"no": hostjob.ReasonLastKey, "yes": ""} {
		r := newAccessRig(t)
		r.shell.file(myKeys, one+"\n", 0o600)
		r.shell.file("/home/plain/.ssh/authorized_keys", two+"\n", 0o600)
		r.shell.file("/etc/shadow", "me:$y$j9T$x:20000:0:99999:7:::\nplain:!:20000:0:99999:7:::\n", 0o600)
		r.shell.sudo["plain"] = "User plain may run the following commands on h:\n    (ALL) NOPASSWD: ALL\n"
		r.prog.out["sshd -T"] = append(slices.Clone(sshdLines), "usepam "+usepam)
		if got := r.remove("me", oneFP); got != want {
			t.Errorf("usepam %s: %q, want %q", usepam, got, want)
		}
	}
}

// "Off" only when neither way of typing a password works: PasswordAuthentication and
// keyboard-interactive (PAM asks for the password there). Not reported is unknown.
func TestSSHPasswordLogin(t *testing.T) {
	for name, c := range map[string]struct {
		lines []string
		want  string
	}{
		"both off":                     {[]string{"passwordauthentication no", "kbdinteractiveauthentication no", "usepam yes"}, hostjob.PasswordOff},
		"PAM still asks":               {[]string{"passwordauthentication no", "kbdinteractiveauthentication yes", "usepam yes"}, hostjob.PasswordOn},
		"the password method":          {[]string{"passwordauthentication yes", "kbdinteractiveauthentication no", "usepam yes"}, hostjob.PasswordOn},
		"not reported":                 {[]string{"passwordauthentication no", "usepam yes"}, hostjob.PasswordUnknown},
		"interactive without PAM":      {[]string{"passwordauthentication no", "kbdinteractiveauthentication yes", "usepam no"}, hostjob.PasswordUnknown},
		"a key is needed too":          {[]string{"passwordauthentication yes", "kbdinteractiveauthentication yes", "usepam yes", "authenticationmethods publickey,password"}, hostjob.PasswordOff},
		"interactive alone is allowed": {[]string{"passwordauthentication no", "kbdinteractiveauthentication yes", "usepam yes", "authenticationmethods publickey keyboard-interactive:pam"}, hostjob.PasswordOn},
		"a key and a one-time code":    {[]string{"passwordauthentication no", "kbdinteractiveauthentication yes", "usepam yes", "authenticationmethods publickey,keyboard-interactive"}, hostjob.PasswordOff},
		"root with keys only":          {[]string{"passwordauthentication yes", "permitrootlogin without-password"}, hostjob.PasswordOff},
	} {
		lines := append([]string{"pubkeyauthentication yes", "permitrootlogin yes", "authorizedkeysfile .ssh/authorized_keys"}, c.lines...)
		a := sshAccount{password: true, root: true}
		if got := passwordLogin(sshState{conf: hostjob.ParseSSHD(lines)}, []sshAccount{a}); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// The daemon's arguments from its unit are not in `sshd -T`.
func TestSSHUnitOptions(t *testing.T) {
	for text, want := range map[string]bool{
		"[Service]\nExecStart=\nExecStart=/usr/sbin/sshd -D -o \"AuthorizedKeysCommand /x %u\"\n": true,
		"[Service]\nExecStart=-/usr/sbin/sshd -i \\\n -f /etc/ssh/other\n":                        true,
		"[Service]\nExecStart=/usr/sbin/sshd -D $SSHD_OPTS\n":                                     false,
		"[Service]\nRestart=always\n":                                                             false,
	} {
		// A drop-in, or a whole unit file that replaces the packaged one.
		for _, file := range []string{"/etc/systemd/system/ssh.service.d/x.conf", "/etc/systemd/system/ssh.service"} {
			r := newAccessRig(t)
			r.shell.file(file, text, 0o644)
			if got := slices.Contains(r.env.sshdState(context.Background()).unsure, hostjob.UnsureOptions); got != want {
				t.Errorf("%s %q: %v", file, text, got)
			}
		}
	}
	// Debian and Ubuntu link sshd.service to the packaged ssh.service: an alias says nothing.
	// A link to a file elsewhere is read like the file itself.
	for target, want := range map[string]bool{"/usr/lib/systemd/system/ssh.service": false, "/lib/systemd/system/ssh.service": false,
		"/dev/null": false, "/opt/ssh.service": true} {
		r := newAccessRig(t)
		r.shell.file("/opt/ssh.service", "[Service]\nExecStart=/usr/sbin/sshd -D -oPort=2\n", 0o644)
		r.shell.file("/etc/systemd/system/x", "", 0o644)
		if err := os.Symlink(target, r.p("/etc/systemd/system/sshd.service")); err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(r.env.sshdState(context.Background()).unsure, hostjob.UnsureOptions); got != want {
			t.Errorf("a link to %s: %v", target, got)
		}
	}
	// What systemd says it runs, with the environment it gives.
	for name, c := range map[string]struct {
		show []string
		file string
		want bool
	}{
		"as packaged": {[]string{"ExecStart={ path=/usr/sbin/sshd ; argv[]=/usr/sbin/sshd -D $SSHD_OPTS ; ignore_errors=no }",
			"Environment=", "EnvironmentFiles=/etc/default/ssh (ignore_errors=yes)"}, "", false},
		"an option":               {[]string{"ExecStart={ path=/usr/sbin/sshd ; argv[]=/usr/sbin/sshd -D -o PasswordAuthentication=yes ; ignore_errors=no }"}, "", true},
		"another file":            {[]string{"ExecStart={ path=/usr/sbin/sshd ; argv[]=/usr/sbin/sshd -D -f /etc/ssh/other ; ignore_errors=no }"}, "", true},
		"in the environment":      {[]string{`Environment=LANG=C "SSHD_OPTS=-o PasswordAuthentication=yes"`}, "", true},
		"in an environment file":  {[]string{"EnvironmentFiles=/etc/sysconfig/x (ignore_errors=no)"}, "SSHD_OPTS=-oPort=2\n", true},
		"a variable of its own":   {[]string{"ExecStart={ path=/usr/sbin/sshd ; argv[]=/usr/sbin/sshd -D $OTHER ; ignore_errors=no }"}, "", true},
		"an environment file off": {[]string{"EnvironmentFiles=/etc/sysconfig/x (ignore_errors=no)"}, "SSHD_OPTS=\n", false},
	} {
		r := newAccessRig(t)
		if c.file != "" {
			r.shell.file("/etc/sysconfig/x", c.file, 0o644)
		}
		r.prog.out["systemctl show -p ExecStart -p Environment -p EnvironmentFiles -- ssh.service"] = c.show
		if got := slices.Contains(r.env.sshdState(context.Background()).unsure, hostjob.UnsureOptions); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// An account that holds up its own child is shown as unreadable, counts for nothing and,
// when it cannot count anyway, is not even asked.
func TestSSHHangingAccount(t *testing.T) {
	one, oneFP := accessKey(1)
	two, _ := accessKey(2)
	for name, c := range map[string]struct {
		admin bool
		want  string
		asked bool
	}{"an admin": {true, hostjob.ReasonLastKey, true}, "not an admin": {false, hostjob.ReasonLastKey, false}} {
		r := newAccessRig(t)
		r.shell.file(myKeys, one+"\n", 0o600)
		r.shell.file("/home/plain/.ssh/authorized_keys", two+"\n", 0o600)
		if c.admin {
			r.shell.sudo["plain"] = passwordAnswer
		}
		asked, inner := false, r.env.AsUser
		r.env.AsUser = func(ctx context.Context, task keysTask) (keysAnswer, error) {
			if task.Home != "/home/plain" {
				return inner(ctx, task)
			}
			asked = true
			if d, ok := ctx.Deadline(); !ok || time.Until(d) > keysReadLimit {
				t.Error("a child without a short time of its own")
			}
			<-ctx.Done()
			return keysAnswer{}, ctx.Err()
		}
		if got := r.remove("me", oneFP); got != c.want || asked != c.asked {
			t.Errorf("%s: %q, asked %v", name, got, asked)
		}
		if !c.admin {
			continue
		}
		data, res := r.list()
		i := slices.IndexFunc(data.Accounts, func(a hostjob.SSHAccount) bool { return a.Name == "plain" })
		if res.State != hostjob.StateSucceeded || i < 0 || data.Accounts[i].Problem != hostjob.ProblemUnreadable {
			t.Errorf("the list: %s", res.Data)
		}
	}
}

// Out of time, sudo and the children say nothing: that is not shown as facts.
func TestSSHListOutOfTime(t *testing.T) {
	r := newAccessRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if data, reason := sshKeys(ctx, r.env); reason != hostjob.ReasonStopped || data != nil {
		t.Errorf("%v %q", data, reason)
	}
}

// A child that stops itself, or does not end, is killed and not waited for.
func TestRunBounded(t *testing.T) {
	for _, script := range []string{"kill -STOP $$", "exec sleep 60", "sleep 60"} {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
		cmd.Stdout = &cappedBuffer{max: 1}
		start := time.Now()
		err := runBounded(ctx, cmd)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
			t.Errorf("%s: %v after %v", script, err, time.Since(start))
		}
	}
	if err := runBounded(context.Background(), exec.Command("/bin/sh", "-c", "exit 0")); err != nil {
		t.Error(err)
	}
}

func TestReadKeyUses(t *testing.T) {
	r := newAccessRig(t)
	_, fp := accessKey(1)
	argv := "journalctl --no-pager --quiet --output=json --output-fields=MESSAGE --reverse --lines=20000 _UID=0 _COMM=sshd _COMM=sshd-session"
	line := func(msg string, sec int64) string {
		b, _ := json.Marshal(map[string]string{"__CURSOR": "s=1;i=1", "MESSAGE": msg, "__REALTIME_TIMESTAMP": fmt.Sprint(sec * 1_000_000)})
		return string(b)
	}
	in := "Accepted publickey for me from 10.0.0.1 port 1 ssh2: ED25519 " + fp
	r.prog.out[argv] = []string{line("Failed publickey for x", 300), line(in, 200), line(in, 100), "junk"}
	got, reason := readKeyUses(context.Background(), r.env, nil)
	if reason != "" || !maps.Equal(got.(hostjob.KeyUses).Uses, map[string]int64{fp: 200}) {
		t.Errorf("%v %q %v", got, reason, r.prog.joined())
	}
	r.prog.exit[argv] = 1
	if _, reason := readKeyUses(context.Background(), r.env, nil); reason != hostjob.ReasonCommand {
		t.Error(reason)
	}
}
