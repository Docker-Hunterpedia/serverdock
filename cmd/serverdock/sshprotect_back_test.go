package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// The way out and the way back: what they say is what SSH really does.

func (r *sshRig) console(verb string) (int, string) {
	r.t.Helper()
	r.shell.out.Reset()
	code := runSSHCmd(context.Background(), r.env.Install, verb)
	return code, r.shell.out.String()
}

// kept sets password off and keeps it.
func (r *sshRig) keptOff() {
	r.t.Helper()
	if got := r.set("off", "own"); got != "" {
		r.t.Fatalf("set: %q\n%s", got, r.out.String())
	}
	c, _ := r.change()
	if got := r.keep(c.ID, sshSession); got != "" {
		r.t.Fatalf("keep: %q", got)
	}
}

// `ssh reset` loads SSH also when the file is gone already, and claims nothing that is not so.
func TestSSHResetEndsWithSSHRunning(t *testing.T) {
	const done = "follow the server's own settings again"
	t.Run("the file is gone already and SSH still refuses passwords", func(t *testing.T) {
		r := newSSHRig(t)
		r.keptOff()
		if err := os.Remove(r.p(hostjob.SSHDropIn)); err != nil {
			t.Fatal(err)
		}
		code, out := r.console("reset")
		if code != 0 || r.loaded || !r.answering() || !strings.Contains(out, done) {
			t.Errorf("code %d, loaded %v\n%s", code, r.loaded, out)
		}
	})
	t.Run("SSH does not load it", func(t *testing.T) {
		r := newSSHRig(t)
		r.keptOff()
		r.restartFails = true
		code, out := r.console("reset")
		if code != 1 || strings.Contains(out, done) || !strings.Contains(out, "sudo systemctl restart ssh") {
			t.Errorf("code %d\n%s", code, out)
		}
	})
	t.Run("SSH stays dead", func(t *testing.T) {
		r := newSSHRig(t)
		r.keptOff()
		r.broken = true
		for _, u := range r.units {
			u.active, u.failed = false, true
		}
		code, out := r.console("reset")
		if code != 1 || strings.Contains(out, done) || !strings.Contains(out, "sudo systemctl restart ssh") {
			t.Errorf("code %d\n%s", code, out)
		}
	})
	t.Run("a dead SSH is started again", func(t *testing.T) {
		r := newSSHRig(t)
		r.keptOff()
		for _, u := range r.units {
			u.active, u.failed = false, u.enabled
		}
		code, out := r.console("reset")
		if code != 0 || !r.answering() || r.loaded {
			t.Errorf("code %d, loaded %v\n%s", code, r.loaded, out)
		}
	})
}

// An SSH that the owner turned off stays off: neither `reset` nor uninstall opens it.
func TestSSHTurnedOffStaysOff(t *testing.T) {
	for _, way := range []string{"reset", "uninstall"} {
		t.Run(way, func(t *testing.T) {
			r := newSSHRig(t)
			r.keptOff()
			for _, u := range r.units {
				u.active, u.enabled, u.failed = false, false, false
			}
			out := ""
			if way == "reset" {
				_, out = r.console("reset")
			} else if err := r.env.Install.removeSSH(context.Background()); err != nil {
				t.Fatal(err)
			}
			if r.answering() {
				t.Errorf("SSH was started\n%s%s", out, strings.Join(r.prog.joined(), "\n"))
			}
		})
	}
}

// `reset` while the timer fires: the way back gets the lock, so nothing of it fails.
func TestSSHResetWhileTheTimerFires(t *testing.T) {
	r := newSSHRig(t)
	if got := r.set("off", "own"); got != "" {
		t.Fatalf("set: %q", got)
	}
	fired := false
	r.onCall = func(key string) {
		// The first time `reset` has systemd touch SSH.
		if !fired && (strings.HasPrefix(key, "systemctl restart ssh") || strings.HasPrefix(key, "systemctl start ssh") ||
			strings.HasPrefix(key, "systemctl try-reload-or-restart ssh")) {
			fired = true
			r.restore()
		}
	}
	code, out := r.console("reset")
	if !fired || r.lockedOut || code != 0 {
		t.Errorf("fired %v, locked out %v, code %d\n%s", fired, r.lockedOut, code, out)
	}
}

