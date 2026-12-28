package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
)

// The units of the server buttons (plan 0049 D1, D13): two sockets that systemd holds, each
// starting one process per connection, and the user the read helper becomes. As for the
// other units, a file without unitHeader belongs to the admin and is never replaced or removed.

const (
	hostReadService = "serverdock-host-read@.service"
	hostJobService  = "serverdock-host-job@.service"
	// hostReadInstances are the read helpers that may still run when the user is removed.
	hostReadInstances = "serverdock-host-read@*.service"

	journalComment = "ServerDock journal reader"
	journalHome    = "/nonexistent"
	journalShell   = "/usr/sbin/nologin"

	// maxUpdateState is update.json as root reads it.
	maxUpdateState = 64 << 10
)

const hostJobsOffText = "# Written by `serverdock host-jobs disable` or --no-host-jobs.\n" +
	"# Server buttons are turned off on this server.\n" +
	"# Turn them on with: sudo serverdock host-jobs enable\n"

const hostShellOffText = "# Written by `serverdock host-shell disable`.\n" +
	"# The panel cannot turn the shell on the server on again.\n" +
	"# Turn it on with: sudo serverdock host-shell enable --user NAME\n"

func hostSocketText(what, path, max string) string {
	return unitHeader + `
[Unit]
Description=ServerDock: ` + what + ` (server buttons)

[Socket]
ListenStream=` + path + `
SocketUser=root
SocketGroup=` + serviceUser + `
SocketMode=0660
RemoveOnStop=yes
Accept=yes
MaxConnections=` + max + `

[Install]
WantedBy=sockets.target
`
}

func hostHelperText(what, command, rest string) string {
	return unitHeader + `
[Unit]
Description=ServerDock: ` + what + `
CollectMode=inactive-or-failed

[Service]
ExecStart=` + instWrapper + ` ` + command + `
StandardInput=socket
StandardOutput=journal
StandardError=journal
` + rest
}

// hostJobUnits are the four unit texts by name.
func hostJobUnits() map[string]string {
	return map[string]string{
		checks.HostReadSocketName: hostSocketText("reading the server's services and logs", checks.HostReadSocket, "4"),
		checks.HostJobSocketName:  hostSocketText("jobs on the server", checks.HostJobSocket, "2"),
		hostReadService: hostHelperText("one read of the server", "host-read",
			"Environment=HOME=/nonexistent\nRuntimeMaxSec=1min\nMemoryMax=128M\n"),
		// No memory limit: killing dpkg or the installer halfway is worse than waiting.
		hostJobService: hostHelperText("one job on the server", "host-job",
			"Environment=HOME=/root LC_ALL=C PATH="+hostEnvPath+"\nRuntimeMaxSec=2h\nPrivateTmp=yes\nUMask=0077\n"),
	}
}

func (e *installEnv) hostJobsMarker() bool {
	_, err := os.Lstat(e.p(checks.HostJobsOffMarker))
	return err == nil
}

// hostJobFiles says whether one of the four files is ours, and which one is not.
func (e *installEnv) hostJobFiles() (ours bool, foreign string) {
	for name := range hostJobUnits() {
		abs := checks.HostJobsUnitPath(name)
		switch exists, mine := e.ourUnitFile(abs); {
		case exists && mine:
			ours = true
		case exists:
			foreign = abs
		}
	}
	return ours, foreign
}

// writeHostJobUnits writes the files whose text differs and returns their names. The caller
// has seen that none is foreign.
func (e *installEnv) writeHostJobUnits() (changed []string, err error) {
	for name, text := range hostJobUnits() {
		abs := checks.HostJobsUnitPath(name)
		if b, rerr := readCapped(e.p(abs), 4<<10); rerr == nil && string(b) == text {
			continue
		}
		if err := e.writeSystemFile(abs, []byte(text), 0o644); err != nil {
			return changed, err
		}
		changed = append(changed, name)
	}
	slices.Sort(changed)
	return changed, nil
}

