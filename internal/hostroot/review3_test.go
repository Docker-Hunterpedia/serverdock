package hostroot

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

// A failed ping at the start can also mean "busy": an older ".old" is not put back for it
// (review 3, finding 1).
func TestOldBelowTheLowestIsNeverPutBack(t *testing.T) {
	for _, how := range []string{"the floor was not written", "the floor was written"} {
		p := newPublished(t)
		p.publish("0.6.0", "0.5.0", "six", p.key)
		if err := p.install(); err != nil {
			t.Fatal(err)
		}
		p.publish("0.7.0", "0.5.0", "seven", p.key)
		p.u.Hook = cutAt("renamed")
		if err := p.install(); err == nil {
			t.Fatal("not cut")
		}
		p.u.Hook = nil
		if how == "the floor was written" {
			p.put(FloorFile, "0.7.0\n", 0o644)
		}
		p.u.MinVersion = "0.7.0" // helper.update of the program in place
		p.publish("0.9.0", "0.5.0", "mute", p.key)
		p.u.Ping = func(context.Context) error { return errors.New("busy") }
		if err := p.install(); err == nil || p.installed() != "seven" {
			t.Errorf("%s: %v %q", how, err, p.installed())
		}
	}
}

// A ".old" whose version cannot be asked is not put back either; one that is new enough is,
// when the installer repairs a broken program.
func TestOldIsJudgedByItsVersion(t *testing.T) {
	for _, readable := range []bool{true, false} {
		p := newPublished(t)
		p.publish("0.6.0", "0.5.0", "six", p.key)
		if err := p.install(); err != nil {
			t.Fatal(err)
		}
		p.publish("0.7.0", "0.5.0", "mute-seven", p.key)
		p.u.Hook = cutAt("renamed")
		_ = p.install()
		p.u.Hook = nil
		if !readable {
			if err := os.WriteFile(p.gate.p(ProgramPath)+".old", []byte("garbage"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		p.publish("0.9.0", "0.5.0", "mute-nine", p.key)
		p.answersUnlessMute()
		err := p.install()
		want := map[bool]string{true: "six", false: "mute-seven"}[readable]
		if err == nil || p.installed() != want {
			t.Errorf("readable %v: %v %q", readable, err, p.installed())
		}
	}
}

// A first install that was cut after the rename may have left a program that works: it is
// asked, and kept when the next one does not answer (review 3, finding 2).
func TestCutFirstInstallKeepsAProgramThatAnswers(t *testing.T) {
	p := newPublished(t)
	p.answersUnlessMute()
	p.publish("0.6.0", "0.5.0", "six", p.key)
	p.u.Hook = cutAt("renamed")
	if err := p.install(); err == nil {
		t.Fatal("not cut")
	}
	p.u.Hook = nil
	p.publish("0.7.0", "0.5.0", "mute", p.key)
	if err := p.install(); err == nil || p.installed() != "six" || !strings.Contains(err.Error(), "old one is back") {
		t.Errorf("%v %q", err, p.installed())
	}
}
