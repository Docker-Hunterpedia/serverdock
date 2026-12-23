package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// confirmRestricted asks before the database goes back to one that may not know which apps
// are restricted (plan 0040, "Upgrade and rollback"): `state restore` and `upgrade
// --downgrade-to` call it, and --yes does not answer it. ask puts a question to the person
// and reports whether there was an answer. False: change nothing. A missing list means
// none; one that cannot be read asks too.
func confirmRestricted(data string, ask func(question string) (string, bool), out io.Writer) bool {
	var apps []string
	f, err := os.Open(filepath.Join(data, deploy.RestrictedFile))
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err == nil {
		defer f.Close()
		err = json.NewDecoder(io.LimitReader(f, 1<<20)).Decode(&apps)
		if err == nil && apps == nil {
			err = errors.New("the list is null")
		}
	}
	switch {
	case err != nil:
		fmt.Fprintln(out, "Which apps are restricted could not be checked. An older ServerDock may open \"Only these\" and \"Only through Cloudflare\" apps to everyone, also on connected servers.")
	case len(apps) == 0:
		return true
	default:
		fmt.Fprintln(out, "These apps are \"Only these\" or \"Only through Cloudflare\". An older ServerDock does not know that: they will be open to everyone, also on connected servers.")
		for i, a := range apps {
			if i == 100 {
				fmt.Fprintf(out, "  and %d more\n", len(apps)-i)
				break
			}
			fmt.Fprintln(out, "  "+agent.CleanText(a, 130))
		}
	}
	fmt.Fprintln(out, "Other protection (blocks, limits, bans, headers) stops applying too.")
	if ask == nil {
		return false
	}
	answer, ok := ask("Type open to go on: ")
	return ok && answer == "open"
}
