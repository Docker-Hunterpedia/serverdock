package hostroot

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// answersUnlessMute is a ping that judges the program in place.
func (p *published) answersUnlessMute() {
	p.u.Ping = func(context.Context) error {
		if strings.HasPrefix(p.installed(), "mute") {
			return errors.New("no answer")
		}
		return nil
	}
}

func cutAt(at string) func(string) error {
	return func(step string) error {
		if step == at {
			return errors.New("cut")
		}
		return nil
	}
}

// A ".old" left by a cut run of a program that does answer is not the one to go back to
// (review 2, R1).
func TestStaleOldIsNotBroughtBack(t *testing.T) {
	for _, how := range []string{"cut at renamed", "the second sync fails"} {
		p := newPublished(t)
		p.answersUnlessMute()
		p.publish("0.6.0", "0.5.0", "six", p.key)
		if err := p.install(); err != nil {
			t.Fatal(err)
		}
		p.publish("0.7.0", "0.5.0", "seven", p.key)
		real := syncDir
		if how == "cut at renamed" {
			p.u.Hook = cutAt("renamed")
		} else {
			syncs := 0
			syncDir = func(d string) error {
				if syncs++; syncs == 2 {
					return errors.New("no sync")
				}
				return real(d)
			}
		}
		err := p.install()
		syncDir = real
		if err == nil || p.installed() != "seven" {
			t.Fatalf("%s: %v %q", how, err, p.installed())
		}
		p.u.Hook = nil
		p.publish("0.9.0", "0.5.0", "mute", p.key)
		if err := p.install(); err == nil || p.installed() != "seven" {
			t.Errorf("%s: %v %q", how, err, p.installed())
		}
		if _, err := os.Lstat(p.gate.p(ProgramPath) + ".old"); err == nil {
			t.Errorf("%s: .old stays", how)
		}
	}
}

// A first install that was cut left a program that never answered: nothing to put back.
func TestCutFirstInstallLeavesNothingToPutBack(t *testing.T) {
	p := newPublished(t)
	p.answersUnlessMute()
	p.publish("0.6.0", "0.5.0", "mute-first", p.key)
	p.u.Hook = cutAt("renamed")
	if err := p.install(); err == nil {
		t.Fatal("not cut")
	}
	p.u.Hook = nil
	err := p.install()
	if err == nil || p.installed() != "" || strings.Contains(err.Error(), "old one is back") {
		t.Errorf("%v %q", err, p.installed())
	}
}

// The new program says what it is, and that must be what was signed (review 2, R3).
func TestNewProgramMustBeWhatWasSigned(t *testing.T) {
	for name, stamp := range map[string]Stamp{
		"another version": {"0.6.0", "linux", "amd64"}, "no version": {"dev", "linux", "amd64"},
		"another system": {"0.7.0", "darwin", "amd64"}, "another architecture": {"0.7.0", "linux", "arm64"},
	} {
		p := newPublished(t)
		p.publish("0.7.0", "0.5.0", "bad", p.key)
		p.u.SelfCheck = func(context.Context, string) (Stamp, error) { return stamp, nil }
		if err := p.install(); err == nil || p.installed() != "" || p.u.floor() != "" {
			t.Errorf("%s: %v %q", name, err, p.installed())
		}
	}
}

func TestSelfCheckReadsTheStamp(t *testing.T) {
	script := func(body string) string {
		path := t.TempDir() + "/p"
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	got, err := SelfCheck(context.Background(), script(`echo "0.7.0 linux amd64"`))
	if err != nil || got != (Stamp{"0.7.0", "linux", "amd64"}) {
		t.Errorf("%+v %v", got, err)
	}
	for _, body := range []string{"echo 0.7.0", "true", "yes 0123456789 | head -c 100000", `echo "0.7.0 linux amd64"; exit 1`} {
		if _, err := SelfCheck(context.Background(), script(body)); err == nil {
			t.Errorf("%q passed", body)
		}
	}
}

// The floor is written before ".old" goes, and a failure says the new program is in place.
func TestFloorThatCannotBeWritten(t *testing.T) {
	p := newPublished(t)
	p.publish("0.6.0", "0.5.0", "good", p.key)
	if err := p.install(); err != nil {
		t.Fatal(err)
	}
	p.publish("0.7.0", "0.5.0", "next", p.key)
	real := syncDir
	t.Cleanup(func() { syncDir = real })
	syncDir = func(d string) error {
		if d == p.gate.p("/etc/serverdock-agent") {
			return errors.New("disk full")
		}
		return real(d)
	}
	err := p.install()
	if err == nil || !strings.Contains(err.Error(), "new program is in place") || p.installed() != "next" {
		t.Errorf("%v %q", err, p.installed())
	}
	if _, err := os.Lstat(p.gate.p(ProgramPath) + ".old"); err != nil {
		t.Error(".old was removed before the floor was written")
	}
}

// One dropped or busy connection does not undo an update.
func TestPingSocketsTriesAgain(t *testing.T) {
	old := pingPause
	pingPause = time.Millisecond
	t.Cleanup(func() { pingPause = old })
	serve := func(drop int, reason string) string {
		path := t.TempDir() + "/s"
		l, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		go func() {
			for n := 1; ; n++ {
				c, err := l.Accept()
				if err != nil {
					return
				}
				_, _ = hostjob.ReadRequest(c)
				switch {
				case n > drop:
					hostjob.NewAnswer(c).Result(hostjob.Result{State: hostjob.StateSucceeded})
				case reason != "":
					hostjob.NewAnswer(c).Result(hostjob.Result{State: hostjob.StateRefused, Reason: reason})
				}
				c.Close()
			}
		}()
		return path
	}
	for _, reason := range []string{"", hostjob.ReasonBusy} {
		if err := PingSockets(context.Background(), serve(2, reason)); err != nil {
			t.Errorf("%q: %v", reason, err)
		}
		if err := PingSockets(context.Background(), serve(3, reason)); err == nil {
			t.Errorf("%q: asked more than three times", reason)
		}
	}
}
