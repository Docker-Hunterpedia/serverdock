package hostroot

import (
	"errors"
	"os"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

func TestOnRefusesAPanelsServer(t *testing.T) {
	g, put := machine(t)
	_ = os.Remove(g.p(LevelFile))
	put(PanelUnit, "[Service]\n", 0o644)
	for _, err := range []error{g.On(LevelCare), g.Install()} {
		if !errors.Is(err, ErrOwnPanel) {
			t.Errorf("%v", err)
		}
	}
	if _, err := os.Lstat(g.p(LevelFile)); err == nil {
		t.Error("a level was written")
	}
}

// Off lasts: the installer does not undo it, and only On removes it.
func TestOffLasts(t *testing.T) {
	g, _ := machine(t)
	if err := g.Off(); err != nil {
		t.Fatal(err)
	}
	if reason(g.Check("ping")) != hostjob.ReasonConsoleOff {
		t.Fatal("not off")
	}
	if err := g.Install(); !errors.Is(err, ErrOff) || reason(g.Check("ping")) != hostjob.ReasonConsoleOff {
		t.Errorf("%v", err)
	}
	if err := g.On(LevelUpdates); err != nil {
		t.Fatal(err)
	}
	if level, err := g.Level(); err != nil || level != LevelUpdates {
		t.Errorf("%q %v", level, err)
	}
}

// The installer's --host updates lowers care, and gives the level to the panel of now.
func TestInstallSetsUpdatesForThisPanel(t *testing.T) {
	g, put := machine(t)
	if err := g.Install(); err != nil {
		t.Fatal(err)
	}
	if level, _ := g.Level(); level != LevelUpdates {
		t.Errorf("%q", level)
	}
	put(EnvFile, "SERVERDOCK_AGENT_FLAGS=--ca-fingerprint "+fpB+"\n", 0o644)
	if reason(g.Check("ping")) != hostjob.ReasonLevel {
		t.Error("another panel got the level")
	}
	if err := g.On(LevelCare); err != nil {
		t.Fatal(err)
	}
	if _, given, _ := g.Chosen(); given != fpB {
		t.Errorf("%s", given)
	}
	if err := g.On("all"); err == nil {
		t.Error("an unknown level was written")
	}
}

func TestOnWithoutAPanel(t *testing.T) {
	g, _ := machine(t)
	_ = os.Remove(g.p(EnvFile))
	if err := g.On(LevelUpdates); err == nil {
		t.Error("on without a panel")
	}
}
