// Package restore finishes a restore of ServerDock's own state at the next start (plan 0054
// D2): it places what was prepared, gives the restored state two tries, and returns the
// replaced state by itself when both fail.
package restore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

// ErrStuck is a replaced state that could not be put back: it is not known what is in DATA.
var ErrStuck = errors.New("the state from before the restore could not be put back")

// Tries is how many starts the restored state gets before the old one returns.
const Tries = 2

// Mode is what the start that called Boot is.
type Mode int

// The modes: an ordinary start, or a try of the restored state, during which nothing acts and
// nothing is written by a person until Done.
const (
	Normal Mode = iota
	Trial
)

// Decision is what Boot found and did.
type Decision struct {
	Mode    Mode
	Journal *statebackup.Journal
}

// Boot runs before the database is opened, with the data-directory lock held. An error means
// that it is not known what is in DATA: the server must not start on it.
func Boot(ctx context.Context, data string, now time.Time, log *slog.Logger) (Decision, error) {
	j, err := statebackup.ReadJournal(data)
	if err != nil {
		return Decision{}, err
	}
	if j == nil || j.Finished() {
		sweep(data, log)
		return Decision{Journal: j}, nil
	}
	switch j.Phase {
	case statebackup.PhaseStaged:
		// One file, or nothing is moved at all.
		if err := statebackup.MergeWAL(ctx, data); err != nil {
			log.Error("restore: the current database could not be made ready, so nothing was changed", "err", err.Error())
			j.Error = "the current database could not be made ready"
			if err := end(data, j, statebackup.PhaseReturned, now); err != nil {
				return Decision{}, err
			}
			sweep(data, log)
			return Decision{Journal: j}, nil
		}
		j.Old = without(j.Old, statebackup.ItemWAL)
		j.Phase = statebackup.PhasePlacing
		if err := statebackup.WriteJournal(data, j); err != nil {
			return Decision{}, err
		}
		fallthrough
	case statebackup.PhasePlacing:
		if err := statebackup.Place(data, j, nil); err != nil {
			log.Error("restore: the restored state could not be put in place; the old one is returned", "err", err.Error())
			j.Error = "the restored state could not be put in place"
			return returnOld(data, j, now, log)
		}
		if j.Source != statebackup.SourceConsole {
			// The 7 days of what was replaced. A folder without the mark is never deleted.
			if err := markKept(data, j); err != nil {
				log.Warn("restore: the replaced state could not be marked for deletion; it stays", "err", err.Error())
			}
		}
		j.Phase, j.Attempts = statebackup.PhaseTrial, 1
		if err := statebackup.WriteJournal(data, j); err != nil {
			return Decision{}, err
		}
		return Decision{Mode: Trial, Journal: j}, nil
	case statebackup.PhaseTrial:
		if j.Attempts >= Tries {
			log.Error("restore: the restored state did not start; the old one is returned", "tries", j.Attempts)
			if j.Error == "" {
				j.Error = "ServerDock did not start with the restored state"
			}
			return returnOld(data, j, now, log)
		}
		j.Attempts++
		if err := statebackup.WriteJournal(data, j); err != nil {
			return Decision{}, err
		}
		return Decision{Mode: Trial, Journal: j}, nil
	default: // returning
		return returnOld(data, j, now, log)
	}
}

// returnOld puts the replaced state back. When that cannot be done, nothing is deleted and the
// start is refused with what to do.
func returnOld(data string, j *statebackup.Journal, now time.Time, log *slog.Logger) (Decision, error) {
	stuck := func(err error) (Decision, error) {
		return Decision{}, fmt.Errorf("%w: %w. Nothing was deleted: it is in %s. "+
			"With ServerDock stopped, run `sudo -u serverdock serverdock state back`, or `sudo -u serverdock serverdock state restore` with a backup",
			ErrStuck, err, filepath.Join(data, "backups", j.Kept))
	}
	j.Phase = statebackup.PhaseReturning
	if err := statebackup.WriteJournal(data, j); err != nil {
		return Decision{}, err // nothing was tried: a later start may write it
	}
	if err := statebackup.Return(data, j, nil); err != nil {
		return stuck(err)
	}
	if err := end(data, j, statebackup.PhaseReturned, now); err != nil {
		return Decision{}, err
	}
	// The kept folder is empty now, but for the dashboard's mark.
	if kept, err := statebackup.CheckKept(data, j.Kept); err == nil {
		_ = os.Remove(filepath.Join(kept, markFile))
		_ = os.Remove(kept) // only when empty
	}
	sweep(data, log)
	return Decision{Journal: j}, nil
}

func end(data string, j *statebackup.Journal, phase string, now time.Time) error {
	j.Phase, j.Ended = phase, now.UTC()
	return statebackup.WriteJournal(data, j)
}

// Done ends a trial that passed. Nothing may be opened before it returns without an error: a
// restore that stays "on trial" would be undone by two later restarts.
func Done(data string, j *statebackup.Journal, now time.Time) error {
	return end(data, j, statebackup.PhaseDone, now)
}

// GiveUp makes the next start return the old state: a start of the trial that would be
// refused is not repeated by the service manager.
func GiveUp(data string, j *statebackup.Journal, why string) error {
	j.Phase, j.Error = statebackup.PhaseReturning, why
	return statebackup.WriteJournal(data, j)
}

// sweep deletes what a restore leaves in DATA/restore, except the journal and one set aside
// for a person to look at: the prepared state (a decrypted database and keys), uploaded or
// fetched files, the reserve. Never a kept folder. What cannot be deleted is only said: it
// must not stop a start.
func sweep(data string, log *slog.Logger) {
	dir := statebackup.RestoreDir(data)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "journal.json") {
			err = errors.Join(err, os.RemoveAll(filepath.Join(dir, e.Name())))
		}
	}
	if err != nil {
		log.Warn("restore: some left-over files could not be deleted", "dir", dir, "err", err.Error())
	}
}

func without(list []string, item string) []string {
	out := list[:0:0]
	for _, v := range list {
		if v != item {
			out = append(out, v)
		}
	}
	return out
}
