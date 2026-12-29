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
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// sshRig drives the real jobs of SSH protection against a systemd and an sshd that are
// played: socket activation, one timer, and the way back's own script.
type sshRig struct {
	*accessRig
	mono int64
	// armed: the timer of the way back waits. dead: SSH does not answer.
	armed, dead bool
	// killAtLoad: SSH stops answering when it loads our limit.
	killAtLoad bool
	// loaded says the running SSH refuses passwords.
	loaded bool
}

const sshSession = "session-1"

func newSSHRig(t *testing.T) *sshRig {
	t.Helper()
	r := &sshRig{accessRig: newAccessRig(t), mono: int64(time.Hour)}
	// The state is given to the service's group, which must be one this test may give to.
	u := r.shell.users[serviceUser]
	u.GID = os.Getegid()
	r.shell.users[serviceUser] = u
	r.env.Install.Mono = func() int64 { return r.mono }
	r.env.Install.SSHBanner = func(context.Context, string) bool { return !r.dead }
	r.env.Pause = func(context.Context, time.Duration) {}
	line, _ := accessKey(1)
	if err := os.MkdirAll(r.p("/home/me/.ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.shell.file(myKeys, line+"\n", 0o600)
	r.shell.file("/proc/301/comm", "sshd\n", 0o444)
	r.prog.during = r.systemd
	return r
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
	password := "yes"
	if strings.Contains(r.ourFile(), "PasswordAuthentication no") {
		password = "no"
	}
	return []string{"pubkeyauthentication yes", "passwordauthentication " + password, "permitrootlogin without-password",
		"authorizedkeysfile .ssh/authorized_keys", "authorizedkeyscommand none", "kbdinteractiveauthentication no",
		"strictmodes yes", "authenticationmethods any", "listenaddress 0.0.0.0:22"}
}

// undo is the undo unit: the restore unit's script on the fake root, then SSH reads again.
func (r *sshRig) undo() {
	script := strings.NewReplacer("/etc/ssh/", r.p("/etc/ssh")+"/", "/var/lib/serverdock-host/", r.p("/var/lib/serverdock-host")+"/").Replace(sshRestoreScript)
	if out, err := exec.Command("/bin/sh", "-c", script).CombinedOutput(); err != nil {
		r.t.Fatalf("the way back's script: %v %s", err, out)
	}
	r.load()
	r.dead = false
}

func (r *sshRig) load() {
	r.loaded = slices.Contains(r.conf(), "passwordauthentication no")
	if r.loaded && r.killAtLoad {
		r.dead = true
	}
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
	set := func(lines ...string) { r.prog.out[key] = lines }
	switch {
	case key == "sshd -T":
		set(r.conf()...)
	case key == "systemctl is-active ssh.socket" || key == "systemctl is-active ssh.service":
		set("active")
	case key == "systemctl show -p Listen ssh.socket":
		set("Listen=0.0.0.0:22 (Stream)")
	case argv[0] == "systemd-run":
		r.armed = true
	case key == "systemctl stop "+hostjob.SSHTimer+".timer":
		r.armed = false
	case key == "systemctl restart ssh.service":
		r.load()
	case strings.HasPrefix(key, "systemctl start "+hostjob.SSHUndoUnit):
		r.undo()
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
	if waiting || r.loaded || r.dead || strings.Contains(r.ourFile(), "PasswordAuthentication") || !errors.Is(oldErr, fs.ErrNotExist) {
		r.t.Errorf("%s: waiting %v, loaded %v, dead %v, old %v, file %q", when, waiting, r.loaded, r.dead, oldErr, r.ourFile())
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
	if last := hostjob.ReadSSHLast(checks.OSFS{Root: r.root}); last.Kept || last.ID != c.ID {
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
	if _, waiting := r.change(); waiting || r.armed || !r.loaded || !last.Kept || last.ID != c.ID || last.Proof != hostjob.ProofTick {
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