// SSH that dies and stays dead is said so, not "the old settings were put back".
func TestSSHDiedForGood(t *testing.T) {
	r := newSSHRig(t)
	r.killAtLoad, r.staysDead = true, true
	if got := r.set("off", "own"); got != hostjob.ReasonSSHBackFailed {
		t.Errorf("set: %q", got)
	}
	d, _ := r.list()
	if d.Protection.Notice != hostjob.SSHNoticeNoAnswer {
		t.Errorf("notice %q", d.Protection.Notice)
	}
}

// Go back says the truth when SSH does not come back.
func TestSSHBackFailed(t *testing.T) {
	r := newSSHRig(t)
	if got := r.set("off", "own"); got != "" {
		t.Fatalf("set: %q", got)
	}
	c, _ := r.change()
	r.broken, r.staysDead = true, true
	for _, u := range r.units {
		u.active, u.failed = false, true
	}
	if got := r.back(c.ID); got != hostjob.ReasonSSHBackFailed {
		t.Errorf("back: %q", got)
	}
}

// A way back that did not run keeps its timer.
func TestSSHBackKeepsTheTimer(t *testing.T) {
	r := newSSHRig(t)
	if got := r.set("off", "own"); got != "" {
		t.Fatalf("set: %q", got)
	}
	c, _ := r.change()
	r.wayFails = true
	if got := r.back(c.ID); got != hostjob.ReasonSSHNotRestored {
		t.Errorf("back: %q", got)
	}
	if _, waiting := r.change(); !waiting || !r.armed {
		t.Errorf("waiting %v, armed %v", waiting, r.armed)
	}
	r.wayFails = false
	r.fire()
	r.open("after the timer")
}

func (r *sshRig) kept(id string) bool {
	fsys := checks.OSFS{Root: r.root}
	return hostjob.SSHKept(fsys, hostjob.ReadSSHLast(fsys), id)
}

// "Kept" is read from the files: a Keep that was cut short anywhere is not one when the
// timer then takes the change back, and is one when the old settings are gone already.
func TestSSHKeptIsWhatTheFilesSay(t *testing.T) {
	r := newSSHRig(t)
	if got := r.set("off", "own"); got != "" {
		t.Fatalf("set: %q", got)
	}
	c, _ := r.change()
	if r.kept(c.ID) {
		t.Error("kept before Keep")
	}
	r.fire()
	if r.kept(c.ID) {
		t.Error("kept after it went back")
	}
	if got := r.keep(c.ID, sshSession); got != hostjob.ReasonSSHGone {
		t.Errorf("keep of what went back: %q", got)
	}

	// Cut short after the old file went: it is kept, and the timer changes nothing.
	if got := r.set("off", "own"); got != "" {
		t.Fatalf("set: %q", got)
	}
	c, _ = r.change()
	if err := os.Remove(r.p(hostjob.SSHOldFile)); err != nil {
		t.Fatal(err)
	}
	if !r.kept(c.ID) {
		t.Error("not kept though nothing can take it back")
	}
	if got := r.keep(c.ID, sshSession); got != "" || r.armed {
		t.Errorf("keep: %q, armed %v", got, r.armed)
	}
	r.undo()
	if !r.loaded || !r.kept(c.ID) {
		t.Errorf("loaded %v, kept %v", r.loaded, r.kept(c.ID))
	}
}

// A Keep that gets in before Go back's unit is answered as what it is.
func TestSSHKeepBeatsBack(t *testing.T) {
	r := newSSHRig(t)
	if got := r.set("off", "own"); got != "" {
		t.Fatalf("set: %q", got)
	}
	c, _ := r.change()
	beaten := false
	r.onCall = func(key string) {
		if !beaten && strings.HasPrefix(key, "systemctl start "+hostjob.SSHUndoUnit) {
			beaten = true
			g := r.env.sshGuard()
			if got := g.keep(context.Background(), c.ID, sshSession); got != "" {
				t.Errorf("keep in between: %q", got)
			}
		}
	}
	if got := r.back(c.ID); got != hostjob.ReasonSSHWasKept {
		t.Errorf("back: %q", got)
	}
	if !r.loaded {
		t.Error("the kept change went back")
	}
}

