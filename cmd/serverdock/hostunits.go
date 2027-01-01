package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// The units of server updates from the panel (plan 0030 D1, D6, ADR 0028): three static
// path units, each watching for the existence of one file in the service's request
// directory, and the three oneshot services they start. Every file starts with unitHeader,
// and a unit file without it belongs to the admin and is never replaced or removed.

// hostUnitTimeouts are the services' TimeoutStartSec. Killing dpkg halfway is worse than waiting.
var hostUnitTimeouts = map[string]string{checks.UpdateCheck: "20min", checks.UpdateUpgrade: "2h", checks.UpdateReboot: "2min"}

const hostPanelOffText = checks.HostUpdatesPanelOff + "\n" +
	"# Turn them on there, or with: sudo serverdock host-updates enable\n"

const hostOffText = "# Written by `serverdock host-updates disable` or --no-host-updates.\n" +
	"# Server updates from the panel are turned off on this server.\n" +
	"# Turn them on with: sudo serverdock host-updates enable\n"

func hostPathUnitText(kind string) string {
	return unitHeader + `
[Unit]
Description=ServerDock: ` + kind + ` when the panel asks (server updates)

[Path]
PathExists=` + checks.HostRequestsDir + `/` + kind + `
Unit=serverdock-host-update-` + kind + `.service
TriggerLimitIntervalSec=60s
TriggerLimitBurst=5

[Install]
WantedBy=paths.target
`
}

func hostServiceUnitText(kind string) string {
	return unitHeader + `
[Unit]
Description=ServerDock: server update (` + kind + `)
After=network-online.target
StartLimitIntervalSec=0

[Service]
Type=oneshot
WorkingDirectory=/
PrivateTmp=yes
ExecStart=` + instWrapper + ` host-update run ` + kind + `
TimeoutStartSec=` + hostUnitTimeouts[kind] + `
`
}

// hostPathUnits are the three .path unit names: the only units the lifecycle commands stop
// or disable, never a .service (it may be in the middle of dpkg).
func hostPathUnits() []string {
	var out []string
	for _, k := range checks.UpdateKinds {
		out = append(out, "serverdock-host-update-"+k+".path")
	}
	return out
}

func hostUnitFiles() map[string]string {
	m := map[string]string{}
	for _, k := range checks.UpdateKinds {
		m[checks.UnitPath(k, "path")] = hostPathUnitText(k)
		m[checks.UnitPath(k, "service")] = hostServiceUnitText(k)
	}
	return m
}

func (e *installEnv) hostSupported() bool {
	return checks.HostUpdatesSupported(checks.OSFS{Root: e.Root})
}

func (e *installEnv) hostMarker() bool {
	_, err := os.Lstat(e.p(checks.HostUpdatesOffMarker))
	return err == nil
}

// ourUnitFile says the file at abs is ours: a regular file that starts with unitHeader.
func (e *installEnv) ourUnitFile(abs string) (exists, ours bool) {
	k, _, _ := lstatKind(e.p(abs))
	if k == "" {
		return false, false
	}
	if k != "file" {
		return true, false
	}
	b, err := readCapped(e.p(abs), 4<<10)
	return true, err == nil && strings.HasPrefix(string(b), unitHeader+"\n")
}

