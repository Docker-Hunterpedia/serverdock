package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// The system's runs of preview work (plan 0045): jobs.run_preview_step and
// previews.remove_closed. Each asks jobs.CheckPreviewStep again before anything is done.

// PreviewHooks are what previews add to the code that runs jobs; track 45-B fills them.
// What keeps a stranger's code from credentials fails closed when nil: the three job runs
// and BeforeBuild of a preview's build fail, and without NoCredential a preview pulls
// with no stored credential. The other nil functions do nothing.
type PreviewHooks struct {
	// The runs of a preview's build, Compose read and data copy.
	Build, Read, Seed func(ctx context.Context, c actions.Call, j jobs.Job) error
	// BeforeBuild is asked before any build runs. It refuses one that may not run, and sets
	// which cache and secrets the request has. It runs before serverdock.toml is read: the
	// secrets of its [build] are added afterwards, so the hook wraps req.Config.Use.
	BeforeBuild func(ctx context.Context, service int64, req *build.Request) error
	// NoGitCredential says that this service's build reads its source without a token: none
	// is then asked for, so that none is made only to be thrown away.
	NoGitCredential func(ctx context.Context, service int64) (bool, error)
	// NoCredential says that this service pulls ref without the stored registry credential.
	NoCredential func(ctx context.Context, service int64, ref string) (bool, error)
	// Deployed is told how a deploy of any service ended. The deploy's job still runs then:
	// settle does not start from it.
	Deployed func(service int64, status string)
	// BeforeRemove runs before a service's rows are deleted; an error keeps them.
	BeforeRemove func(ctx context.Context, service int64) error
	// JobDone is told of every job that ran, however it ended (also one that is retried, and
	// at shutdown), and of a build or deploy cancelled while queued. It must not block.
	JobDone func(j jobs.Job)
}

// PreviewRunReason is why the two actions may run unattended (docs/security-unattended.md,
// "Unattended destructive actions").
const PreviewRunReason = "previews: an admin switched previews on; the job touches only a project that ServerDock made for one pull request"

var errNotPreviewJob = &actions.DeniedError{Reason: "the system may run only automatic updates and the work of previews"}

// previewStepOf reads the step of a job's payload; the zero step for any other payload.
func previewStepOf(j jobs.Job) (s jobs.PreviewStep) {
	_ = json.Unmarshal(j.Payload, &s)
	return s
}

func isPreviewJob(j jobs.Job) bool {
	return j.Kind == jobs.KindPreviewRead || j.Kind == jobs.KindPreviewSeed || previewStepOf(j).Preview != 0
}

// cleanupKey carries the failed move of a system clean-up into runDelete.
type cleanupKey struct{}

// moveCleanupOf is the failed move of a clean-up job, 0 for every other job.
func moveCleanupOf(j jobs.Job) int64 {
	var p struct {
		Move int64 `json:"move"`
	}
	if j.Kind != jobs.KindServiceDelete || json.Unmarshal(j.Payload, &p) != nil {
		return 0
	}
	return p.Move
}

func (r *Runner) runSystemCleanup(ctx context.Context, j jobs.Job) error {
	var p deletePayload
	if err := agent.DecodeArgs(j.Payload, &p); err != nil {
		return errors.New("the delete job has no target")
	}
	raw, _ := json.Marshal(RunDeleteIn{Job: j.ID, Service: p.Target})
	_, err := r.cfg.Inv.Invoke(ctx, "jobs.run_move_cleanup", raw, actions.Options{RequestID: jobs.RequestID(j.ID, j.Attempt)})
	return err
}

// moveCleanup is jobs.run_move_cleanup: the job is read again, and refused unless it is the
// system's delete of what a failed move left.
func (r *Runner) moveCleanup(ctx context.Context, c actions.Call, id int64) (RunDeleteOut, error) {
	j, err := r.cfg.Jobs.Get(ctx, id)
	if err != nil {
		return RunDeleteOut{}, errors.New("the job could not be read")
	}
	var p deletePayload
	if j.Actor.Kind != string(actions.KindSystem) || j.Actor.Blob != jobs.SystemActorBlob || moveCleanupOf(j) == 0 || agent.DecodeArgs(j.Payload, &p) != nil {
		return RunDeleteOut{}, &actions.DeniedError{Reason: "move cleanup: this is not a clean-up job"}
	}
	if err := jobs.CheckMoveCleanup(ctx, r.cfg.DB.R, p.Service, p.Move); err != nil {
		return RunDeleteOut{}, err
	}
	return r.runDelete(context.WithValue(ctx, cleanupKey{}, p.Move), c, id)
}

func (r *Runner) runSystemPreview(ctx context.Context, j jobs.Job) error {
	opts := actions.Options{RequestID: jobs.RequestID(j.ID, j.Attempt)}
	action, in := "jobs.run_preview_step", any(RunPreviewIn{Job: j.ID})
	if j.Kind == jobs.KindServiceDelete {
		var p deletePayload
		if err := agent.DecodeArgs(j.Payload, &p); err != nil {
			return errors.New("the delete job has no target")
		}
		action, in = "previews.remove_closed", RunDeleteIn{Job: j.ID, Service: p.Target}
	}
	raw, _ := json.Marshal(in)
	_, err := r.cfg.Inv.Invoke(ctx, action, raw, opts)
	return err
}

