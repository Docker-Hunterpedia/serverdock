package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// The system actor's path for the work of previews (plan 0045), beside autoupdate.go. An
// admin switched previews on; a job touches only a project that ServerDock made for one
// pull request. CheckPreviewStep says whether that holds: it is asked in the transaction
// that queues a job and again when the job runs. Preview work has low priority (Pick) and
// never stops a running restore test.

// PreviewStep is what every preview job carries in its payload: the preview and the commit.
type PreviewStep struct {
	Preview int64  `json:"preview,omitempty"`
	Commit  string `json:"commit,omitempty"`
}

// PreviewLockKey is the lock key of the preview jobs that have no service: preview_read and
// preview_seed.
func PreviewLockKey(preview int64) string { return fmt.Sprintf("preview:%d", preview) }

func previewRefused(reason string) error {
	return &actions.DeniedError{Reason: "preview: " + reason}
}

// CheckPreviewStep refuses (actions.ErrDenied) work of kind that the system may not do for
// the preview now. service is 0 for preview_read and preview_seed, which have none.
//
//   - Every kind: the preview is not closed, and the service is one of its project's.
//   - A delete: the preview is being removed, and the project is still the preview's own:
//     its id, environment pr-<number> and environment_of the base project. It needs no
//     admin, so that removing always works.
//   - Everything else: previews are on for the base project and the person who switched
//     them on is still an administrator; the commit is the one wanted now, which for a fork
//     or bot is the one an administrator approved, with forks still allowed, and the
//     preview's project is not on the panel's own server.
func CheckPreviewStep(ctx context.Context, q RowQuerier, kind string, service int64, step PreviewStep) error {
	switch kind {
	case KindDeploy, KindBuild, KindServiceDelete:
		if service <= 0 {
			return previewRefused("the job has no service")
		}
	case KindPreviewRead, KindPreviewSeed:
		if service != 0 {
			return previewRefused("the job has a service")
		}
	default:
		return previewRefused("not a kind of preview work")
	}
	var state, head, approved string
	var fork, hasProject, inProject, own, enabled, approver, elsewhere bool
	err := q.QueryRowContext(ctx, `SELECT p.state, p.head_sha, COALESCE(p.approved_sha, ''), p.fork, p.project_id IS NOT NULL,
		EXISTS (SELECT 1 FROM services s WHERE s.id = ?2 AND s.project_id = p.project_id),
		EXISTS (SELECT 1 FROM services s JOIN projects pr ON pr.id = s.project_id WHERE s.id = ?2 AND pr.id = p.project_id
			AND pr.environment = 'pr-' || p.number AND pr.environment_of = p.base_project),
		EXISTS (SELECT 1 FROM preview_settings x JOIN projects b ON b.id = x.project_id JOIN users u ON u.id = x.enabled_by
			WHERE b.name = p.base_project AND x.enabled = 1 AND (p.fork = 0 OR x.forks = 1) AND u.scope = 'admin' AND u.removed_at IS NULL),
		EXISTS (SELECT 1 FROM users u WHERE u.id = p.approved_by AND u.scope = 'admin' AND u.removed_at IS NULL),
		EXISTS (SELECT 1 FROM projects pr WHERE pr.id = p.project_id AND pr.server_name IS NOT NULL)
		FROM previews p WHERE p.id = ?1 AND p.state <> 'closed'`, step.Preview, service).
		Scan(&state, &head, &approved, &fork, &hasProject, &inProject, &own, &enabled, &approver, &elsewhere)
	if errors.Is(err, sql.ErrNoRows) {
		return previewRefused("there is no open preview")
	}
	if err != nil {
		return err
	}
	if kind == KindServiceDelete {
		switch {
		case state != "removing":
			return previewRefused("the preview is not being removed")
		case !own:
			return previewRefused("the service is not in the project that was made for this preview")
		}
		return nil
	}
	wanted := head
	if fork {
		wanted = approved
	}
	switch {
	case state == "removing" || state == "limit":
		return previewRefused("the preview is " + state)
	case service != 0 && !inProject:
		return previewRefused("the service is not one of the preview's")
	case kind == KindPreviewSeed && !hasProject:
		return previewRefused("the preview has no project")
	case !enabled:
		return previewRefused("previews are off, or the person who switched them on is no longer an administrator")
	case fork && hasProject && !elsewhere:
		return previewRefused("a fork's preview does not run on the panel's own server")
	case fork && !approver:
		return previewRefused("nobody who is an administrator approved this commit")
	case wanted == "" || step.Commit != wanted:
		return previewRefused("the commit is not the one wanted now")
	}
	return nil
}

