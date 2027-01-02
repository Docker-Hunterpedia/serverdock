package deploy

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// This file is the queuing side of a deploy (plan 0004 step 8a): services.deploy,
// the deploy that services.create can start, and deploys.cancel. The runner
// (runner.go) is the other side; nothing here touches Docker.

// SessionGoneMessage is what a caller whose session was signed out between the
// authorisation and the enqueue is told (jobs.ErrActorSessionGone).
const SessionGoneMessage = "your session was signed out; sign in again"

// DeployQueue is the scheduler's queuing side: *jobs.Scheduler.
type DeployQueue interface {
	EnqueueDeploy(ctx context.Context, n jobs.NewDeploy) (jobs.Enqueued, error)
	Enqueue(ctx context.Context, n jobs.NewJob) (int64, error)
	EnqueueDelete(ctx context.Context, n jobs.NewDelete) (jobs.Deleted, error)
	CancelDeploy(ctx context.Context, id int64, reason string, forbidden []string) (string, error)
}

// DeployOut is the output of services.deploy (and the "deploy" part of
// services.create with deploy:true): the deploy was queued, not run.
type DeployOut struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Deploy  int    `json:"deploy" doc:"the deploy's number within the service"`
	Job     int64  `json:"job"`
	Status  string `json:"status" doc:"queued: the deploy runs when the scheduler picks it; poll deploys.get"`
	// Superseded is how many queued deploys of this service this one replaced.
	Superseded int `json:"superseded,omitempty"`
	// Warning is what a rollback does not undo.
	Warning string `json:"warning,omitempty" doc:"of a rollback: later deploys ran a command that may have changed the database"`
	// StaticDir is set by a rollback of a static site.
	StaticDir string `json:"static_dir,omitempty" doc:"a rollback of a static site: the folder it publishes, that of the version rolled back to"`
}

// ServiceDeployIn is the input of services.deploy.
type ServiceDeployIn struct {
	Service  string  `json:"service" doc:"<project>/<service>"`
	ImageRef *string `json:"image_ref,omitempty" doc:"another tag or digest of the service's current repository (changing the repository needs services.set_source)"`
	Start    bool    `json:"start,omitempty" doc:"of a stopped service: also start it. An API token has to say true; what an administrator stopped needs an administrator"`
}

// Validate implements actions.Validator.
func (in ServiceDeployIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.ImageRef != nil {
		if _, err := policy.ParseRef(*in.ImageRef); err != nil {
			return errors.New("image_ref: " + err.Error())
		}
	}
	return nil
}

// CancelIn is the input of deploys.cancel.
type CancelIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Number  int    `json:"number" doc:"the deploy's number"`
}

// Validate implements actions.Validator.
func (in CancelIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.Number < 1 {
		return errors.New("number must be 1 or more")
	}
	return nil
}

// CancelOut is the output of deploys.cancel.
type CancelOut struct {
	Service string `json:"service"`
	Number  int    `json:"number"`
	// Status is "cancelled" (a queued deploy, ended now) or "cancelling" (a running
	// one, which stops at its next cancellable point).
	Status string `json:"status"`
}

// snapshotOf is the snapshot of a plain deploy of image: the service's settings now,
// with the configuration f (env version, mounts, limits) frozen in it.
func (d *svcDeps) snapshotOf(r svcRow, image string, f frozen) Snapshot {
	s := Snapshot{
		V: SnapshotVersion, ImageRef: image,
		Health: SnapHealth{Kind: r.healthKind, Path: r.healthPath.String, TimeoutS: r.timeoutS, Passes: r.passes},
		DrainS: r.drainS, StopGraceS: r.graceS,
	}
	if r.containerPort.Valid {
		s.ContainerPort = int(r.containerPort.Int64)
	}
	f.apply(&s, r.strategy, false)
	return s
}

// checkFrozen runs in an enqueue's transaction: the configuration must still be the
// one the snapshot was made from (withEnv: including the env version), and the
// variables must not have been lost meanwhile.
func checkFrozen(ctx context.Context, tx *sql.Tx, service int64, was frozen, withEnv bool) (frozen, error) {
	cur, err := loadFrozen(ctx, tx, service)
	if err != nil {
		return cur, err
	}
	if err := cur.refuseLost(); err != nil {
		return cur, err
	}
	if err := checkContainers(ctx, tx, service, cur); err != nil {
		return cur, err
	}
	if !was.equal(cur.comparable(was), withEnv) {
		return cur, actions.Conflict("%s", changedMessage)
	}
	return cur, nil
}

