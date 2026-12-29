package hostroot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostbase"
)

// The user the read helper becomes, and taking the helper off a server (plan 0062 D4).

const (
	passwdFile = "/etc/passwd"
	// The account as ServerDock makes it, on the panel's server too.
	journalComment = "ServerDock journal reader"
	journalHome    = "/nonexistent"
	journalShell   = "/usr/sbin/nologin"
	// readUnits are the read helpers that may still run when the user is removed.
	readUnits = "serverdock-host-read@*.service"
)

// run runs one program of the system; Gate.Run replaces it in a test.
func (g Gate) run(ctx context.Context, name string, args ...string) error {
	if g.Run != nil {
		return g.Run(ctx, name, args...)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env, cmd.Dir = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}, "/"
	cmd.WaitDelay = 5 * time.Second
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w %.200s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// journalUser says whether there is an account of that name, and whether it is the one
// ServerDock makes.
func (g Gate) journalUser() (there, ours bool, err error) {
	b, err := os.ReadFile(g.p(passwdFile))
	if err != nil {
		return false, false, err
	}
	for line := range strings.Lines(string(b)) {
		f := strings.Split(strings.TrimSuffix(line, "\n"), ":")
		if len(f) == 7 && f[0] == hostbase.JournalUser {
			gid, err := g.journalGroup()
			return true, err == nil && f[2] != "0" && f[3] == gid && f[4] == journalComment && f[5] == journalHome && f[6] == journalShell, nil
		}
	}
	return false, false, nil
}

// journalGroup is the number of the group systemd-journal.
func (g Gate) journalGroup() (string, error) {
	b, err := os.ReadFile(g.p(groupFile))
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(b)) {
		if gr := strings.Split(line, ":"); len(gr) >= 3 && gr[0] == hostbase.JournalGroup && gr[2] != "0" {
			return gr[2], nil
		}
	}
	return "", errors.New("the group " + hostbase.JournalGroup + " does not exist")
}

// EnsureJournalUser makes the user, with only the group systemd-journal. An account of that
// name that ServerDock did not make is refused.
func (g Gate) EnsureJournalUser(ctx context.Context) error {
	there, ours, err := g.journalUser()
	switch {
	case err != nil:
		return err
	case there && ours:
		return nil
	case there:
		return fmt.Errorf("the user %s exists and ServerDock did not make it", hostbase.JournalUser)
	}
	return g.run(ctx, "useradd", "--system", "--gid", hostbase.JournalGroup, "--no-create-home",
		"--home-dir", journalHome, "--shell", journalShell, "--comment", journalComment, hostbase.JournalUser)
}

// RemoveJournalUser removes the user, when ServerDock made it. On a machine with a panel of
// its own the user belongs to that panel's buttons and stays.
func (g Gate) RemoveJournalUser(ctx context.Context) error {
	_, ours, err := g.journalUser()
	if err != nil || !ours || g.OwnPanel() {
		return err
	}
	// userdel refuses a user that has a process. No unit of that name is not a failure.
	_ = g.run(ctx, "systemctl", "stop", readUnits)
	return g.run(ctx, "userdel", hostbase.JournalUser)
}

// Uninstall takes the helper off this server. The sockets and the level go first, so that
// nothing is allowed from then on; `off` stays, and so does everything of the agent.
func (g Gate) Uninstall(ctx context.Context) error {
	// Before anything that can be held up: without a level everything is refused. A run that
	// installs could keep the lock for long.
	level := g.p(LevelFile)
	if err := os.Remove(level); err == nil {
		if err := syncDir(filepath.Dir(level)); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	dir := g.p(filepath.Dir(ProgramPath))
	if _, err := os.Lstat(dir); err == nil {
		unlock, err := lock(dir)
		if errors.Is(err, ErrBusy) {
			return fmt.Errorf("Nothing is allowed from now on, but the program is still there: run uninstall again in a few minutes: %w", err)
		}
		if err != nil {
			return err
		}
		defer unlock()
	}
	errs := []error{g.RemoveUnits(ctx)}
	for _, f := range []string{FloorFile, updateStamp, ProgramPath, ProgramPath + ".old"} {
		if err := os.Remove(g.p(f)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if errors.Join(errs...) == nil {
		stages, _ := filepath.Glob(dir + "/.stage*")
		for _, p := range stages {
			_ = os.RemoveAll(p)
		}
		_ = os.Remove(dir + "/.lock")
		if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	for _, d := range []string{g.p(filepath.Dir(FloorFile)), filepath.Dir(dir)} {
		if err := syncDir(d); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(append(errs, g.RemoveJournalUser(ctx))...)
}
