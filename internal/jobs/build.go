package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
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

// MaxBuildTimeoutS bounds a build job's time budget: the build setting, the image load
// and the clean-up, and up to an hour of sending the image to another server (plan 0045).
const MaxBuildTimeoutS = 4 * 3600

var commitRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{40}$`) })

// BuildNext is what the transaction that ends a good build queues (plan 0045, for 0046). It
// is a value in the build job's payload, so that a restart does not lose it.
type BuildNext struct {
	Kind string `json:"kind"`
	ID   int64  `json:"id,omitempty"`
}

// NewBuild is a build to queue.
type NewBuild struct {
	ServiceID int64
	Ref       string // the branch to build (already validated by the caller)
	Commit    string // 40 lowercase hex, or "" (build the branch's head)
	Trigger   string // user | webhook | github
	// StatusRepo and StatusInstallation name where GitHub commit statuses go (github only).
	StatusRepo         string
	StatusInstallation int64
	// StatusProvider (gitlab, gitea or bitbucket), StatusHost and StatusRepo name where
	// the statuses of another host go, frozen here so an edited source cannot redirect
	// them.
	StatusProvider string
	StatusHost     string
	Actor          Actor
	TimeoutS       int
	// SkipSeenCommit: when Commit is set and the service already has a build of it that
	// is queued, running or succeeded, nothing is queued and Duplicate is set (a GitHub
	// delivery replayed after its delivery id was forgotten can only re-run nothing).
	SkipSeenCommit bool
	// Upload, if set, makes a build of an uploaded folder instead of a fetch (plan 0044).
	Upload *BuildUpload
	// InTx, if set, runs inside the write transaction before anything is inserted.
	InTx func(ctx context.Context, tx *sql.Tx) error
	// Next, when set, is queued by the end of a good build instead of the service's deploy.
	Next *BuildNext
	// CommitNamed: who asked chose Commit, so this is not the branch's newest (plan 0066 E4).
	CommitNamed bool
	// Low marks a build that ServerDock caught up (plan 0066): it and its deploy go after
	// what a person or a push asked for (builds.caught_up).
	Low bool
	// preview marks a build of the preview path (preview.go).
	preview *PreviewStep
}

// BuildUpload names the upload a build is made from.
type BuildUpload struct {
	ID     string // 32 characters, as the upload got it
	SHA256 string // of what was sent, 64 hex
	Bytes  int64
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
	if u := n.Upload; u != nil && (len(u.ID) != 32 || len(u.SHA256) != 64 || strings.Trim(u.SHA256, "0123456789abcdef") != "" || u.Bytes < 1 || n.Commit != "") {
		return invalid("an upload needs its id, the hash and size of what was sent, and no commit")
	}
	switch n.Trigger {
	case TriggerUser, TriggerWebhook, TriggerGitHub:
	default:
		return invalid("unknown trigger %q", n.Trigger)
	}
	switch n.StatusProvider {
	case "":
		if n.StatusHost != "" || (n.Trigger == TriggerGitHub) != (n.StatusRepo != "") {
			return invalid("commit statuses go to a repository only for github builds")
		}
	case "gitlab", "gitea", "bitbucket":
		if n.StatusHost == "" || n.StatusRepo == "" || n.StatusInstallation != 0 || n.Trigger == TriggerGitHub {
			return invalid("commit statuses need a host and a repository, and are not a github build's")
		}
	default:
		return invalid("unknown status provider")
	}
	if n.preview != nil {
		return nil
	}
	return n.Actor.validate()
}

// EnqueueBuildTx is EnqueueBuild in the caller's write transaction: a move's build is queued
// with the move's rows (plan 0046). It is for a new service, which has no build to supersede.
func (s *Scheduler) EnqueueBuildTx(ctx context.Context, tx *sql.Tx, n NewBuild) (BuildEnqueued, error) {
	if err := n.validate(); err != nil {
		return BuildEnqueued{}, err
	}
	return s.cfg.Store.enqueueBuildTx(ctx, tx, n)
}

// ReasonSuperseded is the cancel reason of a build or deploy replaced by a newer one.
const ReasonSuperseded = "superseded"

// EnqueueBuild queues a build in one transaction: the build row, its job, and the
// supersede of the service's other builds.
func (s *Store) EnqueueBuild(ctx context.Context, n NewBuild) (BuildEnqueued, error) {
	if err := n.validate(); err != nil {
		return BuildEnqueued{}, err
	}
	var out BuildEnqueued
	err := s.st.WriteTx(ctx, func(tx *sql.Tx) (err error) {
		out, err = s.enqueueBuildTx(ctx, tx, n)
		return err
	})
	if err != nil {
		return BuildEnqueued{}, err
	}
	return out, nil
}

// enqueueBuildTx is EnqueueBuild inside the caller's write transaction. The caller has checked n.
func (s *Store) enqueueBuildTx(ctx context.Context, tx *sql.Tx, n NewBuild) (BuildEnqueued, error) {
	lock, now := LockKey(n.ServiceID), s.now()
	var out BuildEnqueued
	if err := refusePending(ctx, tx, KindBuild, lock); err != nil {
		return out, err
	}
	if n.preview != nil {
		if err := CheckPreviewStep(ctx, tx, KindBuild, n.ServiceID, *n.preview); err != nil {
			return out, err
		}
	}
	if n.InTx != nil {
		if err := n.InTx(ctx, tx); err != nil {
			return out, err
		}
	}
	if n.SkipSeenCommit && n.Commit != "" {
		// Plan 0066 E2: a push that queues a build, or names one that exists, is handled.
		if _, err := tx.ExecContext(ctx, `UPDATE git_sources SET seen_sha = ? WHERE service_id = ?`, n.Commit, n.ServiceID); err != nil {
			return out, err
		}
		var id int64
		var num int
		err := tx.QueryRowContext(ctx, `SELECT id, number FROM builds WHERE service_id = ? AND commit_sha = ? AND status IN ('queued', 'running', 'succeeded')
			ORDER BY id DESC LIMIT 1`, n.ServiceID, n.Commit).Scan(&id, &num)
		switch {
		case err == nil:
			out.BuildID, out.Number, out.Duplicate = id, num, true
			return out, nil
		case !errors.Is(err, sql.ErrNoRows):
			return out, err
		}
	}
	if err := RefuseLocked(ctx, tx, n.ServiceID, KindBuild, false); err != nil {
		return out, err
	}
	if err := pruneFinished(ctx, tx, now); err != nil {
		return out, err
	}
	// Supersede: queued builds end superseded; a running one is asked to stop.
	rows, err := tx.QueryContext(ctx, `SELECT id, state FROM jobs WHERE lock_key = ? AND kind = 'build' AND state IN ('queued', 'running') ORDER BY id`, lock)
	if err != nil {
		return out, err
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
			return out, err
		}
		list = append(list, j)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return out, err
	}
	rows.Close()
	for _, j := range list {
		st, err := s.cancelTx(ctx, tx, j.id, ReasonSuperseded)
		if err != nil {
			return out, err
		}
		if st == StateRunning {
			out.CancelRunning = append(out.CancelRunning, j.id)
		} else {
			out.Superseded = append(out.Superseded, j.id)
		}
	}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(number), 0) + 1 FROM builds WHERE service_id = ?`, n.ServiceID).Scan(&out.Number); err != nil {
		return out, err
	}
	ts := FormatTime(now)
	var commit, repo, inst, provider, host any
	if n.Commit != "" {
		commit = n.Commit
	}
	switch {
	case n.StatusProvider != "":
		repo, provider, host = n.StatusRepo, n.StatusProvider, n.StatusHost
	case n.StatusRepo != "":
		repo, inst = n.StatusRepo, n.StatusInstallation
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO builds(service_id, number, status, trigger, ref, commit_sha, status_repo, status_installation, status_provider, status_host, actor_kind, actor_id, created_at, commit_named, caught_up)
		VALUES (?, ?, 'queued', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, n.ServiceID, out.Number, n.Trigger, n.Ref, commit, repo, inst, provider, host, n.Actor.Kind, n.Actor.ID, ts,
		n.CommitNamed || n.Trigger == TriggerUser && n.Commit != "", n.Low)
	if err != nil {
		return out, err
	}
	if out.BuildID, err = res.LastInsertId(); err != nil {
		return out, err
	}
	payload, _ := json.Marshal(struct {
		Build int64 `json:"build"`
		*PreviewStep
		Next *BuildNext `json:"next,omitempty"`
	}{out.BuildID, n.preview, n.Next})
	out.JobID, err = insertJob(ctx, tx, NewJob{Kind: KindBuild, LockKey: lock, Actor: n.Actor, Payload: payload, TimeoutS: n.TimeoutS, low: n.preview != nil || n.Low}, now)
	if err != nil {
		return out, err
	}
	if u := n.Upload; u != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE builds SET source = 'upload', upload_id = ?, upload_sha256 = ?, upload_bytes = ? WHERE id = ?`, u.ID, u.SHA256, u.Bytes, out.BuildID); err != nil {
			return out, err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE builds SET job_id = ? WHERE id = ?`, out.JobID, out.BuildID)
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
		s.yieldTests(ctx)
		s.Notify()
	}
	return out, nil
}