// versionsKeptMessage is why stop-first work and restarts are refused while a
// failed stop-first deploy left its candidate running next to a stopped previous
// version (needs_attention = versions_kept): starting or replacing either one could
// run two versions of a service that must never run twice.
const versionsKeptMessage = "two versions of this service may be running, or a database helper could not be removed (a deploy or an upgrade was left unfinished); ServerDock settles this by itself (it checks after each job and at every start); try again in a minute, and if it stays, restart ServerDock or Docker"

// keptCheck refuses, in the transaction that would queue it, a stop-first deploy
// while the service is flagged versions_kept. Blue-green may go on: it runs two
// versions by design and its commit clears the flag.
func keptCheck(ctx context.Context, tx *sql.Tx, service int64, strategy string) error {
	if strategy != jobs.StrategyStopFirst {
		return nil
	}
	var attention sql.NullString
	var active int64
	if err := tx.QueryRowContext(ctx, `SELECT needs_attention, COALESCE(active_deploy_id, 0) FROM services WHERE id = ?`, service).Scan(&attention, &active); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return actions.NotFound("the service no longer exists")
		}
		return err
	}
	if attention.Valid && attention.String == AttentionVersionsKept {
		// Plan 0054: "Deploy again" after a restore; the job itself looks at the containers.
		restored, err := restoredNotDeployed(ctx, tx, active)
		if err != nil {
			return err
		}
		if !restored {
			return actions.Conflict("%s", versionsKeptMessage)
		}
	}
	return nil
}

