package deploy

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/ciworkflow"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
)

// Deploys asked for by a CI job (plan 0045 E): image_hooks.get, .create and .delete,
// ci.workflow, and services.deploy_image, which only the hook's own delivery may run.

// ImageHookOut is a service's deploy hook, without its secret.
type ImageHookOut struct {
	Service    string `json:"service"`
	Exists     bool   `json:"exists"`
	Path       string `json:"path,omitempty" doc:"the CI job posts here (on the panel's address)"`
	CreatedAt  string `json:"created_at,omitempty"`
	LastUsedAt string `json:"last_used_at,omitempty"`
	Repository string `json:"repository" doc:"the only image repository the hook deploys from: that of the service's image"`
	// RegistryCredential says that a credential is stored for the repository's registry.
	RegistryCredential bool `json:"registry_credential" doc:"a private package is pulled only with one (registries.set)"`
	// The newest signed request whose deploy ServerDock refused, until one is taken.
	RefusedAt string `json:"refused_at,omitempty"`
	Refusal   string `json:"refusal,omitempty" doc:"why the newest signed request was refused; a request with a wrong secret or clock is not listed"`
}

// refusalKey holds the last refusal of one hook, in meta.
func refusalKey(publicID string) string { return "image_hook_refused." + publicID }

type hookRefusal struct {
	At     string `json:"at"`
	Reason string `json:"reason"`
}

// noteRefusal keeps why the hook's newest request was refused, for the service's page, or
// forgets it once a request is taken. Only a message written for a person is kept. Best
// effort: the answer to the CI job does not depend on it.
func (e *BuildEngine) noteRefusal(ctx context.Context, d *svcDeps, actorID string, refused error) {
	pub, ok := strings.CutPrefix(actorID, "imagehook:")
	if !ok {
		return
	}
	var ue *actions.UserError
	if refused != nil && !errors.As(refused, &ue) {
		return
	}
	ctx = context.WithoutCancel(ctx)
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if refused == nil {
			_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, refusalKey(pub))
			return err
		}
		v, err := json.Marshal(hookRefusal{At: e.stamp(), Reason: agent.CleanText(ue.Msg, 300)})
		if err != nil {
			return err
		}
		// Only for a hook that still exists, so that none is left of a removed one.
		_, err = tx.ExecContext(ctx, `INSERT INTO meta(key, value) SELECT ?, ? WHERE EXISTS (SELECT 1 FROM image_hooks WHERE public_id = ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, refusalKey(pub), string(v), pub)
		return err
	})
	if err != nil {
		d.Log.Warn("the refusal of a deploy hook's request could not be kept", "err", err)
	}
}

// ImageHookCreateOut is the only time the secret is shown.
type ImageHookCreateOut struct {
	ImageHookOut
	Secret string `json:"secret" doc:"shown only now: the CI secret SERVERDOCK_HOOK_SECRET"`
}

// WorkflowIn is the input of ci.workflow.
type WorkflowIn struct {
	Service    string `json:"service" doc:"<project>/<service>"`
	Branch     string `json:"branch" doc:"the branch whose pushes deploy"`
	Dockerfile string `json:"dockerfile,omitempty" doc:"the Dockerfile's path inside the context (default Dockerfile)"`
	Context    string `json:"context,omitempty" doc:"the folder to build, in the repository; default ."`
	Arch       string `json:"arch,omitempty" doc:"amd64 or arm64, the processor of the app's server; needed for an app on an enrolled server"`
}

// Validate implements actions.Validator. The rest is checked where the file is written
// (ciworkflow.Generate), and answered as invalid input too.
func (in WorkflowIn) Validate() error {
	_, _, err := splitRef(in.Service)
	return err
}

// WorkflowOut is the file and what has to be set up beside it.
type WorkflowOut struct {
	Service     string   `json:"service"`
	File        string   `json:"file" doc:"where to save it in the repository"`
	Workflow    string   `json:"workflow" doc:"the file's text; no secret is in it"`
	Environment string   `json:"environment" doc:"the GitHub environment that holds both secrets"`
	Secrets     []string `json:"secrets"`
	Warnings    []string `json:"warnings" doc:"what ServerDock cannot check; show all of them"`
	ImageHookOut
}

// DeployImageIn is the input of services.deploy_image.
type DeployImageIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Image   string `json:"image" doc:"<repository>@sha256:<digest>"`
	Commit  string `json:"commit,omitempty" doc:"the commit the CI job says it built; not checked"`
}

// Validate implements actions.Validator.
func (in DeployImageIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if r, err := policy.ParseRef(in.Image); err != nil || r.Digest == "" || r.Tag != "" {
		return errors.New("image must be <repository>@sha256:<digest>, without a tag")
	}
	if in.Commit != "" && !fullCommit(in.Commit) {
		return errors.New("commit must be 40 hex digits")
	}
	return nil
}

func fullCommit(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 20 && s == strings.ToLower(s)
}

// DeployImageOut says what became of the request.
type DeployImageOut struct {
	Service string `json:"service"`
	Status  string `json:"status" doc:"queued, or live: the image already runs"`
	Deploy  int    `json:"deploy"`
	Job     int64  `json:"job,omitempty"`
}

// ciRefusal says why a CI job's image cannot be this service's.
func (e *BuildEngine) ciRefusal(ctx context.Context, q queryer, r svcRow) error {
	git, err := hasGit(ctx, q, r.id)
	switch {
	case err != nil:
		return err
	case git:
		return actions.Conflict("this app builds from Git: give it the image your CI job pushes first (services.set_source)")
	case builtHere(r.imageRef):
		return actions.Conflict("this app was built here: give it the image your CI job pushes first (services.set_source)")
	case r.database:
		return actions.Conflict("a database is not deployed by a CI job")
	}
	var bind bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM service_volumes WHERE service_id = ? AND kind = 'bind' AND detached_at IS NULL)`, r.id).Scan(&bind); err != nil {
		return err
	}
	if bind {
		return actions.Conflict("this app has a folder of the server mounted, so only a person may give it a new image")
	}
	return nil
}

