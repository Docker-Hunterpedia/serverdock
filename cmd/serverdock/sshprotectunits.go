package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// The way back (plan 0060 D3) and the console's commands (D7). The units run no ServerDock
// program. Going back is a rename, which a full disk cannot stop; when it fails all the
// same, ServerDock's file is removed: open, not closed.

const sshUnitDir = "/etc/systemd/system/"

// sshRestoreScript is constant text: no value goes into it.
const sshRestoreScript = "if [ -e " + hostjob.SSHOldFile + " ]; then /bin/mv -T " + hostjob.SSHOldFile + " " + hostjob.SSHDropIn +
	" || exit 1; fi; /bin/rm -rf " + hostjob.SSHPendingDir + " || true"

// sshLoadScript is sshGuard.load for a unit: constant text, the flag is ours.
func sshLoadScript(flag string) string {
	return "if /usr/bin/systemctl -q is-active ssh.socket; then ! /usr/bin/systemctl -q is-active ssh.service || " +
		"{ /usr/sbin/sshd -t && /usr/bin/systemctl " + flag + "restart ssh.service; }; " +
		"else /usr/bin/systemctl " + flag + "try-reload-or-restart ssh.service; fi"
}

func sshUnitTexts() map[string]string {
	return map[string]string{
		hostjob.SSHRestoreUnit: unitHeader + `
[Unit]
Description=ServerDock: put the old SSH settings back
DefaultDependencies=no
RequiresMountsFor=/etc/ssh
After=local-fs.target
Before=ssh.service ssh.socket shutdown.target
Conflicts=shutdown.target
ConditionPathExists=|` + hostjob.SSHOldFile + `
ConditionPathExists=|` + hostjob.SSHPendingDir + `
OnFailure=` + hostjob.SSHOpenUnit + `
StartLimitIntervalSec=0

[Service]
Type=oneshot
UMask=0077
ExecStart=/usr/bin/flock -w 30 ` + hostjob.SSHLockPath + ` /bin/sh -c '` + sshRestoreScript + `'

[Install]
WantedBy=sysinit.target
`,
		hostjob.SSHUndoUnit: unitHeader + `
[Unit]
Description=ServerDock: load the old SSH settings
Requires=` + hostjob.SSHRestoreUnit + `
After=` + hostjob.SSHRestoreUnit + ` ssh.service
StartLimitIntervalSec=0

[Service]
Type=oneshot
ExecStart=/bin/sh -c '` + sshLoadScript("") + `'
`,
		hostjob.SSHOpenUnit: unitHeader + `
[Unit]
Description=ServerDock: remove its SSH settings, the old ones could not be put back
After=ssh.service

[Service]
Type=oneshot
ExecStart=/bin/rm -f ` + hostjob.SSHDropIn + ` ` + hostjob.SSHOldFile + `
ExecStart=-/bin/rm -rf ` + hostjob.SSHPendingDir + `
ExecStart=-/bin/sh -c '` + sshLoadScript("--no-block ") + `'
`,
	}
}

// foreignUnit names a unit file of ours that somebody else wrote, or "".
func (g sshGuard) foreignUnit() string {
	for name := range sshUnitTexts() {
		if exists, ours := g.e.ourUnitFile(sshUnitDir + name); exists && !ours {
			return sshUnitDir + name
		}
	}
	return ""
}

// writeUnits writes the files whose text differs, reloads systemd when one did, and enables
// the boot unit. The caller has seen that none is foreign.
func (g sshGuard) writeUnits(ctx context.Context) error {
	changed := false
	if err := os.MkdirAll(g.e.p(sshUnitDir), 0o755); err != nil {
		return err
	}
	for name, text := range sshUnitTexts() {
		if b, err := readCapped(g.e.p(sshUnitDir+name), 8<<10); err == nil && string(b) == text {
			continue
		}
		if err := g.writeSSHFile(sshUnitDir+name, []byte(text), 0o644, -1); err != nil {
			return err
		}
		changed = true
	}
	if changed {
		if _, err := g.run(ctx, "systemctl", "daemon-reload"); err != nil {
			return err
		}
	}
	_, err := g.run(ctx, "systemctl", "enable", hostjob.SSHRestoreUnit)
	return err
}

// refreshSSHUnits writes the units again when this version's text differs and they are ours.
func (e *installEnv) refreshSSHUnits(ctx context.Context) {
	g := e.sshGuard()
	if exists, ours := e.ourUnitFile(sshUnitDir + hostjob.SSHRestoreUnit); !exists || !ours || g.foreignUnit() != "" {
		return
	}
	if err := g.writeUnits(ctx); err != nil {
		e.say("Note: the units of SSH protection could not be written again: %v", err)
	}
}

