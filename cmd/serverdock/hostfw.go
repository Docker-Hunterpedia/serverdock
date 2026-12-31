package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/connproof"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostfw"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostpanel"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The server's firewall as root changes it (plan 0050): the job, the quick changes and the
// read of the helper, and `serverdock firewall off|enable|status`. The work is in
// internal/hostfw.

const (
	// limitFirewallProg bounds one program; installing nftables has the whole job's limit,
	// and waits for dpkg's lock within it.
	limitFirewallProg    = 40 * time.Second
	limitFirewallInstall = 10 * time.Minute
	maxFirewallOutput    = 1 << 20
)

// findProg looks a program up on root's fixed PATH; a path is taken as it is.
func findProg(name string) (string, bool) {
	dirs := strings.Split(hostEnvPath, ":")
	if filepath.IsAbs(name) {
		dirs = []string{""}
	}
	for _, d := range dirs {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
			return p, true
		}
	}
	return "", false
}

// runFirewallProg runs one program with fixed arguments and environment, never a shell. On
// success the output is what it printed; on failure its errors follow.
func runFirewallProg(ctx context.Context, argv ...string) ([]byte, error) {
	path, ok := findProg(argv[0])
	if !ok {
		return nil, checks.ErrNotFound
	}
	limit := limitFirewallProg
	if argv[0] == "apt-get" {
		limit = limitFirewallInstall
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, argv[1:]...)
	cmd.Env = hostProgEnv
	cmd.WaitDelay = 2 * time.Second
	// Its own process group: Ctrl-C at the console reaches ServerDock, which finishes `off`,
	// and not the nft that is just reading or removing the table.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: argv[0] != "apt-get"}
	out, errs := cappedBuffer{max: maxFirewallOutput}, cappedBuffer{max: maxFirewallOutput}
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		return append(out.Bytes(), errs.Bytes()...), err
	}
	return out.Bytes(), nil
}

// firewall is the firewall of this host. A test gives e.Firewall.
func (e *installEnv) firewall() *hostfw.Host {
	if e.Firewall != nil {
		return e.Firewall
	}
	gid := 0
	if u, ok, err := e.LookupUser(serviceUser); err == nil && ok {
		gid = u.GID
	}
	sys := &hostfw.Sys{Root: e.Root, RootUID: e.RootUID, GID: gid, Run: runFirewallProg,
		Has: func(name string) bool { _, ok := findProg(name); return ok }}
	if e.Root != "" {
		// A test's directory: nothing of the host is run or found.
		sys.Run = func(ctx context.Context, argv ...string) ([]byte, error) {
			return e.run(ctx, limitFirewallProg, argv[0], argv[1:]...)
		}
		sys.Has = func(name string) bool { _, err := os.Stat(e.p("/usr/sbin/" + name)); return err == nil }
	}
	return &hostfw.Host{Sys: sys, Header: unitHeader, Mono: connproof.Now, Say: e.logf,
		BootID: func() string {
			b, err := readCapped(e.p("/proc/sys/kernel/random/boot_id"), 64)
			if err != nil {
				return ""
			}
			return strings.TrimSpace(string(b))
		}}
}

// refreshFirewallUnits writes the firewall's units again when this version's text differs
// and they are ours (as 0049's are). A failure is a note.
func (e *installEnv) refreshFirewallUnits(ctx context.Context) {
	fw := e.firewall()
	if ours, foreign := fw.Units(); !ours || foreign != "" {
		return
	}
	if err := fw.WriteUnits(ctx); err != nil {
		e.say("Note: the firewall's units could not be written again: %v", err)
	}
}

// firewallArmed refuses a run while a firewall change waits for Keep.
func (e *installEnv) firewallArmed() bool {
	return checks.HostChangeArmed(checks.OSFS{Root: e.Root})
}

// firewallWaits takes back a change that is past its time, then says whether one waits.
func (e *installEnv) firewallWaits(ctx context.Context) bool {
	if !e.firewallArmed() {
		return false
	}
	e.firewall().Overdue(ctx)
	return e.firewallArmed()
}

const textUFWOffToo = "ufw is off too: this firewall turned it off. To have it again, run: sudo ufw enable"

const textFirewallWaits = "A firewall change waits for Keep in the dashboard. It goes back by itself within a minute; run this again then. Nothing was changed."

// runFirewallSet is the job firewall.set.
func runFirewallSet(ctx context.Context, h *hostJobEnv, v map[string]string, step func(string), out *hostjob.Output) string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return hostjob.ReasonCommand
	}
	in, ok := hostjob.FirewallInput(hex.EncodeToString(b), v)
	if !ok {
		return hostjob.ReasonBadValue
	}
	fw := h.Install.firewall()
	fw.Step = step
	say := fw.Say
	fw.Say = func(format string, a ...any) {
		out.Add(fmt.Sprintf(format, a...))
		if say != nil {
			say(format, a...)
		}
	}
	return fw.Apply(ctx, in)
}

// quickRuns are the quick changes: under the firewall lock only, journal but no record.
var quickRuns = map[string]func(context.Context, *hostfw.Host, map[string]string) (any, string){
	hostjob.QuickKeep: func(ctx context.Context, fw *hostfw.Host, v map[string]string) (any, string) {
		return struct{}{}, fw.Keep(ctx, v["id"], v["session"])
	},
	hostjob.QuickBack: func(ctx context.Context, fw *hostfw.Host, v map[string]string) (any, string) {
		return struct{}{}, fw.Back(ctx, v["id"])
	},
	hostjob.QuickSync: func(ctx context.Context, fw *hostfw.Host, _ map[string]string) (any, string) {
		return fw.Sync(ctx)
	},
}

