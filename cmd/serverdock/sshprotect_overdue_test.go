package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// killedAtSaved leaves a change that nothing will ever end by itself: no timer is armed.
func (r *sshRig) killedAtSaved() hostjob.SSHChange {
	r.t.Helper()
	r.env.Hook = func(step string) error {
		if step == "ssh-saved" {
			return errors.New("killed")
		}
		return nil
	}
	if got := r.set("off", "own"); got == "" {
		r.t.Fatal("not killed")
	}
	r.env.Hook = nil
	c, waiting := r.change()
	if !waiting {
		r.t.Fatal("nothing waits")
	}
	return c
}

// armed is what upgrade, install and uninstall ask.
func armed(r *sshRig) bool {
	_, text := r.env.Install.waitingChange(context.Background(), r.env.Install.sshGuard())
	return text != ""
}

// Upgrade, uninstall and every job end such a change themselves: nobody has to open a page.
func TestSSHOverdueWithoutAPage(t *testing.T) {
	for name, do := range map[string]func(r *sshRig){
		"upgrade and uninstall": func(r *sshRig) {
			if armed(r) {
				r.t.Error("still refused")
			}
		},
		"a job": func(r *sshRig) {
			if got := r.set("off", "own"); got != "" {
				r.t.Errorf("the job: %q", got)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSSHRig(t)
			c := r.killedAtSaved()
			if !armed(r) {
				t.Fatal("a change that is not past its time was ended")
			}
			r.mono = c.Deadline + int64(sshOverdue) + 1
			do(r)
		})
	}
	// A record that cannot be read waits for nothing: going back is the safe side.
	t.Run("an unreadable record", func(t *testing.T) {
		r := newSSHRig(t)
		r.killedAtSaved()
		r.shell.file(hostjob.SSHChangeFile, "{", 0o640)
		if armed(r) {
			t.Error("still refused")
		}
		r.open("after it")
	})
}

// A `ssh reset` that got in while a change waited for the lock is not overruled.
func TestSSHMarkerIsReadUnderTheLock(t *testing.T) {
	r := newSSHRig(t)
	unlock, err := r.env.sshGuard().lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan string)
	go func() { got <- r.set("off", "own") }()
	time.Sleep(500 * time.Millisecond)
	r.shell.file(hostjob.SSHOffMarker, "x\n", 0o644)
	unlock()
	if reason := <-got; reason != hostjob.ReasonSSHConsole {
		t.Errorf("set: %q, file %q", reason, r.ourFile())
	}
}

// The record must stay small enough to be read again: a change whose record cannot be read
// can never be kept.
func TestSSHRecordStaysReadable(t *testing.T) {
	var many []hostjob.SSHProver
	for a := range 100 {
		p := hostjob.SSHProver{Account: fmt.Sprintf("account-%026d", a)}
		for k := range 200 {
			p.Fingerprints = append(p.Fingerprints, fmt.Sprintf("SHA256:%043d", k))
		}
		many = append(many, p)
	}
	before := make([]int, 1000)
	for i := range before {
		before[i] = 4_000_000 + i
	}
	b, err := json.Marshal(hostjob.SSHChange{Provers: capProvers(many), Before: before, Session: fmt.Sprintf("%064d", 1)})
	if err != nil || len(b) > hostjob.MaxSSHFile-1024 {
		t.Errorf("%d bytes of %d", len(b), hostjob.MaxSSHFile)
	}
	if got := capProvers(many[:1]); len(got) != 1 || len(got[0].Fingerprints) != 200 {
		t.Errorf("a short list was cut: %d", len(got[0].Fingerprints))
	}
}