// queueDeploy enqueues a deploy of service row r with image (the reference the
// snapshot records) as c.Actor, in one transaction that also records the new
// image reference as the service's desired one (so a later plain deploy does not
// go back to the old tag). The caller has checked the image against the policy.
func (d *svcDeps) queueDeploy(ctx context.Context, c actions.Call, r svcRow, image string) (DeployOut, error) {
	if d.Jobs == nil {
		return DeployOut{}, actions.Unavailable("deploys are not available on this server")
	}
	if err := d.serverGate(ctx, r.id); err != nil {
		return DeployOut{}, err
	}
	f, err := loadFrozen(ctx, d.DB.R, r.id)
	if err != nil {
		return DeployOut{}, err
	}
	if err := f.refuseLost(); err != nil {
		return DeployOut{}, err
	}
	snap := d.snapshotOf(r, image, f)
	if err := d.pinFrom(ctx, r.id, r.project+"/"+r.name, r.imageRef, &snap); err != nil {
		return DeployOut{}, err
	}
	if err := snap.Validate(); err != nil {
		return DeployOut{}, actions.InvalidInput("%v", err)
	}
	raw, err := snap.Marshal()
	if err != nil {
		return DeployOut{}, err
	}
	// In the enqueue's transaction: the service must still have the image this
	// request read (an admin's services.set_source in between wins: a write token
	// cannot undo it), and a new tag becomes the service's desired image.
	setImage := func(ctx context.Context, tx *sql.Tx) error {
		if err := d.queueCheck(ctx, tx, r.id, snap, c.Actor); err != nil {
			return err
		}
		if _, err := checkFrozen(ctx, tx, r.id, f, true); err != nil {
			return err
		}
		var cur string
		if err := tx.QueryRowContext(ctx, `SELECT image_ref FROM services WHERE id = ?`, r.id).Scan(&cur); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return actions.NotFound("the service no longer exists")
			}
			return err
		}
		if cur != r.imageRef {
			return actions.Conflict("the service's image was changed while this deploy was being queued; try again")
		}
		// This deploy pulls, so even the same name can bring another image: beside a bind
		// mount a member never gets one.
		if c.Actor.Role() == actions.RoleMember {
			if err := d.bindGate(ctx, tx, c, r.id); err != nil {
				return err
			}
		}
		if image == r.imageRef {
			return nil
		}
		// QM3b-11: a deploy of another tag or digest is an image change. Judged here, in
		// the enqueue transaction, so a bind mount added since the request read the
		// service is seen.
		if err := d.bindGate(ctx, tx, c, r.id); err != nil {
			return err
		}
		if err := accessGate(ctx, tx, c, r.id, d.Now()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE services SET image_ref = ?, updated_at = ? WHERE id = ? AND image_ref = ?`, image, d.stamp(), r.id, r.imageRef)
		return err
	}
	seam("enqueue")
	out, err := d.Jobs.EnqueueDeploy(ctx, jobs.NewDeploy{
		ServiceID: r.id, Kind: "deploy", Snapshot: raw, Settings: snap.Settings(),
		Actor: jobs.ActorOf(c.Actor), InTx: setImage, After: afterOf(ctx),
	})
	var waits *jobs.NotStarted
	switch {
	case errors.As(err, &waits):
		return DeployOut{}, actions.Conflict("%s", waits.Error())
	case errors.Is(err, jobs.ErrHeld):
		return DeployOut{}, actions.Conflict("%s", err.Error())
	case errors.Is(err, jobs.ErrServiceDeleting):
		return DeployOut{}, actions.Conflict("the service is being deleted")
	case errors.Is(err, jobs.ErrDataSwitching):
		return DeployOut{}, actions.Conflict("%s", dataSwitchingMessage)
	case errors.Is(err, jobs.ErrActorSessionGone):
		return DeployOut{}, &actions.DeniedError{Reason: SessionGoneMessage}
	case errors.Is(err, jobs.ErrInvalid):
		return DeployOut{}, actions.InvalidInput("%v", strings.TrimPrefix(err.Error(), "jobs: invalid request: "))
	case err != nil:
		return DeployOut{}, err
	}
	// Docker may have been down at start: let this request open the boot gate
	// (bounded, single-flight) so the scheduler can start the job.
	d.ensureRoutes(ctx)
	return DeployOut{Service: r.project + "/" + r.name, Deploy: out.Number, Job: out.JobID, Status: jobs.StateQueued, Superseded: len(out.Superseded)}, nil
}

func (d *svcDeps) deploy(ctx context.Context, c actions.Call, in ServiceDeployIn) (DeployOut, error) {
	cur, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return DeployOut{}, err
	}
	if git, err := hasGit(ctx, d.DB.R, cur.id); err != nil {
		return DeployOut{}, err
	} else if git {
		return DeployOut{}, actions.InvalidInput("%s", gitServiceMessage)
	}
	image := cur.imageRef
	// An uploaded app, before its first build too: the placeholder is a name of ours.
	if builtHere(image) {
		if in.ImageRef != nil && *in.ImageRef != image {
			return DeployOut{}, actions.InvalidInput("this app was built here from an uploaded folder, so it has no other tag to deploy: %s, or use Redeploy", uploadAgain)
		}
		return d.deployUpload(ctx, c, cur)
	}
	if in.ImageRef != nil {
		pull, err := d.checkImage(*in.ImageRef)
		if err != nil {
			return DeployOut{}, err
		}
		// The write-token rule (QM3a-4): a tag or digest of the repository the
		// service already deploys, never another repository or registry.
		if !policy.SameRepository(cur.imageRef, pull) {
			return DeployOut{}, actions.InvalidInput("changing the image repository needs services.set_source")
		}
		image = pull
	}
	return d.queueDeploy(ctx, c, cur, image)
}

// afterKey carries the jobs a deploy waits for.
type afterKey struct{}

// WithAfter makes a services.deploy invoked with ctx start only after the jobs after have
// succeeded (depends_on of an applied Compose file, plan 0044). It is in the input of no
// action: only code of this process can set it.
func WithAfter(ctx context.Context, after ...int64) context.Context {
	return context.WithValue(ctx, afterKey{}, after)
}

func afterOf(ctx context.Context) []int64 {
	after, _ := ctx.Value(afterKey{}).([]int64)
	return after
}

// RollbackIn is the input of services.rollback.
type RollbackIn struct {
	Start   bool   `json:"start,omitempty" doc:"of a stopped service: also start it. An API token has to say true; what an administrator stopped needs an administrator"`
	Service string `json:"service" doc:"<project>/<service>"`
	To      int    `json:"to" doc:"the number of an earlier deploy that was once live"`
}

// Validate implements actions.Validator.
func (in RollbackIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.To < 1 {
		return errors.New("to must be a deploy number (1 or more)")
	}
	return nil
}

// sourceDeploy is a deploy row whose snapshot a redeploy or rollback copies.
type sourceDeploy struct {
	id                  int64
	number              int
	snapshot            string
	imageID, repoDigest sql.NullString
	committed           sql.NullString
	removed             bool // ServerDock removed its image (plan 0019)
}

func (d *svcDeps) sourceByNumber(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, service int64, number int) (sourceDeploy, error) {
	var s sourceDeploy
	err := q.QueryRowContext(ctx, `SELECT id, number, snapshot_json, image_id, repo_digest, committed_at, image_removed_at IS NOT NULL FROM deploys WHERE service_id = ? AND number = ?`,
		service, number).Scan(&s.id, &s.number, &s.snapshot, &s.imageID, &s.repoDigest, &s.committed, &s.removed)
	return s, err
}

// pinned is a copy of snapshot raw that runs the image of the source deploy: its
// image id, and its repo digest (when it is a valid digest of the snapshot's
// repository) for the case the local image was removed.
func pinned(raw string, imageID, digest sql.NullString) (Snapshot, error) {
	snap, err := ParseSnapshot(raw)
	if err != nil {
		return Snapshot{}, actions.Conflict("that deploy's settings can no longer be read: %v", err)
	}
	if !imageID.Valid || !imageIDShape(imageID.String) {
		return Snapshot{}, actions.Conflict("that deploy has no recorded image, so it cannot be run again")
	}
	// An automatic update's own pin (pull by digest, with the compare-and-swap of the
	// service's image reference) is for that one deploy: a redeploy or a rollback to it
	// runs the image id and digest it recorded instead, and never changes the image.
	snap.PinDigest, snap.FromRef, snap.MajorOK = "", "", false
	// A copy of a data deploy's snapshot never switches again (plan 0042).
	snap.Switch, snap.Move = nil, 0 // nor moves one again (plan 0046)
	snap.ImageID = imageID.String
	if digest.Valid && digest.String != "" {
		with := snap
		with.RepoDigest = digest.String
		if with.Validate() == nil {
			snap = with
		}
	}
	return snap, snap.Validate()
}

// queueFrom enqueues a deploy of kind redeploy or rollback with snapshot snap. The
// service's desired image is NOT changed (a later plain deploy still follows it).
// check runs in the enqueue's transaction, so a service that changed under the
// request refuses it; was is the configuration snap was made from, compared there
// (withEnv: the env version too; a rollback takes its target's).
func (d *svcDeps) queueFrom(ctx context.Context, c actions.Call, r svcRow, kind string, source int64, snap Snapshot, was frozen, withEnv bool, check func(ctx context.Context, tx *sql.Tx, cur frozen) error) (DeployOut, error) {
	if d.Jobs == nil {
		return DeployOut{}, actions.Unavailable("deploys are not available on this server")
	}
	if err := d.serverGate(ctx, r.id); err != nil {
		return DeployOut{}, err
	}
	if r.database { // plan 0042: an old version's health limit is not repeated
		snap.Health.TimeoutS = max(snap.Health.TimeoutS, databaseHealthTimeoutS)
	}
	raw, err := snap.Marshal()
	if err != nil {
		return DeployOut{}, err
	}
	seam("enqueue")
	out, err := d.Jobs.EnqueueDeploy(ctx, jobs.NewDeploy{
		ServiceID: r.id, Kind: kind, SourceDeployID: source, Snapshot: raw, Settings: snap.Settings(),
		Actor: jobs.ActorOf(c.Actor), ByAdmin: c.Actor.Admin(), InTx: func(ctx context.Context, tx *sql.Tx) error {
			if err := d.queueCheck(ctx, tx, r.id, snap, c.Actor); err != nil {
				return err
			}
			cur, err := checkFrozen(ctx, tx, r.id, was, withEnv)
			if err != nil {
				return err
			}
			if err := checkFileRow(ctx, tx, r.id, snap); err != nil {
				return err
			}
			if err := d.memberBind(ctx, tx, c, r.id, snap.ImageRef, snap.ImageID); err != nil {
				return err
			}
			return check(ctx, tx, cur)
		},
	})
	switch {
	case errors.Is(err, jobs.ErrHeld):
		return DeployOut{}, actions.Conflict("%s", err.Error())
	case errors.Is(err, jobs.ErrServiceDeleting):
		return DeployOut{}, actions.Conflict("the service is being deleted")
	case errors.Is(err, jobs.ErrDataSwitching):
		return DeployOut{}, actions.Conflict("%s", dataSwitchingMessage)
	case errors.Is(err, jobs.ErrActorSessionGone):
		return DeployOut{}, &actions.DeniedError{Reason: SessionGoneMessage}
	case errors.Is(err, jobs.ErrInvalid):
		return DeployOut{}, actions.InvalidInput("%v", strings.TrimPrefix(err.Error(), "jobs: invalid request: "))
	case err != nil:
		return DeployOut{}, err
	}
	d.ensureRoutes(ctx)
	return DeployOut{Service: r.project + "/" + r.name, Deploy: out.Number, Job: out.JobID, Status: jobs.StateQueued, Superseded: len(out.Superseded)}, nil
}

// stillActive is the transaction check of a redeploy: the live version is still the
// one whose snapshot was copied.
func stillActive(service, deploy int64) func(ctx context.Context, tx *sql.Tx, cur frozen) error {
	return func(ctx context.Context, tx *sql.Tx, _ frozen) error {
		var cur sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT active_deploy_id FROM services WHERE id = ?`, service).Scan(&cur); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return actions.NotFound("the service no longer exists")
			}
			return err
		}
		if !cur.Valid || cur.Int64 != deploy {
			return actions.Conflict("the live version changed while this request was being queued; try again")
		}
		return nil
	}
}