// writeMarker writes one of root's "turned off at the console" files.
func (e *installEnv) writeMarker(abs, text string) error {
	// 0755 whatever the umask: the panel reads the marker.
	if err := e.mkdirRoot(instEtc, 0o755); err != nil {
		return err
	}
	return e.writeSystemFile(abs, []byte(text), 0o644)
}

// journalUserOurs says the account is the one ServerDock makes.
func (e *installEnv) journalUserOurs() bool {
	ours := false
	_ = e.readColonFile("/etc/passwd", 7, func(f []string) {
		if f[0] == checks.JournalUser {
			ours = f[2] != "0" && f[4] == journalComment && f[5] == journalHome && f[6] == journalShell
		}
	})
	return ours
}

// ensureJournalUser creates the read helper's user, with only the group systemd-journal.
func (e *installEnv) ensureJournalUser(ctx context.Context) error {
	if _, ok, err := e.LookupUser(checks.JournalUser); err != nil {
		return err
	} else if ok {
		if !e.journalUserOurs() {
			return fmt.Errorf("the user %s exists and ServerDock did not make it", checks.JournalUser)
		}
		return nil
	}
	e.logf("useradd %s", checks.JournalUser)
	out, err := e.run(ctx, limitProgram, "useradd", "--system", "--gid", checks.JournalGroup, "--no-create-home",
		"--home-dir", journalHome, "--shell", journalShell, "--comment", journalComment, checks.JournalUser)
	if err != nil {
		return fmt.Errorf("useradd %s failed: %v %s", checks.JournalUser, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// placeHostJobUnits is install's and upgrade's Place part: the user and the files. It never
// enables or starts anything: that is start(), after the daemon-reload. A user that cannot be
// made, or a foreign file, leaves the buttons out and does not fail the install.
func (e *installEnv) placeHostJobUnits(ctx context.Context, o installOpts) error {
	if !e.hostSupported() {
		return nil
	}
	if o.NoHostJobs && !e.hostJobsMarker() {
		if err := e.writeMarker(checks.HostJobsOffMarker, hostJobsOffText); err != nil {
			return err
		}
	}
	if e.hostJobsMarker() {
		return nil
	}
	if _, foreign := e.hostJobFiles(); foreign != "" {
		e.say("Note: %s is not written by ServerDock, so the server buttons were not set up.", foreign)
		return nil
	}
	if err := e.ensureJournalUser(ctx); err != nil {
		e.say("Note: the server buttons were not set up: %v.", err)
		return nil
	}
	_, err := e.writeHostJobUnits()
	return err
}

// hostJobsSocketsOn enables the two sockets and starts them again, so that a changed file
// counts. It is called after a daemon-reload.
func (e *installEnv) hostJobsSocketsOn(ctx context.Context) error {
	for _, verb := range []string{"enable", "reset-failed", "restart"} {
		if out, err := e.systemctl(ctx, append([]string{verb}, checks.HostJobsSockets...)...); err != nil {
			return fmt.Errorf("systemctl %s did not succeed (%v %s)", verb, err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func (e *installEnv) daemonReload(ctx context.Context) error {
	if out, err := e.systemctl(ctx, "daemon-reload"); err != nil {
		return fmt.Errorf("systemctl daemon-reload failed (%v %s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// hostJobsOff stops and disables our sockets, removes our files and reloads systemd. A job
// that runs is not stopped.
func (e *installEnv) hostJobsOff(ctx context.Context) error {
	ours, _ := e.hostJobFiles()
	if !ours {
		return nil
	}
	for _, name := range checks.HostJobsSockets {
		if exists, mine := e.ourUnitFile(checks.HostJobsUnitPath(name)); exists && mine {
			if out, err := e.systemctl(ctx, "disable", "--now", name); err != nil {
				e.say("Note: systemctl disable --now %s did not succeed (%v %s); going on.", name, err, strings.TrimSpace(string(out)))
			}
		}
	}
	for name := range hostJobUnits() {
		abs := checks.HostJobsUnitPath(name)
		if exists, mine := e.ourUnitFile(abs); exists && mine {
			if err := removeIfExists(e.p(abs)); err != nil {
				return err
			}
		}
	}
	return e.daemonReload(ctx)
}

// hostJobsStart is the part of start() that turns the sockets on, or off when the marker
// exists. A failure is a note: it never fails the install.
func (e *installEnv) hostJobsStart(ctx context.Context) {
	if !e.hostSupported() {
		return
	}
	var err error
	if e.hostJobsMarker() {
		err = e.hostJobsOff(ctx)
	} else if ours, foreign := e.hostJobFiles(); ours && foreign == "" {
		err = e.hostJobsSocketsOn(ctx)
	}
	if err != nil {
		e.say("Note: the server buttons could not be set up (%v); the rest of the install is not affected. Try: sudo serverdock host-jobs enable", err)
	}
}

// refreshHostJobUnits is what every root run does once the units exist: write them again
// when this version's text differs, unless a marker or a foreign file is there. The caller
// holds the install lock.
func (e *installEnv) refreshHostJobUnits(ctx context.Context) error {
	if !e.hostSupported() || e.hostJobsMarker() {
		return nil
	}
	if ours, foreign := e.hostJobFiles(); !ours || foreign != "" {
		return nil
	}
	changed, err := e.writeHostJobUnits()
	if err != nil || len(changed) == 0 {
		return err
	}
	if err := e.daemonReload(ctx); err != nil {
		return err
	}
	for _, name := range changed {
		if strings.HasSuffix(name, ".socket") {
			return e.hostJobsSocketsOn(ctx)
		}
	}
	return nil
}

// turnHostJobsOn sets everything up and opens the sockets. The caller holds the install lock
// and has seen that there is no marker.
func (e *installEnv) turnHostJobsOn(ctx context.Context) error {
	if _, foreign := e.hostJobFiles(); foreign != "" {
		return fmt.Errorf("%s is not written by ServerDock. Move it away first", foreign)
	}
	if err := e.ensureJournalUser(ctx); err != nil {
		return err
	}
	if _, err := e.writeHostJobUnits(); err != nil {
		return err
	}
	if err := e.daemonReload(ctx); err != nil {
		return err
	}
	return e.hostJobsSocketsOn(ctx)
}

// selfUpdateOnTrial says update.json is there and not at its end. The service writes the
// file, so it is opened without following a link, and anything unreadable counts as yes.
func (e *installEnv) selfUpdateOnTrial() bool {
	fsys := checks.OSFS{Root: e.Root}
	p := update.Path(instData)
	if _, err := fsys.Lstat(p); errors.Is(err, os.ErrNotExist) {
		return false
	}
	b, err := fsys.ReadFileNoFollow(p, maxUpdateState)
	if err != nil {
		return true
	}
	s, err := update.Parse(b)
	return err != nil || s != nil && !s.Terminal()
}

// hostJobsFromPanel is D13's way without SSH: root's update check found the request the
// button makes. The caller holds the install lock. What happened is recorded for the panel.
func (e *installEnv) hostJobsFromPanel(ctx context.Context) {
	if !e.hostSupported() {
		return
	}
	u, ok, err := e.LookupUser(serviceUser)
	if err != nil || !ok {
		return
	}
	state, reason := hostjob.SetupFailed, ""
	_, foreign := e.hostJobFiles()
	switch {
	case e.hostJobsMarker():
		reason = hostjob.SetupConsoleOff
	case foreign != "":
		reason = hostjob.SetupForeign
	case e.selfUpdateOnTrial():
		reason = hostjob.SetupSelfUpdate
	default:
		if err := e.turnHostJobsOn(ctx); err != nil {
			e.say("The server buttons could not be turned on: %v", err)
			reason = hostjob.SetupError
		} else {
			state = hostjob.SetupOn
		}
	}
	e.say("Server buttons, asked for from the panel: %s %s", state, reason)
	w := hostjob.Writer{Dir: e.p(checks.HostJobsDir), UID: e.RootUID, GID: u.GID}
	if err := w.WriteSetup(hostjob.Setup{At: e.now().UTC(), State: state, Reason: reason}); err != nil {
		e.say("The outcome could not be recorded: %v", err)
	}
}

// removeHostJobs is uninstall's part: the units, the markers and the user.
func (e *installEnv) removeHostJobs(ctx context.Context) error {
	if err := e.hostJobsOff(ctx); err != nil {
		return err
	}
	for _, m := range []string{checks.HostJobsOffMarker, checks.HostShellOffMarker} {
		if err := removeIfExists(e.p(m)); err != nil {
			return err
		}
	}
	if !e.journalUserOurs() {
		return nil
	}
	// userdel refuses a user that has a process.
	_, _ = e.systemctl(ctx, "stop", hostReadInstances)
	e.logf("userdel %s", checks.JournalUser)
	if out, err := e.run(ctx, limitProgram, "userdel", checks.JournalUser); err != nil {
		return fmt.Errorf("userdel %s failed (%v %s)", checks.JournalUser, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// hostJobsLeft says whether uninstall has something of the server buttons to remove.
func (e *installEnv) hostJobsLeft() bool {
	ours, _ := e.hostJobFiles()
	for _, m := range []string{checks.HostJobsOffMarker, checks.HostShellOffMarker} {
		if _, err := os.Lstat(e.p(m)); err == nil {
			return true
		}
	}
	return ours || e.journalUserOurs()
}

// ---- serverdock host-jobs enable | disable ----

// runHostJobsCmd is `serverdock host-jobs enable|disable`. Both take the run lock.
func runHostJobsCmd(ctx context.Context, e *installEnv, action string) int {
	fail := func(format string, a ...any) int {
		e.say("serverdock host-jobs "+action+": "+format, a...)
		return 1
	}
	if e.EUID != e.RootUID {
		return fail("it must run as root (sudo). Nothing was changed.")
	}
	if !e.hostSupported() {
		return fail("server buttons are available on Debian and Ubuntu installs only. Nothing was changed.")
	}
	unlock, ref := e.acquireLock()
	if ref != nil {
		e.say("%s", ref.Msg)
		return ref.Exit
	}
	defer unlock()
	ctx = context.WithoutCancel(ctx)

	if action == "disable" {
		// The marker first: from here on nothing turns them on, whatever fails below.
		if err := e.writeMarker(checks.HostJobsOffMarker, hostJobsOffText); err != nil {
			return fail("the marker could not be written: %v", err)
		}
		if err := e.hostJobsOff(ctx); err != nil {
			return fail("%v", err)
		}
		e.say("Server buttons are turned off. Turn them on with: sudo serverdock host-jobs enable")
		return 0
	}
	if _, ok, err := e.LookupUser(serviceUser); err != nil || !ok || !e.ourWrapper() {
		return fail("ServerDock is not installed here. Nothing was changed.")
	}
	if st, err := os.Stat(e.p("/run/systemd/system")); err != nil || !st.IsDir() {
		return fail("this system does not run systemd, which holds the sockets. Nothing was changed.")
	}
	if _, foreign := e.hostJobFiles(); foreign != "" {
		return fail("%s is not written by ServerDock. Move it away first. Nothing was changed.", filepath.Clean(foreign))
	}
	if err := removeIfExists(e.p(checks.HostJobsOffMarker)); err != nil {
		return fail("the marker could not be removed: %v", err)
	}
	if err := e.turnHostJobsOn(ctx); err != nil {
		return fail("%v", err)
	}
	e.say("Server buttons are turned on.")
	return 0
}

func hostJobsMain(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 || (args[0] != "enable" && args[0] != "disable") {
		fmt.Fprintln(stderr, "usage: serverdock host-jobs enable|disable")
		return 2
	}
	env, err := realInstallEnv(stdout, installOpts{})
	if err != nil {
		fmt.Fprintln(stderr, "serverdock host-jobs:", err)
		return 1
	}
	ctx, stop := signalContext()
	defer stop()
	return runHostJobsCmd(ctx, env, args[0])
}