// writeHostUnitFiles writes the six files, replacing only files that are ours.
func (e *installEnv) writeHostUnitFiles() error {
	for abs, text := range hostUnitFiles() {
		if exists, ours := e.ourUnitFile(abs); exists && !ours {
			e.say("Note: %s is not written by ServerDock, so it was left alone (server updates from the panel need it to be ours).", abs)
			continue
		}
		if err := e.writeSystemFile(abs, []byte(text), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// ensureHostRequestsDir creates /var/lib/serverdock/host-requests owned by the service user (0700).
func (e *installEnv) ensureHostRequestsDir(u userInfo) error {
	p := e.p(checks.HostRequestsDir)
	return secureDir(filepath.Dir(p), filepath.Base(p), u.UID, u.GID)
}

func (e *installEnv) writeHostMarker() error { return e.writeHostMarkerText(hostOffText) }

func (e *installEnv) writeHostMarkerText(text string) error {
	if err := os.MkdirAll(e.p(instEtc), 0o755); err != nil {
		return err
	}
	return e.writeSystemFile(checks.HostUpdatesOffMarker, []byte(text), 0o644)
}

// hostMarkerByPanel says the dashboard wrote the marker, so it may take it away again. A
// marker that cannot be read counts as the console's.
func (e *installEnv) hostMarkerByPanel() bool {
	b, err := readCapped(e.p(checks.HostUpdatesOffMarker), 4<<10)
	return err == nil && strings.HasPrefix(string(b), checks.HostUpdatesPanelOff+"\n")
}

// hostUpdatesSetUp writes and enables the units. The caller holds the install lock and has
// taken the marker away.
func (e *installEnv) hostUpdatesSetUp(ctx context.Context, u userInfo) error {
	if err := e.ensureHostRequestsDir(u); err != nil {
		return err
	}
	if err := e.writeHostUnitFiles(); err != nil {
		return err
	}
	e.logf("systemctl daemon-reload")
	if out, err := e.run(ctx, limitProgram, "systemctl", "daemon-reload"); err != nil {
		return fmt.Errorf("systemctl daemon-reload failed (%v %s)", err, strings.TrimSpace(string(out)))
	}
	return e.hostUnitsEnable(ctx)
}

// placeHostUnits is the Place step "host-units" (D6): it only writes files, and only on a
// Debian-like host outside a container. It never enables or starts anything: that is
// start(), after the daemon-reload.
func (e *installEnv) placeHostUnits(u userInfo, o installOpts) error {
	if !e.hostSupported() {
		return nil
	}
	if o.NoHostUpdates && (!e.hostMarker() || e.hostMarkerByPanel()) {
		if err := e.writeHostMarker(); err != nil {
			return err
		}
	}
	if e.hostMarker() {
		return nil
	}
	if err := e.ensureHostRequestsDir(u); err != nil {
		return err
	}
	return e.writeHostUnitFiles()
}

// hostUnitsOff stops and disables the three .path units, removes our unit files and reloads
// systemd. It stops no .service unit.
func (e *installEnv) hostUnitsOff(ctx context.Context) error {
	var any bool
	for abs := range hostUnitFiles() {
		if exists, ours := e.ourUnitFile(abs); exists && ours {
			any = true
		}
	}
	if !any {
		return nil
	}
	args := append([]string{"disable", "--now"}, hostPathUnits()...)
	e.logf("systemctl %s", strings.Join(args, " "))
	if out, err := e.run(ctx, limitProgram, "systemctl", args...); err != nil {
		e.say("Note: systemctl disable --now of the server update path units did not succeed (%v %s); going on.", err, strings.TrimSpace(string(out)))
	}
	for abs := range hostUnitFiles() {
		if exists, ours := e.ourUnitFile(abs); exists && ours {
			if err := removeIfExists(e.p(abs)); err != nil {
				return err
			}
		}
	}
	e.logf("systemctl daemon-reload")
	if out, err := e.run(ctx, limitProgram, "systemctl", "daemon-reload"); err != nil {
		return fmt.Errorf("systemctl daemon-reload failed (%v %s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// hostUnitsEnable enables and starts the three .path units and clears a tripped trigger
// limit. It is called after a daemon-reload.
func (e *installEnv) hostUnitsEnable(ctx context.Context) error {
	// A unit file that is not ours is an error that names it: nothing is enabled and nothing
	// says "turned on". A missing file means the units were never set up here.
	for abs := range hostUnitFiles() {
		if exists, ours := e.ourUnitFile(abs); exists && !ours {
			return fmt.Errorf("%s is not written by ServerDock, so server updates from the panel were not turned on. Move it away, then run: sudo serverdock host-updates enable", abs)
		}
	}
	for _, k := range checks.UpdateKinds {
		if exists, _ := e.ourUnitFile(checks.UnitPath(k, "path")); !exists {
			return nil // not set up: nothing to enable
		}
	}
	for _, a := range [][]string{{"enable", "--now"}, {"reset-failed"}} {
		args := append(append([]string{}, a...), hostPathUnits()...)
		e.logf("systemctl %s", strings.Join(args, " "))
		if out, err := e.run(ctx, limitProgram, "systemctl", args...); err != nil {
			return fmt.Errorf("systemctl %s did not succeed (%v %s)", a[0], err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// hostUnitsStart is the part of start() (after its daemon-reload) that turns the units on, or
// off when the opt-out marker exists. A failure is a note: it never fails the install.
func (e *installEnv) hostUnitsStart(ctx context.Context) {
	if !e.hostSupported() {
		return
	}
	var err error
	if e.hostMarker() {
		err = e.hostUnitsOff(ctx)
	} else {
		err = e.hostUnitsEnable(ctx)
	}
	if err != nil {
		e.say("Note: server updates from the panel could not be set up (%v); the rest of the install is not affected. Try: sudo serverdock host-updates enable", err)
	}
}

// ---- serverdock host-updates enable | disable ----

// runHostUpdatesCmd is `serverdock host-updates enable|disable` (D6). Both take the run lock
// (instLock), so neither can overlap a run. They do not take the status lock: they never write it.
func runHostUpdatesCmd(ctx context.Context, e *installEnv, action string) int {
	if e.EUID != e.RootUID {
		e.say("serverdock host-updates %s: it must run as root (sudo). Nothing was changed.", action)
		return 1
	}
	if !e.hostSupported() {
		e.say("Not available on this system. ServerDock runs apt updates on Debian and Ubuntu installs only. Nothing was changed.")
		return 1
	}
	unlock, ref := e.acquireLock()
	if ref != nil {
		e.say("%s", ref.Msg)
		return ref.Exit
	}
	defer unlock()
	ctx = context.WithoutCancel(ctx)

	switch action {
	case "disable":
		if err := e.hostUnitsOff(ctx); err != nil {
			e.say("serverdock host-updates disable: %v", err)
			return 1
		}
		if err := e.writeHostMarker(); err != nil {
			e.say("serverdock host-updates disable: the marker could not be written: %v", err)
			return 1
		}
		e.say("Server updates from the panel are turned off. Turn them on with: sudo serverdock host-updates enable")
		return 0
	default: // enable
		u, ok, err := e.LookupUser(serviceUser)
		if err != nil || !ok {
			e.say("Not set up: run sudo serverdock upgrade on the server. Nothing was changed.")
			return 1
		}
		if err := removeIfExists(e.p(checks.HostUpdatesOffMarker)); err != nil {
			e.say("serverdock host-updates enable: the marker could not be removed: %v", err)
			return 1
		}
		if err := e.hostUpdatesSetUp(ctx, u); err != nil {
			e.say("serverdock host-updates enable: %v", err)
			return 1
		}
		e.say("Server updates from the panel are turned on.")
		return 0
	}
}

func hostUpdatesMain(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 || (args[0] != "enable" && args[0] != "disable") {
		fmt.Fprintln(stderr, "usage: serverdock host-updates enable|disable")
		return 2
	}
	env, err := realInstallEnv(stdout, installOpts{})
	if err != nil {
		fmt.Fprintln(stderr, "serverdock host-updates:", err)
		return 1
	}
	ctx, stop := signalContext()
	defer stop()
	return runHostUpdatesCmd(ctx, env, args[0])
}
