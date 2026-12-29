package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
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

// reset takes ServerDock's settings of SSH away and ends a change that waits. It needs no
// free space. running is what to start.
func (g sshGuard) reset(ctx context.Context) error {
	unlock, err := g.lock(ctx)
	if err != nil {
		return errors.New("another change of SSH holds its lock; try again")
	}
	defer unlock()
	g.stopTimer(ctx)
	running := hostjob.ReadSSHLast(g.fsys()).Active
	if c, waiting, err := hostjob.ReadSSHChange(g.fsys(), g.bootID()); err == nil && waiting {
		running = c.Active
	}
	had := false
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
			return err
		}
		had = true
	}
	g.removePending()
	if err := removeIfExists(g.e.p(hostjob.SSHLastFile)); err != nil {
		return err
	}
	if had {
		if err := g.load(ctx); err != nil {
			g.e.say("Note: SSH could not be reloaded. Run: sudo systemctl try-reload-or-restart ssh")
		}
		if len(running) > 0 {
			if _, err := g.run(ctx, append([]string{"systemctl", "start"}, running...)...); err != nil {
				g.e.say("Note: %s could not be started: %v", strings.Join(running, " "), err)
			}
		}
	}
	g.clearNotice(ctx)
	return nil
}

// removeSSH is uninstall's part: the settings, the units, the state and the marker.
func (e *installEnv) removeSSH(ctx context.Context) error {
	g := e.sshGuard()
	_, _, had, ours := g.file(hostjob.SSHDropIn)
	if err := g.reset(ctx); err != nil {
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
	if had && ours {
		e.say("Password sign-in follows the server's own setting again, and so does root's sign-in.")
	}
	_, err := g.run(ctx, "systemctl", "daemon-reload")
	return err
}

// changeArmed says a change of the server's protection waits for Keep: upgrade and uninstall
// do not start then.
func (e *installEnv) changeArmed() bool {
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
	if err := e.sshGuard().reset(ctx); err != nil {
		e.say("serverdock ssh: %v. By hand: sudo rm %s && sudo systemctl try-reload-or-restart ssh", err, hostjob.SSHDropIn)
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