var previewActor = Actor{Kind: systemActor, ID: systemActor, Blob: SystemActorBlob}

// The enqueues of the preview path are the ordinary ones with the system actor, the step in
// the payload and the check in their transaction; a caller records its own state in InTx.
// None of them stops a running restore test.

// EnqueuePreviewDeploy queues a deploy of a preview's service, replacing its older ones.
func (s *Scheduler) EnqueuePreviewDeploy(ctx context.Context, step PreviewStep, n NewDeploy) (Enqueued, error) {
	n.Kind, n.Actor, n.SourceDeployID, n.Confirm, n.Adoption, n.After, n.preview = "deploy", previewActor, 0, "", 0, nil, &step
	out, err := s.cfg.Store.EnqueueDeploy(ctx, n)
	if err != nil {
		return out, err
	}
	s.previewQueued(ReasonSuperseded, out.CancelRunning)
	return out, nil
}

// EnqueuePreviewBuild is EnqueuePreviewDeploy for a build. The commit built is the step's.
func (s *Scheduler) EnqueuePreviewBuild(ctx context.Context, step PreviewStep, n NewBuild) (BuildEnqueued, error) {
	n.Actor, n.Commit, n.SkipSeenCommit, n.Upload, n.preview = previewActor, step.Commit, false, nil, &step
	out, err := s.cfg.Store.EnqueueBuild(ctx, n)
	if err != nil {
		return out, err
	}
	s.previewQueued(ReasonSuperseded, out.CancelRunning)
	return out, nil
}

// EnqueuePreviewDelete queues the delete of one service of a preview that is being removed,
// with its volumes.
func (s *Scheduler) EnqueuePreviewDelete(ctx context.Context, step PreviewStep, n NewDelete) (Deleted, error) {
	n.Actor, n.DeleteVolumes, n.preview = previewActor, true, &step
	out, err := s.cfg.Store.EnqueueDelete(ctx, n)
	if err != nil {
		return out, err
	}
	s.previewQueued(ReasonDeleted, out.CancelRunning)
	return out, nil
}

// EnqueuePreviewJob queues a preview_read or a preview_seed under the preview's lock key.
func (s *Scheduler) EnqueuePreviewJob(ctx context.Context, kind string, step PreviewStep, timeoutS int) (int64, error) {
	if kind != KindPreviewRead && kind != KindPreviewSeed {
		return 0, invalid("unknown preview job kind %q", kind)
	}
	if timeoutS <= 0 || timeoutS > 24*3600 {
		return 0, invalid("timeout_s must be 1..86400")
	}
	st := s.cfg.Store
	var id int64
	err := st.st.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := CheckPreviewStep(ctx, tx, kind, 0, step); err != nil {
			return err
		}
		now := st.now()
		if err := pruneFinished(ctx, tx, now); err != nil {
			return err
		}
		payload, _ := json.Marshal(step)
		var err error
		id, err = insertJob(ctx, tx, NewJob{Kind: kind, LockKey: PreviewLockKey(step.Preview), Actor: previewActor, Payload: payload, TimeoutS: timeoutS, low: true}, now)
		return err
	})
	if err != nil {
		return 0, err
	}
	s.Notify()
	return id, nil
}

func (s *Scheduler) previewQueued(reason string, running []int64) {
	for _, id := range running {
		s.cancelRunning(id, reason)
	}
	s.Notify()
}