// sshLeft says whether something of SSH protection is on the server.
func (e *installEnv) sshLeft() bool {
	for _, p := range []string{hostjob.SSHDropIn, hostjob.SSHOldFile, hostjob.SSHStateDir, hostjob.SSHOffMarker} {
		if _, err := os.Lstat(e.p(p)); err == nil {
			return true
		}
	}
	exists, ours := e.ourUnitFile(sshUnitDir + hostjob.SSHRestoreUnit)
	return exists && ours
}

// errSSHNotLoaded: the files are removed, and SSH does not run with what is left.
var errSSHNotLoaded = errors.New("ServerDock's settings are removed from the files, but SSH did not load them")

// errSSHOff: the files are removed, and SSH is turned off on this server.
var errSSHOff = errors.New("ServerDock's settings are removed. SSH is turned off on this server, and ServerDock did not turn it on")

// reset takes ServerDock's settings of SSH away and ends a change that waits. It needs no
// free space. had says a file of ours was there.
//
// console is `serverdock ssh reset`, the way back in: it loads SSH whatever it finds, starts
// an SSH that should run, and answers for it. Uninstall only loads, and only what it changed:
// it starts nothing.
func (g sshGuard) reset(ctx context.Context, console bool) (had bool, err error) {
	unlock, err := g.lock(ctx)
	if err != nil {
		return false, errors.New("another change of SSH holds its lock; try again")
	}
	defer unlock()
	c, waiting, err := hostjob.ReadSSHChange(g.fsys(), g.bootID())
	waiting = waiting && err == nil
	recorded := hostjob.ReadSSHLast(g.fsys()).Active
	if waiting {
		recorded = c.Active
	}
	// Only files that ServerDock wrote.
	for _, p := range []string{hostjob.SSHDropIn, hostjob.SSHOldFile} {
		b, _, exists, ours := g.file(p)
		if !exists {
			continue
		}
		if !ours && !strings.HasPrefix(string(b), "# Written by ServerDock") {
			head, err := readCapped(g.e.p(p), 4<<10)
			if err != nil || !strings.HasPrefix(string(head), "# Written by ServerDock") {
				g.e.say("Note: %s was not written by ServerDock, so it stays.", p)
				continue
			}
		}
		if err := g.removeFile(p); err != nil {
			return had, err
		}
		had = true
	}
	g.removePending()
	g.stopTimer(ctx)
	// The way back may be waiting for the lock: from here on systemd is asked without it.
	unlock()
	if console {
		err = g.bringUp(ctx, waiting, recorded)
	} else if had && g.load(ctx) != nil {
		err = errSSHNotLoaded
	}
	if err != nil {
		return had, err // what failed stays shown, and last.json says what ran
	}
	if err := removeIfExists(g.e.p(hostjob.SSHLastFile)); err != nil {
		return had, err
	}
	g.clearNotice(ctx)
	return had, nil
}

func (g sshGuard) unitSays(ctx context.Context, verb, unit string) string {
	lines, _ := g.run(ctx, "systemctl", verb, unit)
	if len(lines) == 0 {
		return ""
	}
	return strings.TrimSpace(lines[0])
}

// bringUp has SSH read its files and says whether it then answers. It starts what is enabled
// and what a change that waits or a failure has stopped, never a unit that was turned off.
func (g sshGuard) bringUp(ctx context.Context, waiting bool, recorded []string) error {
	loadErr := g.load(ctx)
	listening := func() []string {
		if l := g.listens(ctx, g.active(ctx)); len(l) > 0 {
			return l
		}
		return places(g.sshdListen(ctx))
	}
	var start []string
	for _, u := range hostjob.SSHUnits {
		ran := slices.Contains(recorded, u)
		if waiting && ran || g.unitSays(ctx, "is-enabled", u) == "enabled" || ran && g.unitSays(ctx, "is-failed", u) == "failed" {
			start = append(start, u)
		}
	}
	if len(start) == 0 && len(g.active(ctx)) == 0 {
		return errSSHOff
	}
	if len(start) > 0 {
		_, _ = g.run(ctx, append([]string{"systemctl", "reset-failed"}, start...)...)
		if _, err := g.run(ctx, append([]string{"systemctl", "start"}, start...)...); err != nil {
			g.e.say("Note: %s could not be started: %v", strings.Join(start, " "), err)
		}
	}
	if loadErr != nil || !g.healthy(ctx, start, listening()) {
		return errSSHNotLoaded
	}
	return nil
}