// redeploy runs the live version's image again without a rebuild: a new deploy
// whose snapshot copies the live deploy's, pinned to its image id, with a new
// address and the service's current strategy. It recreates a container that went
// missing, and does not touch the service's desired image.
func (d *svcDeps) redeploy(ctx context.Context, c actions.Call, in RedeployIn) (DeployOut, error) {
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return DeployOut{}, err
	}
	if !r.activeDeploy.Valid {
		return DeployOut{}, actions.Conflict("%s has no live version to redeploy; deploy it first", in.Service)
	}
	if err := liveAsSeen(in.Service, r, in.Deploy); err != nil {
		return DeployOut{}, err
	}
	src, err := d.sourceByNumber(ctx, d.DB.R, r.id, int(r.activeNumber.Int64))
	if err != nil {
		return DeployOut{}, err
	}
	snap, err := pinned(src.snapshot, src.imageID, src.repoDigest)
	if err != nil {
		return DeployOut{}, err
	}
	// A redeploy is how a variable change is applied: the env version, the mounts and
	// the limits are the service's now; the image, port and health are the live deploy's.
	f, err := loadFrozen(ctx, d.DB.R, r.id)
	if err != nil {
		return DeployOut{}, err
	}
	if err := f.refuseLost(); err != nil {
		return DeployOut{}, err
	}
	live := snap.Static
	f.apply(&snap, r.strategy, false)
	if err := d.again(ctx, r, &snap, f, false); err != nil {
		return DeployOut{}, err
	}
	// The live image of a folder site holds that folder only: another one needs a build.
	if live != nil && snap.Static != nil && live.Dir != snap.Static.Dir && (folderSite(*live) || folderSite(*snap.Static)) {
		return DeployOut{}, actions.Conflict("static.dir changed since the live version was built: start a build (builds.start)")
	}
	if err := snap.Validate(); err != nil {
		return DeployOut{}, actions.InvalidInput("%v", err)
	}
	return d.queueFrom(ctx, c, r, "redeploy", src.id, snap, f, true, stillActive(r.id, src.id))
}

