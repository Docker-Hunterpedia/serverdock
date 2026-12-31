package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// unitState is a unit as systemd knows it.
type unitState struct{ active, enabled, failed bool }

// sshRig drives the real jobs of SSH protection against a systemd and an sshd that are
// played. They answer as the real ones do, and may fail as they do: a unit that died says
// so, the way back takes the lock that the real one takes, and SSH may stay dead.
type sshRig struct {
	*accessRig
	mono int64
	// armed: the timer of the way back waits.
	armed bool
	units map[string]*unitState
	// wayFailed are units of the way back that failed.
	wayFailed map[string]bool
	// broken: sshd does not start. killAtLoad: it dies when it loads our limit, and stays
	// dead after the old settings are back when staysDead.
	broken, killAtLoad, staysDead bool
	// restartFails: a reload or restart reports a failure and leaves the unit dead.
	// wayFails: the way back's unit does not run at all (a time-out on D-Bus).
	restartFails, wayFails bool
	// reloadKills: a reload kills the running sshd (a start works).
	reloadKills bool
	// startLimit: systemd refuses a restart after this many without a reset-failed, and then
	// ssh.socket fails with the service and nothing listens.
	startLimit, starts int
	// lockedOut: the way back could not take the lock.
	lockedOut bool
	// loaded says the running SSH refuses passwords.
	loaded bool
	// own are sshd's settings from the server's own files.
	ownRoot string
	// killMode is ssh.service's KillMode.
	killMode string
	// onCall runs before systemd does a call.
	onCall func(key string)
}

const sshSession = "session-1"