// firewallRead is the root read: one at a time, no other lock.
func firewallRead(ctx context.Context, h *hostJobEnv) (any, string) {
	fw := h.Install.firewall()
	unlock, err := fw.LockRead(ctx)
	if err != nil {
		return nil, hostjob.ReasonBusy
	}
	defer unlock()
	return fw.Read(ctx), ""
}

func firewallMain(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 || args[0] != "off" && args[0] != "enable" && args[0] != "status" {
		fmt.Fprintln(stderr, "usage: serverdock firewall off|enable|status")
		return 2
	}
	env, err := realInstallEnv(stdout, installOpts{})
	if err != nil {
		fmt.Fprintln(stderr, "serverdock firewall:", err)
		return 1
	}
	ctx, stop := signalContext()
	defer stop()
	return runFirewallCmd(ctx, env, args[0])
}

const firewallOffText = "# Written by `serverdock firewall off`.\n" +
	"# The dashboard cannot turn the firewall on.\n" +
	"# Allow it again with: sudo serverdock firewall enable\n"

func runFirewallCmd(ctx context.Context, e *installEnv, verb string) int {
	if e.EUID != e.RootUID {
		e.say("serverdock firewall: it must run as root. Run: sudo serverdock firewall %s. Nothing was changed.", verb)
		return 1
	}
	fw := e.firewall()
	switch verb {
	case "status":
		d := fw.Read(ctx)
		e.say("Firewall: %s", firewallStateText(d.State))
		if d.On {
			for _, p := range d.Ports {
				e.say("  %s/%d %s (%s)", p.Proto, p.Port, p.Reach, p.Name)
			}
			e.say("Everything else coming in is dropped. See: sudo nft list table inet %s", hostfw.Table)
		}
		for _, w := range d.Warnings {
			e.say("Note: %s", w)
		}
		return 0
	case "enable":
		fw.Forget(ctx)
		if err := removeIfExists(e.p(hostfw.OffMarker)); err != nil {
			e.say("serverdock firewall: the marker could not be removed: %v", err)
			return 1
		}
		e.say("The dashboard may turn the firewall on again. Nothing was turned on.")
		return 0
	}
	// Asked before: ConsoleOff removes the settings that remember it.
	ufwOff := fw.UFWOff(ctx)
	err := fw.ConsoleOff(ctx, func() error {
		if err := e.writeMarker(hostfw.OffMarker, firewallOffText); err == nil {
			return nil
		}
		// A full disk has room for an empty file, and the marker counts by being there.
		return e.writeMarker(hostfw.OffMarker, "")
	})
	if err != nil && !errors.Is(err, hostfw.ErrLeft) {
		e.say("serverdock firewall: %v. The firewall may still be on.", err)
		return 1
	}
	switch {
	case errors.Is(err, hostfw.ErrUnseen):
		e.say("The firewall is turned off.")
	case err != nil && !errors.Is(err, hostfw.ErrMarker):
		e.say("The firewall is off: its rules are removed.")
	default:
		e.say("The firewall is off: its rules are removed and it is not loaded at boot.")
	}
	if ufwOff {
		e.say(textUFWOffToo)
	}
	switch {
	case errors.Is(err, hostfw.ErrMarker):
		e.say("%v, so the dashboard can turn the firewall on again.", err)
		return 1
	case err != nil:
		e.say("%v. Run the command again.", err)
		return 1
	}
	e.say("The dashboard cannot turn it on. Allow it again with: sudo serverdock firewall enable")
	return 0
}

func firewallStateText(s string) string {
	switch s {
	case hostfw.StateOn:
		return "on"
	case hostfw.StateOff:
		return "off"
	case hostfw.StateWaiting:
		return "a change waits for Keep"
	case hostfw.StateRemoved:
		return "it should be on, and its rules are gone"
	case hostfw.StateNotLoaded:
		return "it should be on, and its rules were not loaded"
	case hostfw.StateRestoreFailed:
		return "the old rules could not be loaded; the firewall is off"
	case hostfw.StateConsoleOff:
		return "off, turned off at the console"
	}
	return "unknown"
}

// firewallPortApps names the apps and databases behind ServerDock's public ports: what the
// firewall page shows, and what "Close" closes.
func firewallPortApps(st *store.Store) func(context.Context) map[string]hostpanel.PortApp {
	return func(ctx context.Context) map[string]hostpanel.PortApp {
		out := map[string]hostpanel.PortApp{}
		rows, err := st.R.QueryContext(ctx, `SELECT f.proto, f.public_port, p.name || '/' || s.name, f.mode != 'plain', 0
				FROM port_forwards f JOIN services s ON s.id = f.service_id JOIN projects p ON p.id = s.project_id
			UNION ALL SELECT 'tcp', s.public_port, p.name || '/' || s.name, 0, 1
				FROM services s JOIN projects p ON p.id = s.project_id WHERE s.public_port IS NOT NULL`)
		if err != nil {
			return out
		}
		defer rows.Close()
		for rows.Next() {
			var proto, service string
			var port int
			var database, web bool
			if rows.Scan(&proto, &port, &service, &database, &web) == nil {
				out[hostfw.PortName(proto, port)] = hostpanel.PortApp{Service: service, Database: database, Web: web}
			}
		}
		return out
	}
}