// rollback runs an earlier version again: a new deploy of kind rollback with the
// snapshot of deploy `to`, pinned to its image id. Only deploys that were once live
// (committed_at set) are targets: a deploy that failed or never switched is refused.
func (d *svcDeps) rollback(ctx context.Context, c actions.Call, in RollbackIn) (DeployOut, error) {
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return DeployOut{}, err
	}
	src, err := d.sourceByNumber(ctx, d.DB.R, r.id, in.To)
	if errors.Is(err, sql.ErrNoRows) {
		return DeployOut{}, actions.NotFound("no deploy #%d of %s", in.To, in.Service)
	}
	if err != nil {
		return DeployOut{}, err
	}
	if !src.committed.Valid {
		return DeployOut{}, actions.InvalidInput("deploy #%d was never live, so it cannot be rolled back to (only versions that served traffic can)", in.To)
	}
	if r.activeDeploy.Valid && r.activeDeploy.Int64 == src.id {
		return DeployOut{}, actions.Conflict("deploy #%d is already the live version; use Redeploy to run it again", in.To)
	}
	snap, err := pinned(src.snapshot, src.imageID, src.repoDigest)
	if err != nil {
		return DeployOut{}, err
	}
	// ServerDock removed that image and nothing can pull it again (built here, or no
	// digest): refuse now, before any job row, instead of failing at the pull stage.
	if src.removed && !digestPullable(src.snapshot, src.imageID, src.repoDigest) {
		return DeployOut{}, actions.Conflict("the image of deploy #%d was deleted from this server and was built here (or has no digest), so it cannot be rolled back to; build or deploy again", in.To)
	}
	// What the rollback runs with (plan 0005, "What a deploy records"): the TARGET's
	// env version, and the service's mounts and limits NOW. A rollback never detaches
	// data and never undoes a limit that was raised to fix an out-of-memory kill. The
	// strategy setting is the target's; a writable mount of the service now forces
	// stop-first whatever the target ran with.
	f, err := loadFrozen(ctx, d.DB.R, r.id)
	if err != nil {
		return DeployOut{}, err
	}
	if err := f.refuseLost(); err != nil {
		return DeployOut{}, err
	}
	was := snap.Static
	f.apply(&snap, strategySetting(snap), true)
	// A static site's folder belongs to the content that is rolled back to; whether
	// unknown paths get index.html is today's setting.
	if was != nil && snap.Static != nil {
		snap.Static = &StaticSpec{Dir: was.Dir, SPA: snap.Static.SPA}
	}
	// The target's file, without its commands.
	if err := d.again(ctx, r, &snap, f, true); err != nil {
		return DeployOut{}, err
	}
	if err := snap.Validate(); err != nil {
		return DeployOut{}, actions.InvalidInput("%v", err)
	}
	// The rules services.deploy and services.update enforce for a write token apply
	// to what a rollback would run: an earlier version may be another program than the
	// service's now (a repository an admin has since retired), or listen on another port
	// than the one traffic is sent to, or run with other variables (including secrets an
	// admin has replaced since). All are "what runs / where it is exposed" decisions:
	// administrators only.
	tokenRules := func(q queryer, imageRef string, publicPort, containerPort sql.NullInt64, now frozen) error {
		if !signedInAdmin(c.Actor) {
			if err := d.rollbackSharedGate(ctx, q, r.id, snap, now); err != nil {
				return err
			}
		}
		if isAdmin(c.Actor) {
			return nil
		}
		refusal, err := d.rollbackRefusal(ctx, q, r.id, imageRef, snap.ImageRef, snap.ImageID)
		if err != nil {
			return err
		}
		if refusal != "" {
			return &actions.DeniedError{Reason: refusal + ": rolling back to it needs an administrator"}
		}
		// With a config file the port that receives visitors is the live version's, which the
		// saved one does not say.
		var liveRaw sql.NullString
		if err := q.QueryRowContext(ctx, `SELECT d.snapshot_json FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, r.id).Scan(&liveRaw); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		published, asLive := now.static, false
		if live, err := ParseSnapshot(liveRaw.String); err == nil && (live.ConfigFileID != 0 || snap.ConfigFileID != 0) {
			// The folder that is public is the live version's, as the port is.
			published, asLive = live.Static, true
			containerPort = sql.NullInt64{Int64: int64(live.ContainerPort), Valid: live.ContainerPort != 0}
		}
		// A static site has no container port; its folder says what is public, and only an
		// administrator changes it (services.set_static, or the file of a version that is live).
		if snap.Static != nil {
			if published == nil || published.Dir != snap.Static.Dir {
				than := "the one set now"
				if asLive {
					than = "the live version"
				}
				return &actions.DeniedError{Reason: "that version publishes another folder than " + than + ": rolling back to it needs an administrator"}
			}
		} else if !containerPort.Valid || containerPort.Int64 != int64(snap.ContainerPort) {
			// A domain's route follows the container port of the live version, as a public port does.
			exposed := publicPort.Valid
			if !exposed {
				if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM domains WHERE service_id = ?)`, r.id).Scan(&exposed); err != nil {
					return err
				}
			}
			if exposed {
				return &actions.DeniedError{Reason: "that version listens on another container port than the exposed service's current one: rolling back to it needs an administrator"}
			}
		}
		if snap.EnvVersionID != now.envID {
			return &actions.DeniedError{Reason: "that version ran with other environment variables than the service's current ones: rolling back to it needs an administrator"}
		}
		if snap.FileVersionID != now.fileID {
			return &actions.DeniedError{Reason: "that version ran with other config files than the service's current ones: rolling back to it needs an administrator"}
		}
		return nil
	}
	if err := tokenRules(d.DB.R, r.imageRef, r.publicPort, r.containerPort, f); err != nil {
		return DeployOut{}, err
	}
	// QM3b-11: a rollback to another repository is an image swap, also when it is the same
	// program; for a service with a bind mount it needs a signed-in session and no token.
	swapGate := func(q queryer, imageRef string) error {
		if policy.SameRepository(snap.ImageRef, imageRef) {
			return nil
		}
		return d.bindGate(ctx, q, c, r.id)
	}
	if err := swapGate(d.DB.R, r.imageRef); err != nil {
		return DeployOut{}, err
	}
	// The variables and files of the target must still exist (only the newest versions are kept).
	kept := func(ctx context.Context, q rowQuerier) error {
		var one int
		if snap.FileVersionID != 0 {
			err := q.QueryRowContext(ctx, `SELECT 1 FROM service_file_versions WHERE id = ? AND service_id = ?`, snap.FileVersionID, r.id).Scan(&one)
			if errors.Is(err, sql.ErrNoRows) {
				return actions.Conflict("the config files that deploy #%d ran with were removed (only the newest %d versions are kept), so it cannot be rolled back to; deploy with the current files instead", in.To, KeepFileVersions)
			}
			if err != nil {
				return err
			}
		}
		if snap.EnvVersionID == 0 {
			return nil
		}
		err := q.QueryRowContext(ctx, `SELECT 1 FROM service_env_versions WHERE id = ? AND service_id = ?`, snap.EnvVersionID, r.id).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return actions.Conflict("the variables that deploy #%d ran with were removed (only the newest %d versions are kept), so it cannot be rolled back to; deploy with the current variables instead", in.To, KeepEnvVersions)
		}
		return err
	}
	if err := kept(ctx, d.DB.R); err != nil {
		return DeployOut{}, err
	}
	behind, err := releasesAfter(ctx, d.DB.R, r.id, in.To)
	if err != nil {
		return DeployOut{}, err
	}
	out, err := d.queueFrom(ctx, c, r, "rollback", src.id, snap, f, false, func(ctx context.Context, tx *sql.Tx, cur frozen) error {
		var committed sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT committed_at FROM deploys WHERE id = ? AND service_id = ?`, src.id, r.id).Scan(&committed); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return actions.NotFound("the service or the deploy no longer exists")
			}
			return err
		}
		if !committed.Valid {
			return actions.InvalidInput("deploy #%d was never live, so it cannot be rolled back to", in.To)
		}
		if err := kept(ctx, tx); err != nil {
			return err
		}
		// The earlier variables may hold one that runs code (envGate).
		if err := d.rollbackEnvGate(ctx, tx, c, r.id, snap); err != nil {
			return err
		}
		// The token rules again, on what the service is NOW: a concurrent admin
		// set_source, set_public_port or env_set is seen here, in the enqueue's transaction.
		var imageRef string
		var publicPort, containerPort sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT image_ref, public_port, container_port FROM services WHERE id = ?`, r.id).Scan(&imageRef, &publicPort, &containerPort); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return actions.NotFound("the service no longer exists")
			}
			return err
		}
		if err := tokenRules(tx, imageRef, publicPort, containerPort, cur); err != nil {
			return err
		}
		// Any rollback while a database is open (plan 0043): an older version brings its
		// variables, files and command with it, the image aside.
		if err := accessGate(ctx, tx, c, r.id, d.Now()); err != nil {
			return err
		}
		return swapGate(tx, imageRef)
	})
	if err == nil {
		out.Warning = rollbackWarning(behind, in.To)
		if snap.Static != nil {
			out.StaticDir = snap.Static.Dir
		}
	}
	return out, err
}

