package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
)

// `serverdock update` (plan 0010 D8): the self-update needs fresh two-factor and runs
// as a job inside the server, so this console command only reports: the running
// version, an update under way (DATA/update.json), the newest release the daily check
// saw, the last update, and where to start one. It changes nothing.
func updateMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := fs.String("data", "/var/lib/serverdock", "data directory")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "serverdock update: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	fmt.Fprintf(stdout, "This program is ServerDock %s.\n", version)
	s, err := update.Read(*data)
	switch {
	case err != nil:
		fmt.Fprintf(stdout, "%s could not be read (%v): it is not known whether an update is under way.\n", update.Path(*data), err)
	case s != nil && !s.Terminal():
		fmt.Fprintf(stdout, "An update from %s to %s is under way: phase %s, start %d of %d.\n", s.From, s.To, s.Phase, s.Attempts, update.MaxAttempts)
	case s != nil:
		fmt.Fprintf(stdout, "The last update (%s to %s) ended %s; the server files it at its next start.\n", s.From, s.To, s.Phase)
	}
	if ro, err := store.OpenReadOnly(*data, store.ReadOnlyOptions{}); err == nil {
		var v string
		if ro.DB.QueryRow(`SELECT value FROM meta WHERE key = ?`, metaUpdateAvail).Scan(&v) == nil {
			var a availableUpdate
			if json.Unmarshal([]byte(v), &a) == nil {
				if c, err := release.CompareVersions(a.Version, version); err == nil && c > 0 {
					fmt.Fprintf(stdout, "ServerDock %s is available (checked %s).\n", a.Version, a.CheckedAt.UTC().Format("2006-01-02 15:04 UTC"))
				} else {
					fmt.Fprintf(stdout, "The newest release the daily check found is %s (checked %s).\n", a.Version, a.CheckedAt.UTC().Format("2006-01-02 15:04 UTC"))
				}
			}
		}
		ro.Close()
	}
	if last, err := update.LatestArchived(*data); err == nil && last != nil {
		fmt.Fprintf(stdout, "The last finished update: %s to %s, %s.\n", last.From, last.To, last.Phase)
	}
	fmt.Fprintln(stdout, "To update, open the panel's Updates page and choose Update now (it asks for your two-factor code).")
	fmt.Fprintln(stdout, "It waits for running jobs, verifies the signed release, restarts into a trial, and rolls back by itself if the trial fails.")
	return 0
}
