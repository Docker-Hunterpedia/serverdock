package previews

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Removing a preview. The button, the daily age check and a missing base project only mark
// the row; Settle queues the deletes (plan 0045, "Removing").

// remove marks the preview for removal by the button. It starts again only by a reopen or
// Rebuild. Pressed again, it retries a delete that failed.
func (d Deps) remove(ctx context.Context, in NumberIn) (PreviewOut, error) {
	return d.change(ctx, in, func(tx *sql.Tx, r row) error {
		if r.state == "closed" {
			return nil
		}
		return endRow(ctx, tx, r, reasonRemoved, d.stamp())
	})
}

// endRow sets an open row on its way out for reason. A row that holds nothing is closed at
// once. One closed at the provider keeps that: only a reopen brings it back. updated_at
// always moves, since a delete that failed before it is tried again. event_at is the
// provider's and is not touched.
func endRow(ctx context.Context, tx *sql.Tx, r row, reason, now string) error {
	if r.state == "removing" && (r.reason == reasonClosed || r.reason == reasonBaseGone) {
		reason = r.reason
	}
	if (r.state == "waiting" || r.state == "limit") && !r.hasProject && r.approved == "" && !r.hasRead {
		_, err := tx.ExecContext(ctx, `UPDATE previews SET state = 'closed', reason_code = ?1, reason = NULL, closed_at = ?2, updated_at = ?2 WHERE id = ?3`, reason, now, r.id)
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE previews SET state = 'removing', reason_code = ?, reason = NULL, updated_at = ? WHERE id = ?`, reason, now, r.id)
	return err
}

// remove queues the delete of each service of a preview that is being removed, databases
// last, and closes the row when nothing is left. A delete that failed is not repeated until
// updated_at moves: at a start, daily or by the button.
func (s *settling) remove() error {
	reading, err := s.exists(`SELECT 1 FROM jobs WHERE lock_key = ? AND state IN ('queued', 'running')`, jobs.PreviewLockKey(s.id))
	if err != nil {
		return err
	}
	if reading {
		// Also with no program to delete, whose delete would stop it too: a copy can take hours.
		after, err := s.p.Jobs.CancelPreviewWorkTx(s.ctx, s.tx, s.id)
		if err != nil {
			return err
		}
		s.after = append(s.after, after)
		// One that was only queued is gone now, and nothing would settle the row again.
		if reading, err = s.exists(`SELECT 1 FROM jobs WHERE lock_key = ? AND state IN ('queued', 'running')`, jobs.PreviewLockKey(s.id)); err != nil {
			return err
		}
	}
	if s.project != 0 {
		// Only the project made for this preview. Read again by every delete job.
		own, err := s.exists(`SELECT 1 FROM projects WHERE id = ?1 AND environment = 'pr-' || ?2 AND environment_of = ?3`, s.project, s.number, s.base)
		if err != nil {
			return err
		}
		if !own {
			s.alert("its project is no longer the one made for it, so nothing was deleted")
			return s.set("removing", "the project is not this preview's: nothing was deleted")
		}
		services, err := s.services()
		if err != nil {
			return err
		}
		if len(services) > 0 {
			revoked, err := s.exists(`SELECT 1 FROM servers WHERE name = ? COLLATE NOCASE AND state = 'revoked'`, s.server)
			if err != nil {
				return err
			}
			if !revoked {
				return s.deleteServices(services, reading)
			}
			// No delete job can reach it, and it would hold its place for good.
			if reading {
				return nil
			}
			if refused, err := s.forget(services); err != nil || refused != "" {
				if err != nil {
					return err
				}
				s.alert(refused)
				return s.set("removing", refused)
			}
		}
		if reading {
			return nil
		}
		if _, err := s.tx.ExecContext(s.ctx, `DELETE FROM projects WHERE id = ?`, s.project); err != nil {
			return err
		}
		s.project = 0
	}
	if reading {
		return nil
	}
	return s.finish()
}

// forget removes the rows of the services of a preview on a revoked server, all or none.
// What runs there is left as it is.
func (s *settling) forget(services []service) (refused string, err error) {
	var after []func()
	refused, err = s.attempt(func() error {
		for _, x := range services {
			f, err := s.p.Kit.Forget(s.ctx, s.tx, x.id)
			if err != nil {
				return err
			}
			after = append(after, f)
		}
		return nil
	})
	if err != nil || refused != "" {
		return refused, err
	}
	s.after = append(s.after, after...)
	return "", nil
}

func (s *settling) deleteServices(services []service, reading bool) error {
	programs := slices.ContainsFunc(services, func(x service) bool { return x.engine == "" })
	var failed, cause string
	for _, x := range services {
		if x.engine != "" && (programs || reading) {
			continue // after the programs, and after a copy of data has stopped
		}
		lock := jobs.LockKey(x.id)
		var state, text, finished string
		err := s.tx.QueryRowContext(s.ctx, `SELECT state, ifnull(error, ''), ifnull(finished_at, '') FROM jobs WHERE lock_key = ? AND kind = ? ORDER BY id DESC LIMIT 1`,
			lock, jobs.KindServiceDelete).Scan(&state, &text, &finished)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		case state == jobs.StateQueued || state == jobs.StateRunning:
			continue
		case state != jobs.StateSucceeded && text != interruptedText && finished >= s.updated:
			failed = "removing " + x.name + " failed: it is tried again daily, or press Remove"
			// The job's own words, on the page only: no alert and no status carries them.
			if c := agent.CleanText(text, 160); c != "" {
				cause = x.name + ": " + c
			}
			continue
		}
		var project string
		var grace int
		if err := s.tx.QueryRowContext(s.ctx, `SELECT pr.name, sv.stop_grace_s FROM services sv JOIN projects pr ON pr.id = sv.project_id WHERE sv.id = ?`, x.id).Scan(&project, &grace); err != nil {
			return err
		}
		reason, err := s.attempt(func() error {
			_, after, err := s.p.Jobs.EnqueuePreviewDeleteTx(s.ctx, s.tx, jobs.PreviewStep{Preview: s.id, Commit: s.head},
				jobs.NewDelete{ServiceID: x.id, Target: project + "/" + x.name, StopGraceS: grace})
			if err == nil {
				s.after = append(s.after, after)
			}
			return err
		})
		if err != nil {
			return err
		}
		if reason != "" {
			failed = "removing " + x.name + " failed: " + reason
		}
	}
	if failed != "" {
		// The alert names the preview and what is still there.
		left := make([]string, len(services))
		for i, x := range services {
			left[i] = x.name
		}
		s.alert(fmt.Sprintf("%s. Still there: the services %s of project %s, with their volumes", failed, strings.Join(left, ", "), projectName(s.base, s.baseID, s.number)))
	}
	if cause != "" {
		failed += " (" + cause + ")"
	}
	return s.set("removing", failed)
}

// finish closes a row whose last service is gone, or starts it again when its pull request
// was reopened meanwhile.
func (s *settling) finish() error {
	now := s.stamp()
	if _, err := s.tx.ExecContext(s.ctx, `UPDATE previews SET applied_sha = NULL, applied_at = NULL, read_sha = NULL, compose_file = NULL, seeded_at = NULL, seed_started_at = NULL, seed_from = NULL,
		retries = 0, reason = NULL, approved_sha = NULL, approved_by = NULL, approved_at = NULL, updated_at = ? WHERE id = ?`, now, s.id); err != nil {
		return err
	}
	s.updated = now // a read cancelled for the removal is not this round's outcome
	s.applied, s.appliedAt, s.readSHA, s.seededAt, s.seedFrom, s.retries, s.approved = "", "", "", "", "", 0, ""
	if s.p.Resolve != nil {
		key := s.alertKey()
		s.after = append(s.after, func() { s.p.Resolve(key) })
	}
	if s.reasonCode == reasonReopened && s.hasSettings {
		state := "creating"
		// The approval ended with the preview, whatever commit it named.
		if s.fork {
			state = "waiting"
		}
		if _, err := s.tx.ExecContext(s.ctx, `UPDATE previews SET state = ?, reason_code = NULL WHERE id = ?`, state, s.id); err != nil {
			return err
		}
		s.state, s.reasonCode = state, ""
		if state == "waiting" {
			return nil
		}
		return s.make()
	}
	_, err := s.tx.ExecContext(s.ctx, `UPDATE previews SET state = 'closed', closed_at = ? WHERE id = ?`, now, s.id)
	s.state = "closed"
	// A place is free.
	p, ctx := s.p, s.ctx
	s.after = append(s.after, func() { p.settleWaiting(ctx, "") })
	return err
}

func (s *settling) alertKey() string { return fmt.Sprintf("preview-removal:%d", s.id) }

func (s *settling) alert(why string) {
	s.p.log().Error("a preview could not be removed", "preview", s.id, "why", agent.CleanText(why, 200))
	if s.p.Alert == nil {
		return
	}
	key, title := s.alertKey(), "Removal of a preview failed: "+projectName(s.base, s.baseID, s.number)
	s.after = append(s.after, func() { s.p.Alert(key, title, why) })
}