// cancel ends a queued deploy at once and flags a running one. A deploy that is
// already finished is a conflict; one inside switch or commit cannot be cancelled
// (409 not_cancellable: the runner writes the stage in the same transaction that checks the cancel flag, see enterSwitch).
func (d *svcDeps) cancel(ctx context.Context, c actions.Call, in CancelIn) (CancelOut, error) {
	project, name, err := splitRef(in.Service)
	if err != nil {
		return CancelOut{}, actions.InvalidInput("%v", err)
	}
	var (
		jobID  sql.NullInt64
		status string
	)
	err = d.DB.R.QueryRowContext(ctx, `SELECT d.job_id, d.status FROM deploys d JOIN services s ON s.id = d.service_id
		JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ? AND d.number = ?`, project, name, in.Number).Scan(&jobID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return CancelOut{}, actions.NotFound("no deploy #%d of %s/%s", in.Number, project, name)
	}
	if err != nil {
		return CancelOut{}, err
	}
	if status != "queued" && status != "running" {
		return CancelOut{}, actions.Conflict("deploy #%d has already finished (%s)", in.Number, status)
	}
	if !jobID.Valid {
		return CancelOut{}, actions.Conflict("deploy #%d has no job to cancel", in.Number)
	}
	if d.Jobs == nil {
		return CancelOut{}, actions.Unavailable("deploys are not available on this server")
	}
	if !c.Actor.Admin() || c.Actor.Kind() != actions.KindUser {
		var kind string
		if err := d.DB.R.QueryRowContext(ctx, `SELECT kind FROM jobs WHERE id = ?`, jobID.Int64).Scan(&kind); err != nil {
			return CancelOut{}, err
		}
		if kind == jobs.KindDataDeploy {
			return CancelOut{}, &actions.DeniedError{Reason: "only a signed-in admin can cancel a switch of a service's data"}
		}
	}
	// The stage check is made again, atomically with the flag, by the store.
	state, err := d.Jobs.CancelDeploy(ctx, jobID.Int64, "cancelled", nonCancellableStages)
	switch {
	case errors.Is(err, jobs.ErrStageNotCancellable):
		return CancelOut{}, actions.Conflict("deploy #%d is switching traffic and cannot be cancelled now (not_cancellable)", in.Number)
	case errors.Is(err, jobs.ErrNotCancellable):
		return CancelOut{}, actions.Conflict("deploy #%d has already finished", in.Number)
	case err != nil:
		return CancelOut{}, err
	}
	out := CancelOut{Service: in.Service, Number: in.Number, Status: "cancelling"}
	if state == jobs.StateCancelled { // the state the store reports, not the one read before
		out.Status = "cancelled"
		d.Builds.cancelled(ctx, jobID.Int64)
		d.settleCancelled(ctx, jobID.Int64)
	}
	return out, nil
}

