package hostroot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostbase"
)

const ourLine = "serverdock-journal:x:998:190:ServerDock journal reader:/nonexistent:/usr/sbin/nologin\n"

const groupLine = "systemd-journal:x:190:\n"

// commands records what would be run and does what useradd and userdel do to the file.
func commands(g Gate, put func(string, string, os.FileMode), ran *[]string) func(context.Context, string, ...string) error {
	return func(_ context.Context, name string, args ...string) error {
		*ran = append(*ran, name+" "+strings.Join(args, " "))
		switch name {
		case "useradd":
			put(passwdFile, ourLine, 0o644)
		case "userdel":
			put(passwdFile, "", 0o644)
		}
		return nil
	}
}

func TestJournalUser(t *testing.T) {
	g, put := machine(t)
	put(groupFile, groupLine, 0o644)
	var ran []string
	g.Run = commands(g, put, &ran)
	put(passwdFile, "root:x:0:0::/root:/bin/bash\n", 0o644)
	ctx := context.Background()
	for range 2 {
		if err := g.EnsureJournalUser(ctx); err != nil {
			t.Fatal(err)
		}
	}
	want := "useradd --system --gid " + hostbase.JournalGroup + " --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin --comment ServerDock journal reader " + hostbase.JournalUser
	if !slices.Equal(ran, []string{want}) {
		t.Errorf("%q", ran)
	}
	ran = nil
	if err := g.RemoveJournalUser(ctx); err != nil || len(ran) != 2 || ran[1] != "userdel "+hostbase.JournalUser {
		t.Errorf("%v %q", err, ran)
	}
}

// An account of that name that ServerDock did not make is neither used nor removed.
func TestForeignJournalUser(t *testing.T) {
	for _, line := range []string{
		"serverdock-journal:x:0:0:ServerDock journal reader:/nonexistent:/usr/sbin/nologin\n",
		"serverdock-journal:x:1001:1001:Bob:/home/bob:/bin/bash\n",
		"serverdock-journal:x:998:190:ServerDock journal reader:/nonexistent:/bin/sh\n",
		// Moved to another group since it was made (review 3).
		"serverdock-journal:x:998:27:ServerDock journal reader:/nonexistent:/usr/sbin/nologin\n",
	} {
		g, put := machine(t)
		put(groupFile, groupLine, 0o644)
		var ran []string
		g.Run = commands(g, put, &ran)
		put(passwdFile, line, 0o644)
		if err := g.EnsureJournalUser(context.Background()); err == nil {
			t.Errorf("%q was used", line)
		}
		if err := g.RemoveJournalUser(context.Background()); err != nil || len(ran) != 0 {
			t.Errorf("%q: %v %q", line, err, ran)
		}
	}
}

func TestUninstall(t *testing.T) {
	g, put := machine(t)
	put(groupFile, groupLine, 0o644)
	var ran []string
	g.Run = commands(g, put, &ran)
	put(passwdFile, ourLine, 0o644)
	gone := []string{LevelFile, FloorFile, updateStamp, ProgramPath, ProgramPath + ".old", filepath.Dir(ProgramPath) + "/.lock"}
	for _, f := range gone {
		put(f, "x\n", 0o644)
	}
	put(OffMarker, "off\n", 0o644)
	if err := g.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, f := range gone {
		if g.there(f) {
			t.Errorf("%s stays", f)
		}
	}
	// `off` lasts over a later install; the agent's own files are not touched.
	if !g.there(OffMarker) || !g.there(EnvFile) || g.there(filepath.Dir(ProgramPath)) {
		t.Error("off, agent.env or the program's folder")
	}
	if !slices.Contains(ran, "userdel "+hostbase.JournalUser) {
		t.Errorf("%q", ran)
	}
	// Again, with nothing there.
	if err := g.Uninstall(context.Background()); err != nil {
		t.Error(err)
	}
}

// Uninstall does not pull the program away from a run that is installing it.
func TestUninstallWhileInstalling(t *testing.T) {
	g, put := machine(t)
	put(groupFile, groupLine, 0o644)
	put(ProgramPath, "x", 0o755)
	unlock, err := lock(g.p(filepath.Dir(ProgramPath)))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	err = g.Uninstall(context.Background())
	if !errors.Is(err, ErrBusy) || !g.there(ProgramPath) {
		t.Errorf("%v", err)
	}
	// Whatever keeps the program, nothing is allowed from now on (review 3, finding 3).
	if g.there(LevelFile) || !strings.Contains(err.Error(), "Nothing is allowed from now on") {
		t.Errorf("%v", err)
	}
}

// A panel's own server uses the same user for its own helper: it is left alone there.
func TestJournalUserOfAPanelIsLeftAlone(t *testing.T) {
	g, put := machine(t)
	put(groupFile, groupLine, 0o644)
	var ran []string
	g.Run = commands(g, put, &ran)
	put(passwdFile, ourLine, 0o644)
	put(PanelUnit, "x", 0o644)
	ctx := context.Background()
	if err := errors.Join(g.RemoveJournalUser(ctx), g.Uninstall(ctx)); err != nil || len(ran) != 0 {
		t.Errorf("%v %q", err, ran)
	}
}
