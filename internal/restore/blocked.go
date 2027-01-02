package restore

// What a restore does not start on top of (plan 0054 D2). One check, asked when it is
// confirmed and again when the job has paused the scheduler.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
)

// Cooldown is how long after a restore or an update was taken back no other one starts.
// Each of those is several starts, and with the unit of 0.2.1 and older systemd refuses a
// sixth start within 10 minutes: it would be the one that brings the old state back.
const Cooldown = 10 * time.Minute

// TooSoon refuses a restore, a go-back or an update shortly after one of them was taken back.
// It reads only what is on disk, since the database is the one that was swapped.
func TooSoon(data string, now time.Time) error {
	var last time.Time
	j, err := statebackup.ReadJournal(data)
	if err != nil {
		return errors.New("the journal of the last restore cannot be read")
	}
	if j != nil && j.Phase == statebackup.PhaseReturned {
		last = j.Ended
	}
	s, err := update.LatestArchived(data)
	if err != nil {
		return errors.New("what the last update did cannot be read")
	}
	// The one that is rolled back and not archived yet counts too.
	live, _ := update.Read(data)
	for _, u := range []*update.State{s, live} {
		if u != nil && u.Phase == update.PhaseRolledBack && u.EndedAt.After(last) {
			last = u.EndedAt
		}
	}
	if last.IsZero() || !now.Before(last.Add(Cooldown)) {
		return nil
	}
	// The next whole minute, so that the time named is not too early.
	from := last.Add(Cooldown + time.Minute - time.Nanosecond).UTC().Truncate(time.Minute)
	return fmt.Errorf("a restore or an update was taken back a few minutes ago, and ServerDock was started several times; try again at %s", from.Format("15:04 UTC"))
}

// blocked says why no restore may start now, nil when one may. What cannot be read counts as
// under way.
func (w *Web) blocked(ctx context.Context) error {
	for _, c := range []struct {
		what, query string
	}{
		// Between two of their steps no job of an adoption or a move runs, and the restored
		// database would not know of it: nobody would finish it or bring the old app back.
		{"an adoption is under way", `SELECT EXISTS (SELECT 1 FROM adoptions WHERE state IN ` + jobs.WorkingAdoptionSQL + `)`},
		{"a move of an app is under way", `SELECT EXISTS (SELECT 1 FROM app_moves WHERE state IN ('preparing', 'running', 'returning'))`},
		// A load is settled after its job ended, too: then only its own row says so.
		{"a load of data is under way", `SELECT EXISTS (SELECT 1 FROM jobs WHERE kind IN ('database_load', 'volume_load') AND state IN ('queued', 'running'))
			OR EXISTS (SELECT 1 FROM loads WHERE state = 'running')`},
	} {
		var yes bool
		if err := w.cfg.DB.R.QueryRowContext(ctx, c.query).Scan(&yes); err != nil {
			return fmt.Errorf("whether %s could not be read", c.what)
		}
		if yes {
			return fmt.Errorf("%s; try again when it has ended", c.what)
		}
	}
	s, err := update.Read(w.cfg.Data)
	if err != nil {
		return errors.New("whether an update of ServerDock has ended could not be read")
	}
	if s != nil && !s.Terminal() {
		return errors.New("an update of ServerDock has not ended; try again when it has")
	}
	if w.cfg.SystemUpdate != nil {
		yes, err := w.cfg.SystemUpdate()
		if err != nil {
			return errors.New("whether a system update has ended could not be read")
		}
		if yes {
			return errors.New("a system update has not ended; try again when it has")
		}
	}
	if w.cfg.FirewallWaits != nil && w.cfg.FirewallWaits() {
		return errors.New("a firewall change is waiting for Keep; keep it or go back first")
	}
	if w.cfg.SSHWaits != nil && w.cfg.SSHWaits() {
		return errors.New("an SSH change is waiting for Keep; keep it or go back first")
	}
	return TooSoon(w.cfg.Data, w.cfg.Now())
}

func capital(s string) string {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return s
	}
	return string(s[0]-'a'+'A') + s[1:]
}
