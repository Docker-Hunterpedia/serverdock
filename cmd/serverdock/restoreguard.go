package main

import (
	"fmt"
	"io"

	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

// refuseUnfinishedRestore stops a console command that would open or replace the database, or
// the program, while a restore is between two states (plan 0054 D2): it could open a mix of
// both, or install a version that does not know the journal.
func refuseUnfinishedRestore(what, data string, stderr io.Writer) bool {
	j, err := statebackup.ReadJournal(data)
	switch {
	case err != nil:
		_, _ = fmt.Fprintf(stderr, "serverdock %s: %v; nothing was changed. Run `sudo -u serverdock serverdock state back`, or `sudo -u serverdock serverdock state restore` with a backup\n", what, err)
	case j != nil && !j.Finished():
		_, _ = fmt.Fprintf(stderr, "serverdock %s: a restore of ServerDock is not finished; nothing was changed. Start ServerDock so that it finishes, or with it stopped run `sudo -u serverdock serverdock state back` (return to what it was before) or `sudo -u serverdock serverdock state restore` with a backup\n", what)
	default:
		return false
	}
	return true
}