// Keep needs no room: it only removes files.
func TestSSHKeepOnAFullDisk(t *testing.T) {
	r := newSSHRig(t)
	if got := r.set("off", "own"); got != "" {
		t.Fatalf("set: %q", got)
	}
	c, _ := r.change()
	// No new file can be made where the state is.
	dir := r.p(hostjob.SSHStateDir)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o750) })
	if err := os.WriteFile(dir+"/probe", nil, 0o600); !errors.Is(err, os.ErrPermission) {
		t.Skip("run as a user that may write anywhere")
	}
	if got := r.keep(c.ID, sshSession); got != "" || !r.kept(c.ID) {
		t.Errorf("keep: %q\n%s", got, r.out.String())
	}
}

// apply holds the lock while it loads SSH: its job ends before the timer can fire.
func TestSSHSetEndsBeforeTheTimer(t *testing.T) {
	job, _, err := hostjob.CheckJob(hostjob.Request{ID: strings.Repeat("a", 32), Job: hostjob.JobSSHSet, Values: hostjob.Values(map[string]string{
		"password": "off", "root": "own", "seen": strings.Repeat("b", 32), "session": sshSession})})
	if err != nil || job.Timeout > hostjob.SSHWaitSeconds*time.Second {
		t.Errorf("%v %v", err, job.Timeout)
	}
}

// D1: it never loosens a "no" of the server's own, in whatever order it is asked.
func TestSSHNeverLoosensTheServersOwn(t *testing.T) {
	for _, own := range []string{"no", "forced-commands-only"} {
		r := newSSHRig(t)
		r.ownRoot = own
		if got := r.set("own", "keys"); got != hostjob.ReasonSSHLoosens {
			t.Errorf("own %s, keys first: %q", own, got)
		}
		if got := r.set("own", "off"); got != "" {
			t.Fatalf("own %s, off: %q\n%s", own, got, r.out.String())
		}
		if c, waiting := r.change(); waiting {
			if got := r.keep(c.ID, sshSession); got != "" {
				t.Fatalf("keep: %q", got)
			}
		}
		if got := r.set("own", "keys"); got != hostjob.ReasonSSHLoosens {
			t.Errorf("own %s, keys after off: %q\n%s", own, got, r.ourFile())
		}
		if d, _ := r.list(); d.Protection.Refusals.RootKeys != hostjob.ReasonSSHLoosens {
			t.Errorf("own %s: the page is told %q", own, d.Protection.Refusals.RootKeys)
		}
	}
}

// A reload that kills sshd: the way back's own reload kills it too, and the plain start that
// follows reads the old files. That is "put back", not "could not be put back".
func TestSSHReloadThatKills(t *testing.T) {
	r := newSSHRig(t)
	r.reloadKills = true
	if got := r.set("off", "own"); got != hostjob.ReasonSSHDied {
		t.Fatalf("set: %q\n%s", got, r.out.String())
	}
	r.open("after the reload")
	if r.armed {
		t.Error("the timer stayed")
	}
	if d, _ := r.list(); d.Protection.Notice != "" {
		t.Errorf("notice %q", d.Protection.Notice)
	}
}

// Several changes in a few seconds, each a restart in socket mode, never reach systemd's start
// limit: it would fail ssh.socket with the service, and port 22 would stay closed.
func TestSSHRestartsStayUnderTheStartLimit(t *testing.T) {
	r := newSSHRig(t)
	r.startLimit = 1
	for i := range 3 {
		if got := r.set("off", "own"); got != "" {
			t.Fatalf("set %d: %q\n%s", i, got, r.out.String())
		}
		c, _ := r.change()
		if got := r.back(c.ID); got != "" {
			t.Fatalf("back %d: %q", i, got)
		}
	}
	r.open("after three changes")
	// The units restart SSH too.
	for name, text := range sshUnitTexts() {
		if strings.Contains(text, "restart ssh.service; }") && !strings.Contains(text, "reset-failed ssh.service; /usr/bin/systemctl ") {
			t.Errorf("%s restarts without a reset of the start counter:\n%s", name, text)
		}
	}
}
