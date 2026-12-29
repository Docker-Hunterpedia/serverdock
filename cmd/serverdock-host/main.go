// Command serverdock-host is the root helper of a connected server (plan 0062 D2). Root on
// that server turns it on and off here. This version does not serve its sockets yet: that
// comes with the move of the root side out of the panel's program, and until then it is not
// released.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostbase"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostroot"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

var version = "dev"

const usage = "usage: serverdock-host <on [--level updates|care]|off|status|uninstall|version|selfcheck|ping>"

// notYet keeps `on` and `status` honest.
const notYet = "This version of serverdock-host cannot serve requests yet: the panel cannot use it."

type host struct {
	gate    hostroot.Gate
	euid    int
	sockets []string
}

func main() {
	h := host{euid: os.Geteuid(), sockets: []string{hostbase.HostReadSocket, hostbase.HostJobSocket}}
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
	switch args[0] {
	case "on":
		err = h.on(ctx, level, stdout)
	case "off":
		// Off first: whatever else fails, nothing is allowed.
		if err = h.gate.Off(); err == nil {
			fmt.Fprintln(stdout, "Off. The panel can do nothing as root on this server, also after a new install. Turn it on again with: sudo serverdock-host on")
		}
		if uerr := h.gate.RemoveJournalUser(ctx); uerr != nil {
			err = errors.Join(err, fmt.Errorf("the user %s could not be removed: %w", hostbase.JournalUser, uerr))
		}
	case "status":
		h.status(stdout)
	case "uninstall":
		if err = h.gate.Uninstall(ctx); err == nil {
			fmt.Fprintln(stdout, "Removed. The agent stays as it was.")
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

// on makes the user first: a foreign account of that name leaves everything as it was.
func (h host) on(ctx context.Context, level hostroot.Level, stdout io.Writer) error {
	if h.gate.OwnPanel() {
		return hostroot.ErrOwnPanel
	}
	if _, err := h.gate.Panel(); err != nil {
		return fmt.Errorf("this server is not connected to a panel: %w", err)
	}
	if err := h.gate.EnsureJournalUser(ctx); err != nil {
		return err
	}
	if err := h.gate.On(level); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "On, level %s. %s\n%s\n", level, hostroot.Words[level], notYet)
	return nil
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
}