// previewJob reads the job again and refuses it unless it is still preview work the
// system may do.
func (r *Runner) previewJob(ctx context.Context, id int64) (jobs.Job, error) {
	j, err := r.cfg.Jobs.Get(ctx, id)
	if err != nil {
		return j, errors.New("the job could not be read")
	}
	step := previewStepOf(j)
	if j.Actor.Kind != string(actions.KindSystem) || j.Actor.ID != "system" || j.Actor.Blob != jobs.SystemActorBlob || step.Preview == 0 {
		return j, errNotPreviewJob
	}
	var service int64
	switch j.Kind {
	case jobs.KindDeploy:
		err = r.cfg.DB.R.QueryRowContext(ctx, `SELECT service_id FROM deploys WHERE job_id = ? AND kind = 'deploy' AND actor_kind = 'system'`, id).Scan(&service)
	case jobs.KindBuild:
		err = r.cfg.DB.R.QueryRowContext(ctx, `SELECT service_id FROM builds WHERE job_id = ? AND actor_kind = 'system'`, id).Scan(&service)
	case jobs.KindServiceDelete:
		var p deletePayload
		err = agent.DecodeArgs(j.Payload, &p)
		service = p.Service
	}
	if errors.Is(err, sql.ErrNoRows) {
		return j, errNotPreviewJob
	}
	if err != nil {
		return j, errors.New("the job could not be read")
	}
	if err := jobs.CheckPreviewStep(ctx, r.cfg.DB.R, j.Kind, service, step); err != nil {
		return j, err
	}
	return j, nil
}

// RunPreviewIn is the input of jobs.run_preview_step.
type RunPreviewIn struct {
	Job int64 `json:"job"`
}

// Validate implements actions.Validator.
func (in RunPreviewIn) Validate() error {
	if in.Job < 1 {
		return errors.New("job must be a job id")
	}
	return nil
}

// RunPreviewOut is what jobs.run_preview_step returns.
type RunPreviewOut struct {
	Kind string `json:"kind"`
}

func (r *Runner) runPreviewStep(ctx context.Context, c actions.Call, id int64) (RunPreviewOut, error) {
	j, err := r.previewJob(ctx, id)
	if err != nil {
		return RunPreviewOut{}, err
	}
	var hooks PreviewHooks
	if r.cfg.Preview != nil {
		hooks = *r.cfg.Preview
	}
	var hook func(context.Context, actions.Call, jobs.Job) error
	switch j.Kind {
	case jobs.KindDeploy:
		_, err := r.exec(ctx, c, id)
		return RunPreviewOut{Kind: j.Kind}, err
	case jobs.KindBuild:
		hook = hooks.Build
	case jobs.KindPreviewRead:
		hook = hooks.Read
	case jobs.KindPreviewSeed:
		hook = hooks.Seed
	default:
		return RunPreviewOut{}, errNotPreviewJob
	}
	if hook == nil {
		return RunPreviewOut{}, errors.New("previews are not wired on this server")
	}
	return RunPreviewOut{Kind: j.Kind}, hook(ctx, c, j)
}

// previewDeleteKey marks a delete job of a preview: deleteRows checks the step again in
// its own transaction, for the service and for one that goes with it.
type previewDeleteKey struct{}

func (r *Runner) removeClosed(ctx context.Context, c actions.Call, id int64) (RunDeleteOut, error) {
	j, err := r.previewJob(ctx, id)
	if err != nil {
		return RunDeleteOut{}, err
	}
	if j.Kind != jobs.KindServiceDelete {
		return RunDeleteOut{}, errNotPreviewJob
	}
	return r.runDelete(context.WithValue(ctx, previewDeleteKey{}, previewStepOf(j)), c, id)
}

// PreviewBuild is the Build hook: the ordinary run of a build, whose deploy is queued on
// the preview path.
func (e *BuildEngine) PreviewBuild(ctx context.Context, c actions.Call, j jobs.Job) error {
	var project, name string
	err := e.DB.R.QueryRowContext(ctx, `SELECT pr.name, s.name FROM builds b JOIN services s ON s.id = b.service_id JOIN projects pr ON pr.id = s.project_id
		WHERE b.job_id = ?`, j.ID).Scan(&project, &name)
	if err != nil {
		return errors.New("the build no longer exists")
	}
	step := previewStepOf(j)
	_, err = e.runBuild(ctx, c, RunBuildIn{Job: j.ID, Service: project + "/" + name, preview: &step})
	return err
}

// cancelled tells previews of a build or deploy job that ended while queued.
func (e *BuildEngine) cancelled(ctx context.Context, job int64) {
	if e == nil || e.Preview == nil || e.Preview.JobDone == nil {
		return
	}
	// Also when the person who cancelled has gone: the job is cancelled whatever becomes of the request.
	j, err := jobs.NewStore(e.DB, nil).Get(context.WithoutCancel(ctx), job)
	if err != nil {
		e.Log.Warn("previews could not be told of a cancelled job", "job", job, "err", agent.CleanText(err.Error(), 120))
		return
	}
	e.Preview.JobDone(j)
}
