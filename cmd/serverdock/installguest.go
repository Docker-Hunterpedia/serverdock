package main

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/front"
)

// Installing beside another panel (plan 0056 D1, D2): the installer asks, writes DATA/front
// = guest before the first start, sets no flag, and changes nothing of the other panel.

// preflight runs the checks, asks to install beside the holder of ports 80 and 443 when
// that is the only thing in the way, and says whether this server is (or becomes) a guest.
// done is true when the run ends here.
func (e *installEnv) preflight(ctx context.Context, pl plan, o installOpts) (code int, done bool) {
	e.beside = o.Beside
	wasGuest := e.frontIsGuest()
	_, rep, err := e.groupFromChecks(ctx)
	if err != nil && rep != nil && rep.Exit == checks.ExitBeside && rep.Beside != nil && pl.Case == caseFresh && !e.beside {
		if !e.askBeside(rep) {
			e.say("To install beside %s run the same command with --beside. Nothing was changed.", rep.Beside.Who())
			return 1, true
		}
		e.beside = true
		_, rep, err = e.groupFromChecks(ctx)
	}
	if err != nil {
		if rep == nil {
			e.say("serverdock install: %v. Nothing was changed.", err)
			return 1, true
		}
		rep.WriteText(e.Out)
		e.say("Nothing was changed.")
		if rep.Exit != 0 {
			return rep.Exit, true
		}
		return 1, true
	}
	switch {
	case wasGuest:
		e.guest = true
	case e.beside && rep.Beside != nil:
		if pl.Case != caseFresh {
			e.say("--beside is for a new install. This server has a ServerDock already. Nothing was changed.")
			return 1, true
		}
		e.guest = true
	case e.beside:
		e.say("Nothing holds ports 80 and 443, so ServerDock is installed as usual, not beside another panel.")
	}
	if rep.Beside != nil {
		e.holder = rep.Beside.Who()
	}
	return 0, false
}

// askBeside asks at the terminal; without one the answer is no.
func (e *installEnv) askBeside(rep *checks.Report) bool {
	if e.Ask == nil {
		return false
	}
	who := rep.Beside.Who()
	of := who
	if rep.Beside.Panel == checks.PanelDocker {
		of = "it"
	}
	verb := " uses"
	if rep.Beside.Panel == checks.PanelDocker && len(rep.Beside.Containers) > 1 {
		verb = " use"
	}
	for _, n := range rep.Notes {
		e.say("%s", n)
	}
	a, ok := e.Ask(strings.ToUpper(who[:1]) + who[1:] + verb + " ports 80 and 443. Install beside it, with the panel on port " +
		strconv.Itoa(front.GuestPanelPort) + "? Nothing of " + of + " is changed. [y/N]")
	return ok && isYes(a)
}

// frontIsGuest reads DATA/front. A missing or odd file is "front".
func (e *installEnv) frontIsGuest() bool {
	m, err := front.Read(e.p(instData))
	return err == nil && m == front.Guest
}

// ensureFront writes DATA/front = guest for a guest, owned by the service user. On any other
// server it does nothing: no file means "front".
func (e *installEnv) ensureFront(u userInfo) error {
	if !e.guest || e.frontIsGuest() {
		return nil
	}
	if err := front.Write(e.p(instData), front.Guest); err != nil {
		return err
	}
	return os.Lchown(filepath.Join(e.p(instData), front.Name), u.UID, u.GID)
}

// firstRunGuest is firstRun for a guest: the SSH tunnel first, because other apps on this
// server answer at the same address.
func (e *installEnv) firstRunGuest() {
	holder := e.holder
	if holder == "" {
		holder = "the other panel"
	}
	port := strconv.Itoa(front.GuestPanelPort)
	e.say("")
	e.say("First run")
	e.say("  This server runs beside %s. Nothing of it was changed.", holder)
	e.say("  Use an SSH tunnel from your own computer:")
	e.say("    ssh -L %s:127.0.0.1:%s you@this-server", port, port)
	e.say("  then open https://localhost:%s/setup", port)
	if urls := e.panelURLs(); len(urls) > 0 {
		e.say("  The panel also answers on this server's own address:")
		for _, u := range urls {
			e.say("    %s", u)
		}
	} else {
		e.say("  The panel also answers at https://YOUR-SERVER-ADDRESS:%s/setup.", port)
	}
	e.say("  Other apps on this server share that address with the panel. Through the tunnel they do not.")
	e.say("  A firewall of your provider may have to allow port %s first.", port)
	e.say("  The panel's own certificate is not trusted by browsers, so they will warn. Compare the SHA-256 fingerprint they show with:")
	e.sayFingerprint()
	e.say("  The setup token is in a file, and is not printed here:")
	e.say("    sudo cat %s/setup-token", instData)
	e.say("  It lasts one hour; a restart writes a new one while no administrator exists.")
	e.say("")
	e.say("ServerDock asks for no certificate while another panel holds ports 80 and 443, so the panel cannot have a domain yet.")
	e.say("Back up: set a backup passphrase in Settings > Backups, and ServerDock backs up its own state every day.")
	e.say("More: %s", installPageURL)
	e.say("")
	e.say("Next:")
	e.say("  1. Open https://localhost:%s/setup through the SSH tunnel", port)
}