// nonCancellableStages are the stages a cancel cannot reach.
var nonCancellableStages = []string{StageSwitch, StageCommit, StageDrain, StageStopOld, StageDone}

func registerDeployActions(r *actions.Registry, d *svcDeps) {
	registerConfigFileActions(r, d)
	actions.Register(r, actions.Def[ServiceDeployIn, DeployOut]{
		Name: "services.deploy", Summary: "Queue a deploy of a service, optionally of another tag or digest of its current repository. A newer deploy replaces older queued ones.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: func(in ServiceDeployIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in ServiceDeployIn) (DeployOut, error) {
			return d.deploy(withStart(ctx, in.Start), c, in)
		},
	})
	refTarget := func(in ServiceRefIn) string { return in.Service }
	registerLockActions(r, d)
	actions.Register(r, actions.Def[RedeployIn, DeployOut]{
		Name: "services.redeploy", Summary: "Run the live version's image again without rebuilding: a new deploy with a new address and the service's strategy. It also recreates a container that went missing.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: func(in RedeployIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in RedeployIn) (DeployOut, error) {
			return d.redeploy(withStart(ctx, in.Start), c, in)
		},
	})
	actions.Register(r, actions.Def[RollbackIn, DeployOut]{
		Name: "services.rollback", Summary: "Run an earlier version again (only a deploy that was once live), pinned to its image.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: func(in RollbackIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in RollbackIn) (DeployOut, error) {
			return d.rollback(withStart(ctx, in.Start), c, in)
		},
	})
	actions.Register(r, actions.Def[ServiceDeleteIn, DeleteOut]{
		Name: "services.delete", Summary: "Delete a service: cancel its queued work, stop and remove its containers, then (if delete_volumes is true) its named volumes, then its deploy logs and records (and its project if it was the last service). Volumes are kept by default, except a preview's, which are always deleted. Needs a signed-in session and the exact <project>/<service> as Confirm; API tokens are always denied.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, Target: func(in ServiceDeleteIn) string { return in.Service },
		AuditExtra: d.auditDelete,
		Execute: func(ctx context.Context, c actions.Call, in ServiceDeleteIn) (DeleteOut, error) {
			return d.delete(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[DeleteResultIn, DeleteResultOut]{
		Name: "services.delete_result", Summary: "What a service delete did to each named volume (removed, kept and why, or unknown), by the job number services.delete answered with. The service is gone by then, so the answer is kept on the job.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Execute: func(ctx context.Context, _ actions.Call, in DeleteResultIn) (DeleteResultOut, error) {
			return d.deleteResult(ctx, in)
		},
	})
	actions.Register(r, actions.Def[ServiceRefIn, RestartOut]{
		Name: "services.restart", Summary: "Restart the live version's container. It causes a short outage (Redeploy avoids one); the address and route stay.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: refTarget,
		Execute: func(ctx context.Context, c actions.Call, in ServiceRefIn) (RestartOut, error) {
			return d.restart(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[ServiceRefIn, PowerOut]{
		Name: "services.stop", Summary: "Stop a service. It stays stopped, whatever restarts, until a person starts or deploys it: its domains answer 503 and its containers are kept. What an administrator stops, only an administrator starts. A running backup is waited for.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: refTarget,
		Execute: func(ctx context.Context, c actions.Call, in ServiceRefIn) (PowerOut, error) {
			return d.stop(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[ServiceRefIn, PowerOut]{
		Name: "services.start", Summary: "Start a stopped service again and check its health. When its containers are gone, the live version is deployed again. A service that an administrator stopped needs an administrator.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: refTarget,
		Execute: func(ctx context.Context, c actions.Call, in ServiceRefIn) (PowerOut, error) {
			return d.start(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[CancelIn, CancelOut]{
		Name: "deploys.cancel", Summary: "Cancel a queued deploy, or ask a running one to stop at its next safe point (not while it is switching traffic).",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: func(in CancelIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in CancelIn) (CancelOut, error) { return d.cancel(ctx, c, in) },
	})
}