// removeSSH is uninstall's part: the settings, the units, the state and the marker.
func (e *installEnv) removeSSH(ctx context.Context) error {
	g := e.sshGuard()
	_, _, _, ours := g.file(hostjob.SSHDropIn)
	had, err := g.reset(ctx, false)
	notLoaded := errors.Is(err, errSSHNotLoaded)
	if err != nil && !notLoaded {
		return err
	}
	if exists, mine := e.ourUnitFile(sshUnitDir + hostjob.SSHRestoreUnit); exists && mine {
		if _, err := g.run(ctx, "systemctl", "disable", hostjob.SSHRestoreUnit); err != nil {
			return err
		}
	}
	for name := range sshUnitTexts() {
		if exists, mine := e.ourUnitFile(sshUnitDir + name); exists && mine {
			if err := os.Remove(e.p(sshUnitDir + name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	if err := e.removeTree(hostjob.SSHStateDir); err != nil {
		return err
	}
	if err := removeIfExists(e.p(hostjob.SSHOffMarker)); err != nil {
		return err
	}
	switch {
	case notLoaded:
		e.say("Note: ServerDock's SSH settings are removed, but SSH did not load that. Run: sudo systemctl restart ssh")
	case had && ours:
		e.say("Password sign-in follows the server's own setting again, and so does root's sign-in.")
	}
	_, err = g.run(ctx, "systemctl", "daemon-reload")
	return err
}

// changeArmed says a change of the server's protection waits for Keep: upgrade and uninstall
// do not start then. One that is past its time goes back first, so that "it goes back by
// itself" is true.
func (e *installEnv) changeArmed() bool {
	e.sshGuard().overdue(context.Background())
	return checks.HostChangeArmed(checks.OSFS{Root: e.Root})
}

const textChangeWaits = "A change of the server's protection waits for Keep in the dashboard. It goes back by itself within a few minutes; run this again then. Nothing was changed."

const sshOffText = "# Written by `serverdock ssh reset`.\n" +
	"# The dashboard cannot change SSH's sign-in.\n" +
	"# Allow it again with: sudo serverdock ssh enable\n"

func sshMain(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 || args[0] != "reset" && args[0] != "enable" {
		_, _ = io.WriteString(stderr, "usage: serverdock ssh reset|enable\n")
		return 2
	}
	env, err := realInstallEnv(stdout, installOpts{})
	if err != nil {
		_, _ = io.WriteString(stderr, "serverdock ssh: "+err.Error()+"\n")
		return 1
	}
	ctx, stop := signalContext()
	defer stop()
	return runSSHCmd(ctx, env, args[0])
}

func runSSHCmd(ctx context.Context, e *installEnv, verb string) int {
	if e.EUID != e.RootUID {
		e.say("serverdock ssh: it must run as root. Run: sudo serverdock ssh %s. Nothing was changed.", verb)
		return 1
	}
	if verb == "enable" {
		if err := removeIfExists(e.p(hostjob.SSHOffMarker)); err != nil {
			e.say("serverdock ssh: the marker could not be removed: %v", err)
			return 1
		}
		e.say("The dashboard may change SSH's sign-in again. Nothing was changed.")
		return 0
	}
	// The marker first: nothing may change SSH while it is reset. A full disk does not stop
	// the reset.
	markErr := e.writeMarker(hostjob.SSHOffMarker, sshOffText)
	switch _, err := e.sshGuard().reset(ctx, true); {
	case errors.Is(err, errSSHNotLoaded):
		e.say("serverdock ssh: %v. Do this before you close this console: sudo systemctl restart ssh (and if that fails: sudo sshd -t).", err)
		return 1
	case errors.Is(err, errSSHOff):
		e.say("serverdock ssh: %v. To turn it on: sudo systemctl enable --now ssh", err)
		return 1
	case err != nil:
		e.say("serverdock ssh: %v. By hand: sudo rm %s && sudo systemctl restart ssh", err, hostjob.SSHDropIn)
		return 1
	}
	e.say("ServerDock's SSH settings are removed: password and root sign-in follow the server's own settings again.")
	if markErr != nil {
		e.say("The marker could not be written (%v), so the dashboard can change SSH again.", markErr)
		return 1
	}
	e.say("The dashboard cannot change them. Allow it again with: sudo serverdock ssh enable")
	return 0
}