func (e *BuildEngine) imageHook(ctx context.Context, d *svcDeps, r svcRow) (ImageHookOut, error) {
	ref, err := policy.ParseRef(r.imageRef)
	if err != nil {
		return ImageHookOut{}, err
	}
	repo, _, _ := strings.Cut(r.imageRef, "@")
	if ref.Tag != "" {
		repo = strings.TrimSuffix(repo, ":"+ref.Tag)
	}
	out := ImageHookOut{Service: r.project + "/" + r.name, Repository: repo}
	if err := d.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM registries WHERE host = ? AND secret IS NOT NULL)`,
		policy.RegistryKeyOfRef(ref)).Scan(&out.RegistryCredential); err != nil {
		return ImageHookOut{}, err
	}
	var pub string
	var last sql.NullString
	err = d.DB.R.QueryRowContext(ctx, `SELECT public_id, created_at, last_used_at FROM image_hooks WHERE service_id = ?`, r.id).Scan(&pub, &out.CreatedAt, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return ImageHookOut{}, err
	}
	out.Exists, out.Path, out.LastUsedAt = true, hookPathPrefix+pub, last.String
	var v string
	switch err := d.DB.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, refusalKey(pub)).Scan(&v); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return ImageHookOut{}, err
	default:
		var h hookRefusal
		if json.Unmarshal([]byte(v), &h) == nil {
			out.RefusedAt, out.Refusal = h.At, h.Reason
		}
	}
	return out, nil
}

// forgetRefusal drops the kept refusal of the service's hook, before the hook goes.
func forgetRefusal(ctx context.Context, tx *sql.Tx, service int64) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key IN (SELECT 'image_hook_refused.' || public_id FROM image_hooks WHERE service_id = ?)`, service)
	return err
}

func (e *BuildEngine) imageHookCreate(ctx context.Context, d *svcDeps, in ServiceRefIn) (ImageHookCreateOut, error) {
	if e.Box == nil {
		return ImageHookCreateOut{}, actions.Unavailable("the master key is not loaded, so a secret cannot be sealed")
	}
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return ImageHookCreateOut{}, err
	}
	var idb [12]byte
	var sb [32]byte
	if _, err := rand.Read(idb[:]); err != nil {
		return ImageHookCreateOut{}, err
	}
	if _, err := rand.Read(sb[:]); err != nil {
		return ImageHookCreateOut{}, err
	}
	pub, secret := hex.EncodeToString(idb[:]), "sdci_"+hex.EncodeToString(sb[:])
	ct, err := e.Box.Seal(webhook.ImageSecretAAD(pub), []byte(secret))
	if err != nil {
		return ImageHookCreateOut{}, err
	}
	if err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := e.ciRefusal(ctx, tx, r); err != nil {
			return err
		}
		// A new id and secret each time: the old ones stop working at once.
		if err := forgetRefusal(ctx, tx, r.id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM image_hooks WHERE service_id = ?`, r.id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO image_hooks(public_id, service_id, secret, created_at) VALUES (?, ?, ?, ?)`, pub, r.id, ct, e.stamp())
		return err
	}); err != nil {
		return ImageHookCreateOut{}, err
	}
	out, err := e.imageHook(ctx, d, r)
	return ImageHookCreateOut{ImageHookOut: out, Secret: secret}, err
}

