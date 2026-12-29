// Command serverdock-host is the root helper of a connected server (plan 0062 D2). Root on
// that server turns it on and off here; systemd starts `read-helper` and `job-helper`, one
// process for each connection. This version answers `ping` and runs `helper.update`; the
// other jobs and reads come with the move of the root side out of the panel's program, and
// until then it is not released.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostbase"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostroot"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

var version = "dev"

const usage = "usage: serverdock-host <on [--level updates|care]|off|status|uninstall|version|selfcheck|ping>\n(read-helper and job-helper are started by systemd)"

// notYet keeps `on` and `status` honest.
const notYet = "This version of serverdock-host only says that it is there and updates itself: the panel cannot use the server buttons yet."

type host struct {
	gate    hostroot.Gate
	euid    int
	sockets []string
	// curl says whether the helper can be downloaded here.
	curl func() error
}

func main() {
	h := host{euid: os.Geteuid(), sockets: []string{hostbase.HostReadSocket, hostbase.HostJobSocket}, curl: (&hostroot.Curl{}).Check}
	os.Exit(h.run(os.Args[1:], os.Stdout, os.Stderr))
}

func (h host) run(args []string, stdout, stderr io.Writer) int {
	bad := func() int {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if len(args) == 0 {
		return bad()
	}
	level := hostroot.LevelUpdates
	if args[0] == "on" {
		fs := flag.NewFlagSet("on", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		l := fs.String("level", string(hostroot.LevelUpdates), "")
		if fs.Parse(args[1:]) != nil || fs.NArg() != 0 || hostroot.Words[hostroot.Level(*l)] == "" {
			return bad()
		}
		level = hostroot.Level(*l)
	} else if len(args) != 1 {
		return bad()
	}
	switch args[0] {
	case "on", "off", "status", "uninstall":
		if h.euid != h.gate.RootUID {
			fmt.Fprintln(stderr, "serverdock-host: run this as root (sudo serverdock-host "+args[0]+")")
			return 1
		}
	}
	ctx := context.Background()
	var err error
	if args[0] == "read-helper" || args[0] == "job-helper" {
		return h.helper(ctx, args[0], stderr)
	}
	switch args[0] {
	case "on":
		err = h.on(ctx, level, stdout)
	case "off":
		// Off first: whatever else fails, nothing is allowed.
		if err = h.gate.Off(); err == nil {
			fmt.Fprintln(stdout, "Off. The panel can do nothing as root on this server, also after a new install. Turn it on again with: sudo serverdock-host on")
		}
		if uerr := h.gate.RemoveUnits(ctx); uerr != nil {
			err = errors.Join(err, fmt.Errorf("the sockets could not be removed (each request is refused all the same): %w", uerr))
		}
		if uerr := h.gate.RemoveJournalUser(ctx); uerr != nil {
			err = errors.Join(err, fmt.Errorf("the user %s could not be removed: %w", hostbase.JournalUser, uerr))
		}
	case "status":
		h.status(stdout)
	case "uninstall":
		if err = h.gate.Uninstall(ctx); err == nil {
			fmt.Fprintln(stdout, "Removed. The agent stays as it was.")
			// Beside a panel of its own the record is that panel's.
			if jobs := filepath.Join(h.gate.Root, hostbase.HostJobsDir); !h.gate.OwnPanel() {
				if _, serr := os.Lstat(jobs); serr == nil {
					fmt.Fprintf(stdout, "The record of jobs, with programs' output, stays. Remove it with: sudo rm -rf -- %s\n", hostbase.HostJobsDir)
				}
			}
		}
	case "version":
		fmt.Fprintln(stdout, version)
	case "selfcheck":
		// What the updater compares with the signed manifest before it puts a file in place.
		if _, err = release.ParseSemVer(version); err == nil {
			err = hostroot.CheckList()
		}
		if err == nil {
			fmt.Fprintln(stdout, version, runtime.GOOS, runtime.GOARCH)
		}
	case "ping":
		err = hostroot.PingSockets(ctx, h.sockets...)
	default:
		return bad()
	}
	if err != nil {
		fmt.Fprintln(stderr, "serverdock-host:", err)
		return 1
	}
	return 0
}

// on makes the user first: a foreign account of that name leaves everything as it was. The
// sockets are started last, when there is a level for them to judge by.
func (h host) on(ctx context.Context, level hostroot.Level, stdout io.Writer) error {
	if h.gate.OwnPanel() {
		return hostroot.ErrOwnPanel
	}
	if _, err := h.gate.Panel(); err != nil {
		return fmt.Errorf("this server is not connected to a panel: %w", err)
	}
	if _, _, err := h.gate.AgentIDs(); err != nil {
		return err
	}
	if err := h.gate.EnsureJournalUser(ctx); err != nil {
		return err
	}
	if err := h.gate.WriteUnits(); err != nil {
		return err
	}
	if err := h.gate.On(level); err != nil {
		return err
	}
	if err := h.gate.StartSockets(ctx); err != nil {
		return fmt.Errorf("level %s is set, but the sockets could not be started, so the panel cannot reach this server's helper: %w", level, err)
	}
	panel, _ := h.gate.Panel()
	fmt.Fprintf(stdout, "On, level %s, for the panel %s.\n%s\n%s\n", level, panel, hostroot.Words[level], notYet)
	h.sayCurl(stdout)
	return nil
}

// helper serves the connection that systemd hands over as standard input.
func (h host) helper(ctx context.Context, which string, stderr io.Writer) int {
	conn, err := net.FileConn(os.Stdin)
	if err != nil {
		fmt.Fprintln(stderr, "serverdock-host: standard input is not the socket; only systemd runs this")
		return 2
	}
	s := &hostroot.Helper{Gate: h.gate, Version: version, Euid: h.euid, Log: stderr}
	if which == "read-helper" {
		return s.ServeRead(conn)
	}
	return s.ServeJob(ctx, conn)
}

// sayCurl warns when the helper could not update itself here.
func (h host) sayCurl(stdout io.Writer) {
	if err := h.curl(); err != nil {
		fmt.Fprintln(stdout, "It cannot update itself:", err)
	}
}

// status says what is in force, or why nothing is.
func (h host) status(stdout io.Writer) {
	level, err := h.gate.Level()
	switch {
	case err == nil:
		panel, _ := h.gate.Panel()
		fmt.Fprintf(stdout, "On, level %s, for the panel %s.\n%s\n", level, panel, hostroot.Words[level])
	case h.gate.TurnedOff():
		fmt.Fprintln(stdout, "Off: it was turned off here. Turn it on with: sudo serverdock-host on")
	case h.gate.OwnPanel():
		fmt.Fprintln(stdout, "Off:", hostroot.ErrOwnPanel)
	default:
		fmt.Fprintln(stdout, "Off: no level was given to the panel this server is connected to. Turn it on with: sudo serverdock-host on")
	}
	fmt.Fprintln(stdout, notYet)
	h.sayCurl(stdout)
}
