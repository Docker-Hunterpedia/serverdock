package main

import (
	"context"
	"os"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// The terminal on or off from the dashboard (plan 0049 D9, amends ADR 0047): the checks and
// the files of `serverdock host-shell enable`. What the console turned off stays off.

const hostShellPanelText = checks.HostShellPanelOff + "\n" +
	"# Turn it on there, or with: sudo serverdock host-shell enable --user NAME\n"

// shellOffAtConsole says the terminal's marker is there and the dashboard did not write it.
// A marker that cannot be read counts as the console's.
func (e *installEnv) shellOffAtConsole() bool {
	if _, err := os.Lstat(e.p(checks.HostShellOffMarker)); os.IsNotExist(err) {
		return false
	}
	b, err := readCapped(e.p(checks.HostShellOffMarker), 4<<10)
	return err != nil || !strings.HasPrefix(string(b), checks.HostShellPanelOff+"\n")
}

// shellOn writes the two units and the permission, and opens the socket. The result is read
// back from systemd.
func (e *installEnv) shellOn(ctx context.Context, cfg hostShellConfig) error {
	for abs, text := range hostShellUnits() {
		if err := e.writeSystemFile(abs, []byte(text), 0o644); err != nil {
			return err
		}
	}
	if err := e.mkdirRoot(instEtc, 0o755); err != nil {
		return err
	}
	if err := e.writeSystemFile(hostShellConf, []byte(cfg.text()), 0o644); err != nil {
		return err
	}
	if err := e.daemonReload(ctx); err != nil {
		return err
	}
	// Five starts in ten seconds would leave the socket failed.
	_, _ = e.systemctl(ctx, "reset-failed", hostShellSocketName)
	if _, err := e.systemctl(ctx, "enable", "--now", hostShellSocketName); err != nil {
		return err
	}
	if out, _ := e.systemctl(ctx, "is-active", hostShellSocketName); strings.TrimSpace(string(out)) != "active" {
		return errExit
	}
	return nil
}

func runTerminalSet(ctx context.Context, h *hostJobEnv, v map[string]string, step func(string), out *hostjob.Output) string {
	e := h.Install
	if v["state"] == hostjob.Off {
		step(hostjob.StepWorking)
		// The marker first, as at the console; the console's own marker is left as it is.
		var marked error
		if !e.shellOffAtConsole() {
			marked = e.writeMarker(checks.HostShellOffMarker, hostShellPanelText)
		}
		if err := e.hostShellOff(ctx); err != nil {
			out.Add(err.Error())
			return hostjob.ReasonShellLeft
		}
		if marked != nil {
			return hostjob.ReasonCommand
		}
		return ""
	}

	fsys := checks.OSFS{Root: e.Root}
	if st, err := os.Stat(e.p("/run/systemd/system")); err != nil || !st.IsDir() || checks.RunningInContainer(fsys) || !e.ourWrapper() {
		return hostjob.ReasonUnsupported
	}
	if e.shellOffAtConsole() {
		return hostjob.ReasonShellConsole
	}
	for abs := range hostShellUnits() {
		if exists, ours := e.ourUnitFile(abs); exists && !ours {
			return hostjob.ReasonForeignFile
		}
	}
	acct, err := e.shellAccountFor(v["account"])
	if err != nil {
		return hostjob.ReasonAccount
	}
	// Root finds out for itself whether the account is root in practice.
	canRoot := len(e.canBecomeRoot(ctx, acct)) > 0
	allow := v["allow_root"] == hostjob.Yes
	if canRoot && !allow {
		return hostjob.ReasonNeedsRoot
	}
	old, oerr := e.readHostShellConfig()
	wasOn := oerr == nil && e.ourShellUnits()
	// What was there before comes back when anything below fails.
	restore := func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupLimit)
		defer cancel()
		var err error
		if wasOn {
			err = e.shellOn(cctx, old)
		}
		if !wasOn || err != nil {
			err = e.hostShellOff(cctx)
		}
		if err != nil {
			e.say("host-job: the terminal's earlier state could not be put back: %v", err)
		}
	}
	step(hostjob.StepWorking)
	// A shell that is open for another account, or with more rights, ends now.
	if e.ourShellUnits() && (oerr != nil || old.User != acct.Name || old.AllowRoot && !allow) {
		if err := e.hostShellOff(ctx); err != nil {
			out.Add(err.Error())
			restore()
			return hostjob.ReasonShellLeft
		}
	}
	if err := e.shellOn(ctx, hostShellConfig{User: acct.Name, AllowRoot: allow, CanRoot: canRoot}); err != nil {
		out.Add(err.Error())
		reason := failedReason(ctx)
		restore()
		return reason
	}
	// Last: a marker of the dashboard's own goes only when the terminal is on.
	if err := removeIfExists(e.p(checks.HostShellOffMarker)); err != nil {
		restore()
		return hostjob.ReasonCommand
	}
	return ""
}