func newSSHRig(t *testing.T) *sshRig {
	t.Helper()
	r := &sshRig{accessRig: newAccessRig(t), mono: int64(time.Hour), ownRoot: "without-password", killMode: "process", wayFailed: map[string]bool{},
		units: map[string]*unitState{"ssh.socket": {active: true, enabled: true}, "ssh.service": {active: true}}}
	// The state is given to the service's group, which must be one this test may give to.
	u := r.shell.users[serviceUser]
	u.GID = os.Getegid()
	r.shell.users[serviceUser] = u
	r.env.Install.Mono = func() int64 { return r.mono }
	r.env.Install.SSHBanner = func(context.Context, string) bool { return r.answering() }
	r.env.Pause = func(context.Context, time.Duration) {}
	line, _ := accessKey(1)
	if err := os.MkdirAll(r.p("/home/me/.ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.shell.file(myKeys, line+"\n", 0o600)
	r.shell.file("/proc/301/comm", "sshd\n", 0o444)
	r.prog.during = r.systemd
	r.env.Install.Run = sshRunner{r}
	return r
}

// sshRunner is the console's way to the same systemd.
type sshRunner struct{ r *sshRig }

func (s sshRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	argv := append([]string{name}, args...)
	key := strings.Join(argv, " ")
	if name != "systemctl" && name != "sshd" && name != "systemd-run" {
		return s.r.shell.Run(ctx, name, args...)
	}
	s.r.prog.calls = append(s.r.prog.calls, progCall{argv: argv})
	s.r.systemd(argv)
	var err error
	if s.r.prog.exit[key] != 0 {
		err = errExit
	}
	return []byte(strings.Join(s.r.prog.out[key], "\n")), err
}

func (r *sshRig) answering() bool {
	return !r.broken && (r.units["ssh.socket"].active || r.units["ssh.service"].active)
}

// ourFile is what the drop-in says; "" without one.
func (r *sshRig) ourFile() string {
	b, err := os.ReadFile(r.p(hostjob.SSHDropIn))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.t.Fatal(err)
	}
	return string(b)
}

func (r *sshRig) conf() []string {
	password, root := "yes", r.ownRoot
	if strings.Contains(r.ourFile(), "PasswordAuthentication no") {
		password = "no"
	}
	if strings.Contains(r.ourFile(), "PermitRootLogin prohibit-password") {
		root = "without-password"
	}
	if strings.Contains(r.ourFile(), "PermitRootLogin no") {
		root = "no"
	}
	return []string{"pubkeyauthentication yes", "passwordauthentication " + password, "permitrootlogin " + root,
		"authorizedkeysfile .ssh/authorized_keys", "authorizedkeyscommand none", "kbdinteractiveauthentication no",
		"strictmodes yes", "authenticationmethods any", "listenaddress 0.0.0.0:22"}
}

// load is sshd reading its files.
func (r *sshRig) load() bool {
	r.loaded = slices.Contains(r.conf(), "passwordauthentication no")
	if r.loaded && r.killAtLoad {
		r.broken = true
		for _, u := range r.units {
			u.active, u.failed = false, true
		}
		return false
	}
	return true
}

func (r *sshRig) start(unit string) bool {
	u := r.units[unit]
	if r.broken {
		u.active, u.failed = false, true
		return false
	}
	u.active, u.failed = true, false
	return r.load()
}

// reload is the running sshd reading its files again.
func (r *sshRig) reload() bool {
	if r.reloadKills {
		r.units["ssh.service"].active, r.units["ssh.service"].failed = false, true
		r.loaded = false // a dead daemon holds no settings
		return false
	}
	return r.start("ssh.service")
}

// restore is the restore unit: the lock, and its own script on the fake root.
func (r *sshRig) restore() bool {
	if r.wayFails {
		return false
	}
	lock, err := os.OpenFile(r.p(hostjob.SSHLockPath), os.O_RDONLY|os.O_CREATE, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		r.lockedOut, r.wayFailed[hostjob.SSHRestoreUnit] = true, true
		return false
	}
	script := strings.NewReplacer("/etc/ssh/", r.p("/etc/ssh")+"/", "/var/lib/serverdock-host/", r.p("/var/lib/serverdock-host")+"/").Replace(sshRestoreScript)
	if out, err := exec.Command("/bin/sh", "-c", script).CombinedOutput(); err != nil {
		r.t.Logf("the way back's script: %v %s", err, out)
		r.wayFailed[hostjob.SSHRestoreUnit] = true
		return false
	}
	return true
}

// undo is the undo unit: restore, then SSH reads again.
func (r *sshRig) undo() bool {
	if !r.restore() {
		r.wayFailed[hostjob.SSHUndoUnit] = true
		return false
	}
	if !r.staysDead {
		r.broken = false
	}
	if r.units["ssh.service"].active {
		if r.reloadKills {
			r.wayFailed[hostjob.SSHUndoUnit] = true
			return r.reload()
		}
		return r.load()
	}
	r.loaded = false
	return true
}

// fire is the timer that ran out.
func (r *sshRig) fire() {
	if r.armed {
		r.armed = false
		r.undo()
	}
}

func (r *sshRig) systemd(argv []string) {
	key := strings.Join(argv, " ")
	if r.onCall != nil {
		r.onCall(key)
	}
	set := func(exit int, lines ...string) { r.prog.out[key], r.prog.exit[key] = lines, exit }
	done := func(ok bool) {
		if ok {
			set(0)
		} else {
			set(1)
		}
	}
	unit := r.units[argv[len(argv)-1]]
	switch {
	case key == "sshd -T":
		set(0, r.conf()...)
	case key == "sshd -t":
		set(0)
	case argv[0] == "systemd-run":
		r.armed = true
		set(0)
	case argv[0] != "systemctl":
	case argv[1] == "is-active" && unit != nil:
		switch {
		case unit.active:
			set(0, "active")
		case unit.failed:
			set(3, "failed")
		default:
			set(3, "inactive")
		}
	case argv[1] == "is-enabled" && unit != nil:
		if unit.enabled {
			set(0, "enabled")
		} else {
			set(1, "disabled")
		}
	case argv[1] == "is-failed":
		if unit != nil && unit.failed || r.wayFailed[argv[2]] {
			set(0, "failed")
		} else {
			set(1, "inactive")
		}
	case key == "systemctl show -p KillMode ssh.service":
		set(0, "KillMode="+r.killMode)
	case key == "systemctl show -p Listen ssh.socket":
		set(0, "Listen=0.0.0.0:22 (Stream)")
	case key == "systemctl stop "+hostjob.SSHTimer+".timer":
		r.armed = false
		set(0)
	case argv[1] == "reset-failed":
		if slices.Contains(argv[2:], "ssh.service") {
			r.starts = 0
		}
		for _, u := range argv[2:] {
			delete(r.wayFailed, u)
			if r.units[u] != nil {
				r.units[u].failed = false
			}
		}
		set(0)
	case key == "systemctl restart ssh.service" || key == "systemctl try-reload-or-restart ssh.service":
		if argv[1] == "restart" {
			r.starts++
		}
		switch {
		case r.startLimit > 0 && r.starts > r.startLimit:
			for _, u := range r.units {
				u.active, u.failed = false, true
			}
			set(1)
		case argv[1] == "try-reload-or-restart" && !r.units["ssh.service"].active:
			set(0)
		case r.restartFails:
			r.units["ssh.service"].active, r.units["ssh.service"].failed = false, true
			set(1)
		default:
			done(r.reload())
		}
	case argv[1] == "start":
		ok := true
		for _, u := range argv[2:] {
			if r.units[u] != nil {
				ok = r.start(u) && ok
			}
		}
		// The way back's unit is ordered after SSH's: it runs once they have started.
		if slices.Contains(argv[2:], hostjob.SSHUndoUnit) {
			ok = r.undo() && ok
		}
		done(ok)
	}
}

func (r *sshRig) set(password, root string) string {
	r.t.Helper()
	file, _, _, _ := r.env.Install.sshGuard().file(hostjob.SSHDropIn)
	return r.job(hostjob.JobSSHSet, map[string]string{"password": password, "root": root,
		"seen": seenDigest(file, hostjob.ParseSSHD(r.conf())), "session": sshSession})
}

func (r *sshRig) change() (hostjob.SSHChange, bool) {
	r.t.Helper()
	c, waiting, err := hostjob.ReadSSHChange(checks.OSFS{Root: r.root}, rigBoot)
	if err != nil {
		r.t.Fatal(err)
	}
	return c, waiting
}

func (r *sshRig) keep(id, session string) string {
	r.t.Helper()
	return r.job(hostjob.QuickSSHKeep, map[string]string{"id": id, "session": session, "proof": hostjob.ProofTick})
}

func (r *sshRig) back(id string) string {
	r.t.Helper()
	return r.job(hostjob.QuickSSHBack, map[string]string{"id": id})
}

// open asserts the settings are as before every change, and nothing waits.
func (r *sshRig) open(when string) {
	r.t.Helper()
	_, waiting := r.change()
	_, oldErr := os.Lstat(r.p(hostjob.SSHOldFile))
	if waiting || r.loaded || !r.answering() || strings.Contains(r.ourFile(), "PasswordAuthentication") || !errors.Is(oldErr, fs.ErrNotExist) {
		r.t.Errorf("%s: waiting %v, loaded %v, answering %v, old %v, file %q", when, waiting, r.loaded, r.answering(), oldErr, r.ourFile())
	}
}

func TestSSHJobKeep(t *testing.T) {
	r := newSSHRig(t)
	if got := r.set("off", "own"); got != "" {
		t.Fatalf("set: %q\n%s", got, r.out.String())
	}
	c, waiting := r.change()
	if !waiting || !r.armed || !r.loaded || c.Session != sshSession || c.LoadNS != r.mono ||
		c.Deadline != r.mono+int64(180*time.Second) || !slices.Equal(c.Before, []int{301}) ||
		len(c.Provers) != 1 || c.Provers[0].Account != "me" {
		t.Fatalf("waiting %v, armed %v, loaded %v, %+v", waiting, r.armed, r.loaded, c)
	}
	if last := hostjob.ReadSSHLast(checks.OSFS{Root: r.root}); r.kept(c.ID) || last.ID != c.ID {
		t.Errorf("last before Keep: %+v", last)
	}
	// One change at a time, and only its own session keeps it.
	if got := r.set("own", "own"); got != hostjob.ReasonChangeWaiting {
		t.Errorf("a second change: %q", got)
	}
	if got := r.keep(c.ID, "session-2"); got != hostjob.ReasonSSHSession {
		t.Errorf("another session: %q", got)
	}
	if got := r.keep(strings.Repeat("b", 32), sshSession); got != hostjob.ReasonSSHGone {
		t.Errorf("another id: %q", got)
	}
	if got := r.keep(c.ID, sshSession); got != "" {
		t.Fatalf("keep: %q", got)
	}
	last := hostjob.ReadSSHLast(checks.OSFS{Root: r.root})
	if _, waiting := r.change(); waiting || r.armed || !r.loaded || !r.kept(c.ID) || last.ID != c.ID {
		t.Errorf("after Keep: waiting %v, armed %v, %+v", waiting, r.armed, last)
	}
	// Keep again is still a yes; nothing is left to take back.
	if got := r.keep(c.ID, sshSession); got != "" {
		t.Errorf("keep again: %q", got)
	}
	if got := r.back(c.ID); got != hostjob.ReasonSSHGone {
		t.Errorf("back after Keep: %q", got)
	}
	// The timer's unit, started late, finds nothing to do.
	r.undo()
	if !r.loaded {
		t.Error("a kept change went back")
	}
}

func TestSSHJobBack(t *testing.T) {
	for name, takeBack := range map[string]func(*sshRig, hostjob.SSHChange){
		"the button": func(r *sshRig, c hostjob.SSHChange) {
			if got := r.back(c.ID); got != "" {
				r.t.Errorf("back: %q", got)
			}
		},
		"the timer": func(r *sshRig, _ hostjob.SSHChange) { r.fire() },
	} {
		t.Run(name, func(t *testing.T) {
			r := newSSHRig(t)
			if got := r.set("off", "own"); got != "" {
				t.Fatalf("set: %q\n%s", got, r.out.String())
			}
			c, _ := r.change()
			takeBack(r, c)
			r.open(name)
			if got := r.keep(c.ID, sshSession); got != hostjob.ReasonSSHGone {
				t.Errorf("keep of a change that went back: %q", got)
			}
			if got := r.set("off", "own"); got != "" {
				t.Errorf("the next change: %q", got)
			}
		})
	}
}

// SSH that no longer answers after the reload is taken back in the job itself.
func TestSSHJobDiesAtLoad(t *testing.T) {
	r := newSSHRig(t)
	r.killAtLoad = true
	if got := r.set("off", "own"); got != hostjob.ReasonSSHDied {
		t.Fatalf("set: %q\n%s", got, r.out.String())
	}
	r.open("after the reload")
	if r.armed {
		t.Error("the timer stayed")
	}
}

// The helper killed after each step of a change: the settings are never left stricter for
// good, and what was not finished cannot be kept.
func TestSSHJobKilled(t *testing.T) {
	for _, c := range []struct {
		step  string
		armed bool
	}{{"ssh-saved", false}, {"ssh-armed", true}, {"ssh-written", true}, {"ssh-loaded", true}} {
		for _, way := range []string{"timer", "past its time"} {
			if way == "timer" && !c.armed {
				continue // nothing is changed yet, and only the deadline is left
			}
			t.Run(c.step+"/"+way, func(t *testing.T) {
				r := newSSHRig(t)
				killed := false
				r.env.Hook = func(step string) error {
					if step == c.step {
						killed = true
						return errors.New("killed")
					}
					return nil
				}
				if got := r.set("off", "own"); !killed || got == "" {
					t.Fatalf("killed %v, reason %q\n%s", killed, got, r.out.String())
				}
				r.env.Hook = nil
				change, waiting := r.change()
				if !waiting || r.armed != c.armed || change.LoadNS != 0 {
					t.Fatalf("waiting %v, armed %v, load %d", waiting, r.armed, change.LoadNS)
				}
				// Only a reload that was seen to work may be kept.
				if got := r.keep(change.ID, sshSession); got != hostjob.ReasonSSHGone {
					t.Errorf("keep: %q", got)
				}
				if got := r.set("off", "own"); got != hostjob.ReasonChangeWaiting {
					t.Errorf("another change: %q", got)
				}
				if way == "timer" {
					r.fire()
				} else {
					r.armed = false // the timer is lost
					r.mono = change.Deadline + int64(sshOverdue) + 1
					r.list()
				}
				r.open(c.step)
				if got := r.set("off", "own"); got != "" {
					t.Errorf("the next change: %q\n%s", got, r.out.String())
				}
			})
		}
	}
}

// The "past its time" rule: not before the deadline and its grace, and never for a change of
// an earlier boot, which the boot unit puts back.
func TestSSHOverdue(t *testing.T) {
	r := newSSHRig(t)
	if got := r.set("off", "own"); got != "" {
		t.Fatalf("set: %q\n%s", got, r.out.String())
	}
	c, _ := r.change()
	undo := "systemctl start " + hostjob.SSHUndoUnit
	for _, at := range []int64{c.Deadline - 1, c.Deadline, c.Deadline + int64(sshOverdue)} {
		r.mono, r.prog.calls = at, nil
		r.list()
		if r.ran(undo) || !r.loaded {
			t.Fatalf("at deadline%+d s it went back", (at-c.Deadline)/int64(time.Second))
		}
	}
	r.shell.file("/proc/sys/kernel/random/boot_id", "another-boot\n", 0o644)
	r.mono, r.prog.calls = c.Deadline+int64(sshOverdue)+1, nil
	r.env.Install.sshGuard().overdue(context.Background())
	if r.ran(undo) {
		t.Error("a change of an earlier boot was taken back by its time")
	}
	r.shell.file("/proc/sys/kernel/random/boot_id", rigBoot+"\n", 0o644)
	r.list()
	if !r.ran(undo + " ssh.service ssh.socket") {
		t.Errorf("ran %s", strconv.Quote(strings.Join(r.prog.joined(), "; ")))
	}
	r.open("past its time")
}

// While a change of SSH waits no job runs, the firewall's neither (one gate for the two).
func TestFirewallSetWaitsForSSH(t *testing.T) {
	r := newSSHRig(t)
	if got := r.set("off", "own"); got != "" {
		t.Fatal(got)
	}
	for _, job := range []string{hostjob.JobFirewallSet, hostjob.JobSSHSet} {
		values := map[string]string{"state": "off", "ssh": "everybody", "session": sshSession}
		if job == hostjob.JobSSHSet {
			values = map[string]string{"password": "own", "root": "off", "seen": jobID, "session": sshSession}
		}
		if got := r.job(job, values); got != hostjob.ReasonChangeWaiting {
			t.Errorf("%s: %q", job, got)
		}
	}
}
