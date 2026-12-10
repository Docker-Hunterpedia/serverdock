package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"sync"
)

// Build jobs (plan 0007): one job per build, under the service's lock key. A newer
// build replaces the service's queued builds (superseded) and asks a running one to
// stop, like a deploy. The build row and the job are written in one transaction.

// Build triggers (builds.trigger).
const (
	TriggerUser    = "user"
	TriggerWebhook = "webhook"
	TriggerGitHub  = "github"
)

// MaxBuildTimeoutS bounds a build job's time budget (the build setting, plus the
// image load and the clean-up).
const MaxBuildTimeoutS = 3 * 3600

var commitRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{40}$`) })

// NewBuild is a build to queue.
type NewBuild struct {
	ServiceID int64
	Ref       string // the branch to build (already validated by the caller)
	Commit    string // 40 lowercase hex, or "" (build the branch's head)
	Trigger   string // user | webhook | github
	// StatusRepo and StatusInstallation name where GitHub commit statuses go (github only).
	StatusRepo         string
	StatusInstallation int64
	Actor              Actor
	TimeoutS           int
	// SkipSeenCommit: when Commit is set and the service already has a build of it that
	// is queued, running or succeeded, nothing is queued and Duplicate is set (a GitHub
	// delivery replayed after its delivery id was forgotten can only re-run nothing).
	SkipSeenCommit bool
	// InTx, if set, runs inside the write transaction before anything is inserted.
	InTx func(ctx context.Context, tx *sql.Tx) error
}

// BuildEnqueued is the result of EnqueueBuild.
type BuildEnqueued struct {
	BuildID int64
	Number  int
	JobID   int64
	// Duplicate: SkipSeenCommit found the commit; BuildID and Number are that build's.
	Duplicate     bool
	Superseded    []int64 // queued build jobs this one cancelled
	CancelRunning []int64 // running build jobs flagged cancel_requested (the caller closes their cancel)
}

func (n NewBuild) validate() error {
	switch {
	case n.ServiceID <= 0:
		return invalid("service id")
	case n.Ref == "" || len(n.Ref) > 255:
		return invalid("ref")
	case n.Commit != "" && !commitRe().MatchString(n.Commit):
		return invalid("commit must be 40 lowercase hex characters")
	case n.TimeoutS < 60 || n.TimeoutS > MaxBuildTimeoutS:
		return invalid("timeout_s must be 60..%d", MaxBuildTimeoutS)
	}
	switch n.Trigger {
	case TriggerUser, TriggerWebhook, TriggerGitHub:
	default:
		return invalid("unknown trigger %q", n.Trigger)
	}
	if (n.Trigger == TriggerGitHub) != (n.StatusRepo != "") {
		return invalid("commit statuses go to a repository only for github builds")
	}
	return n.Actor.validate()
}

// ReasonSuperseded is the cancel reason of a build or deploy replaced by a newer one.
const ReasonSuperseded = "superseded"

// EnqueueBuild queues a build in one transaction: the build row, its job, and the
// supersede of the service's other builds.
func (s *Store) EnqueueBuild(ctx context.Context, n NewBuild) (BuildEnqueued, error) {
	if err := n.validate(); err != nil {
		return BuildEnqueued{}, err
	}
	lock := LockKey(n.ServiceID)
	now := s.now()
	var out BuildEnqueued
	err := s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		out = BuildEnqueued{}
		if pending, err := deletePending(ctx, tx, lock); err != nil {
			return err
		} else if pending {
			return ErrServiceDeleting
		}
		if n.InTx != nil {
			if err := n.InTx(ctx, tx); err != nil {
				return err
			}
		}
		if n.SkipSeenCommit && n.Commit != "" {
			var id int64
			var num int
			err := tx.QueryRowContext(ctx, `SELECT id, number FROM builds WHERE service_id = ? AND commit_sha = ? AND status IN ('queued', 'running', 'succeeded')
				ORDER BY id DESC LIMIT 1`, n.ServiceID, n.Commit).Scan(&id, &num)
			switch {
			case err == nil:
				out.BuildID, out.Number, out.Duplicate = id, num, true
				return nil
			case !errors.Is(err, sql.ErrNoRows):
				return err
			}
		}
		if err := pruneFinished(ctx, tx, now); err != nil {
			return err
		}
		// Supersede: queued builds end superseded; a running one is asked to stop.
		rows, err := tx.QueryContext(ctx, `SELECT id, state FROM jobs WHERE lock_key = ? AND kind = 'build' AND state IN ('queued', 'running') ORDER BY id`, lock)
		if err != nil {
			return err
		}
		type jr struct {
			id    int64
			state string
		}
		var list []jr
		for rows.Next() {
			var j jr
			if err := rows.Scan(&j.id, &j.state); err != nil {
				rows.Close()
				return err
			}
			list = append(list, j)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, j := range list {
			st, err := s.cancelTx(ctx, tx, j.id, ReasonSuperseded)
			if err != nil {
				return err
			}
			if st == StateRunning {
				out.CancelRunning = append(out.CancelRunning, j.id)
			} else {
				out.Superseded = append(out.Superseded, j.id)
			}
		}
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(number), 0) + 1 FROM builds WHERE service_id = ?`, n.ServiceID).Scan(&out.Number); err != nil {
			return err
		}
		ts := FormatTime(now)
		var commit, repo, inst any
		if n.Commit != "" {
			commit = n.Commit
		}
		if n.StatusRepo != "" {
			repo, inst = n.StatusRepo, n.StatusInstallation
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO builds(service_id, number, status, trigger, ref, commit_sha, status_repo, status_installation, actor_kind, actor_id, created_at)
			VALUES (?, ?, 'queued', ?, ?, ?, ?, ?, ?, ?, ?)`, n.ServiceID, out.Number, n.Trigger, n.Ref, commit, repo, inst, n.Actor.Kind, n.Actor.ID, ts)
		if err != nil {
			return err
		}
		if out.BuildID, err = res.LastInsertId(); err != nil {
			return err
		}
		payload, _ := json.Marshal(struct {
			Build int64 `json:"build"`
		}{out.BuildID})
		out.JobID, err = insertJob(ctx, tx, NewJob{Kind: KindBuild, LockKey: lock, Actor: n.Actor, Payload: payload, TimeoutS: n.TimeoutS}, now)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE builds SET job_id = ? WHERE id = ?`, out.JobID, out.BuildID)
		return err
	})
	return out, err
}

// EnqueueBuild queues a build (see Store.EnqueueBuild), closes the in-memory cancel
// of the running build it replaced, and wakes the scheduler.
func (s *Scheduler) EnqueueBuild(ctx context.Context, n NewBuild) (BuildEnqueued, error) {
	out, err := s.cfg.Store.EnqueueBuild(ctx, n)
	if err != nil {
		return out, err
	}
	for _, id := range out.CancelRunning {
		s.cancelRunning(id, ReasonSuperseded)
	}
	if !out.Duplicate {
		s.Notify()
	}
	return out, nil
}

// SetBuildLimit sets the build concurrency (Store.SetBuildLimit) and wakes the
// scheduler, so a build that waited for a free slot starts at once.
func (s *Scheduler) SetBuildLimit(n int) {
	s.cfg.Store.SetBuildLimit(n)
	s.Notify()
}