func (e *BuildEngine) imageHookDelete(ctx context.Context, d *svcDeps, in ServiceRefIn) (ImageHookOut, error) {
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return ImageHookOut{}, err
	}
	if err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := forgetRefusal(ctx, tx, r.id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM image_hooks WHERE service_id = ?`, r.id)
		return err
	}); err != nil {
		return ImageHookOut{}, err
	}
	return e.imageHook(ctx, d, r)
}

func (e *BuildEngine) workflow(ctx context.Context, d *svcDeps, in WorkflowIn) (WorkflowOut, error) {
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return WorkflowOut{}, err
	}
	if err := e.ciRefusal(ctx, d.DB.R, r); err != nil {
		return WorkflowOut{}, err
	}
	hook, err := e.imageHook(ctx, d, r)
	if err != nil {
		return WorkflowOut{}, err
	}
	image := hook.Repository
	if ciworkflow.CheckImage(image) != nil {
		return WorkflowOut{}, actions.Conflict("the workflow pushes to GitHub's registry: give the app an image ghcr.io/<owner>/<name> first")
	}
	arch := in.Arch
	if arch == "" {
		var remote bool
		if err := d.DB.R.QueryRowContext(ctx, `SELECT server_name IS NOT NULL FROM projects WHERE name = ?`, r.project).Scan(&remote); err != nil {
			return WorkflowOut{}, err
		}
		if remote {
			return WorkflowOut{}, actions.InvalidInput("this app runs on an enrolled server: say which processor it has (arch: amd64 or arm64)")
		}
		arch = runtime.GOARCH
	}
	p := ciworkflow.Params{Project: r.project, Service: r.name, Image: image, Branch: in.Branch, Dockerfile: in.Dockerfile, Folder: in.Context, Arch: arch}
	if p.Dockerfile == "" {
		p.Dockerfile = "Dockerfile"
	}
	if p.Folder == "" {
		p.Folder = "."
	}
	text, err := ciworkflow.Generate(p)
	if err != nil {
		return WorkflowOut{}, actions.InvalidInput("%v", err)
	}
	environment := ciworkflow.Name(r.project, r.name)
	return WorkflowOut{
		Service: hook.Service, File: ciworkflow.File(r.project, r.name), Workflow: text, Environment: environment,
		Secrets: []string{ciworkflow.SecretURL, ciworkflow.SecretSecret}, Warnings: ciWarnings(environment, in.Branch, hook.RegistryCredential), ImageHookOut: hook,
	}, nil
}

// ciWarnings is what the page must say: what ServerDock cannot see or check.
func ciWarnings(environment, branch string, credential bool) []string {
	out := []string{
		fmt.Sprintf("Do not run it before you create the environment %q with a limit to the branch %q: GitHub makes a missing environment by itself, without one, and then everyone who can push to the repository can deploy. ServerDock cannot see whether the limit is set. GitHub has such limits for public repositories, and for private ones from GitHub Pro or Team on.", environment, branch),
		fmt.Sprintf("With the limit, everyone who can push to the branch %q can still deploy and can read both secrets: protect the branch too.", branch),
		"ServerDock cannot check how an image was built, or that it was built from the commit the job names.",
		"Whoever has the hook's secret can deploy any image of this repository, old ones too. ServerDock refuses only a digest that ran here before, and the same program can have another digest. Replace or delete the hook if the secret may have leaked.",
		"An image deployed this way runs with this app's variables, secrets and volumes.",
		"Running an old workflow again builds its old commit anew and deploys it.",
	}
	if !credential {
		out = append(out, "A private package needs a registry credential for ghcr.io here.")
	}
	return out
}

// deployImage queues a deploy of the image a CI job pushed. The repository is the
// service's own, and an image that was live earlier is refused: going back is a person's.
func (e *BuildEngine) deployImage(ctx context.Context, c actions.Call, d *svcDeps, in DeployImageIn, notice func(alerts.Alert)) (DeployImageOut, error) {
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return DeployImageOut{}, err
	}
	if err := e.ciRefusal(ctx, d.DB.R, r); err != nil {
		return DeployImageOut{}, err
	}
	pull, err := d.checkImage(in.Image)
	if err != nil {
		return DeployImageOut{}, err
	}
	if !policy.SameRepository(r.imageRef, pull) {
		return DeployImageOut{}, actions.InvalidInput("the image is not of this app's repository")
	}
	ref, err := policy.ParseRef(pull)
	if err != nil {
		return DeployImageOut{}, err
	}
	out := DeployImageOut{Service: r.project + "/" + r.name}
	// The newest deploy of this image that was live, else the newest one still waiting.
	var id int64
	var lived bool
	var job sql.NullInt64
	var status string
	err = d.DB.R.QueryRowContext(ctx, `SELECT id, number, committed_at IS NOT NULL, job_id, status FROM deploys
		WHERE service_id = ?1 AND (instr(coalesce(repo_digest, ''), ?2) > 0 OR instr(coalesce(json_extract(snapshot_json, '$.image_ref'), ''), ?2) > 0)
			AND (committed_at IS NOT NULL OR status IN (?3, ?4))
		ORDER BY id = coalesce((SELECT active_deploy_id FROM services WHERE id = ?1), 0) DESC, committed_at IS NOT NULL DESC, id DESC LIMIT 1`,
		r.id, ref.Digest, jobs.StateQueued, jobs.StateRunning).Scan(&id, &out.Deploy, &lived, &job, &status)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return DeployImageOut{}, err
	case r.activeDeploy.Valid && r.activeDeploy.Int64 == id:
		out.Status = "live"
		return out, nil
	case lived:
		return DeployImageOut{}, actions.Conflict("that image ran here before (deploy #%d): going back is done in the panel (rollback)", out.Deploy)
	default:
		out.Status, out.Job = jobs.StateQueued, job.Int64
		return out, nil
	}
	if err := mayRunUnattended(ctx, d.DB.R, d.Hooks, r.id, 0); err != nil {
		return DeployImageOut{}, err
	}
	q, err := d.queueDeploy(ctx, c, r, pull)
	if err != nil {
		return DeployImageOut{}, err
	}
	out.Status, out.Deploy, out.Job = q.Status, q.Deploy, q.Job
	if notice != nil {
		commit := "no commit named"
		if in.Commit != "" {
			commit = "commit " + in.Commit[:12] + " (as the job said)"
		}
		notice(alerts.Alert{Key: fmt.Sprintf("%s:%d", alerts.KindCIDeploy, r.id), Kind: alerts.KindCIDeploy, Service: r.id, ServiceRef: out.Service,
			Event: true, Every: true, Quiet: true, Title: "A CI job queued a deploy of " + out.Service,
			Detail: fmt.Sprintf("Deploy #%d, %s, image %s.", out.Deploy, commit, ref.Digest[:19])})
	}
	return out, nil
}

// RegisterImageHooks adds the deploy hook's actions. Call it after RegisterServiceActions.
func (e *BuildEngine) RegisterImageHooks(reg *actions.Registry, notice func(alerts.Alert)) {
	d := e.svc
	if d == nil {
		panic("deploy: RegisterImageHooks comes after RegisterServiceActions")
	}
	target := func(in ServiceRefIn) string { return in.Service }
	actions.Register(reg, actions.Def[ServiceRefIn, ImageHookOut]{
		Name: "image_hooks.get", Summary: "A service's deploy hook for CI jobs: whether it exists, its path and when it was last used. The secret is never returned.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Execute: func(ctx context.Context, _ actions.Call, in ServiceRefIn) (ImageHookOut, error) {
			r, err := d.load(ctx, d.DB.R, in.Service)
			if err != nil {
				return ImageHookOut{}, err
			}
			return e.imageHook(ctx, d, r)
		},
	})
	actions.Register(reg, actions.Def[ServiceRefIn, ImageHookCreateOut]{
		Name: "image_hooks.create", Summary: "Create (or replace) a service's deploy hook for CI jobs and show its secret once. Whoever has the secret can deploy images of the service's repository. Needs fresh two-factor confirmation; API tokens cannot run it.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: target,
		Execute: func(ctx context.Context, _ actions.Call, in ServiceRefIn) (ImageHookCreateOut, error) {
			return e.imageHookCreate(ctx, d, in)
		},
	})
	actions.Register(reg, actions.Def[ServiceRefIn, ImageHookOut]{
		Name: "image_hooks.delete", Summary: "Delete a service's deploy hook: its URL stops working at once, and so does a deploy it queued that has not started.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: target,
		Execute: func(ctx context.Context, _ actions.Call, in ServiceRefIn) (ImageHookOut, error) {
			return e.imageHookDelete(ctx, d, in)
		},
	})
	actions.Register(reg, actions.Def[WorkflowIn, WorkflowOut]{
		Name: "ci.workflow", Summary: "Write the GitHub Actions workflow that builds a service's image and asks ServerDock to deploy it. ServerDock changes nothing on GitHub.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Execute: func(ctx context.Context, _ actions.Call, in WorkflowIn) (WorkflowOut, error) {
			return e.workflow(ctx, d, in)
		},
	})
	actions.Register(reg, actions.Def[DeployImageIn, DeployImageOut]{
		Name: "services.deploy_image", Summary: "Queue a deploy of an image a CI job pushed (only the service's deploy hook can run this).",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, WebhookAllowed: true, WebhookOnly: true, Target: func(in DeployImageIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in DeployImageIn) (DeployImageOut, error) {
			out, err := e.deployImage(ctx, c, d, in, notice)
			e.noteRefusal(ctx, d, c.Actor.ID(), err)
			return out, err
		},
	})
}
