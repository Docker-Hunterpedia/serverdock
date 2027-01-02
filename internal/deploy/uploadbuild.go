package deploy

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/appconfig"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/uparchive"
	"github.com/Docker-Hunterpedia/serverdock/internal/uploads"
)

// "serverdock up" (plan 0044, C): builds.upload_begin gives an id, the archive is sent to
// PUT /api/v1/uploads/{id}, and builds.start_upload queues a build of it.

// UploadBeginIn is the input of builds.upload_begin.
type UploadBeginIn struct {
	Service       string `json:"service" doc:"<project>/<service>"`
	Bytes         int64  `json:"bytes" doc:"the size of the gzip tar that will be sent, at most 100 MB"`
	UnpackedBytes int64  `json:"unpacked_bytes" doc:"the size of the files in it, at most 512 MB"`
}

// Validate implements actions.Validator.
func (in UploadBeginIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.Bytes <= 0 || in.Bytes > uparchive.MaxPacked || in.UnpackedBytes < 0 || in.UnpackedBytes > uparchive.MaxUnpacked {
		return errors.New("an upload is at most 100 MB packed and 512 MB unpacked")
	}
	return nil
}

// UploadBeginOut is the output of builds.upload_begin.
type UploadBeginOut struct {
	Upload    string `json:"upload" doc:"send the gzip tar to PUT /api/v1/uploads/{id} with the same credential"`
	ExpiresAt string `json:"expires_at"`
	// ReplacedByPush: the service builds from git too, so the next push replaces the upload.
	ReplacedByPush bool `json:"replaced_by_push,omitempty"`
	// NoPort: the app has no port saved. A domain can be added once a version whose serverdock.toml
	// names one is live.
	NoPort bool `json:"no_port,omitempty"`
}

// StartUploadIn is the input of builds.start_upload.
type StartUploadIn struct {
	Start   bool   `json:"start,omitempty" doc:"of a stopped service: also start it. An API token has to say true; what an administrator stopped needs an administrator"`
	Service string `json:"service" doc:"<project>/<service>"`
	Upload  string `json:"upload" doc:"the id of builds.upload_begin, after its archive arrived"`
	SHA256  string `json:"sha256" sd:"audit" doc:"the SHA-256 of the gzip tar that was sent, in lowercase hex"`
}

// Validate implements actions.Validator.
func (in StartUploadIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if !lowerHex(in.Upload, 16) || !lowerHex(in.SHA256, 32) {
		return errors.New("upload and sha256 are lowercase hex, 32 and 64 characters")
	}
	return nil
}

func lowerHex(s string, n int) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == n && strings.ToLower(s) == s
}

// UploadInfoIn is the input of builds.upload_info.
type UploadInfoIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
}

// Validate implements actions.Validator.
func (in UploadInfoIn) Validate() error {
	_, _, err := splitRef(in.Service)
	return err
}

// UploadInfoOut is what serverdock up needs to know before it packs a folder.
type UploadInfoOut struct {
	Dockerfile string `json:"dockerfile" doc:"the Dockerfile, relative to the context folder; serverdock.toml may name another"`
	ContextDir string `json:"context_dir" doc:"the folder of the upload that is built; empty for all of it"`
	ConfigPath string `json:"config_path" doc:"where in the upload serverdock.toml is read; empty when it is not read"`
}

func (e *BuildEngine) uploadInfo(ctx context.Context, c actions.Call, in UploadInfoIn) (UploadInfoOut, error) {
	r, err := e.uploadTarget(ctx, c, in.Service)
	if err != nil {
		return UploadInfoOut{}, err
	}
	g, ok, err := loadGit(ctx, e.DB.R, r.id)
	if err != nil {
		return UploadInfoOut{}, err
	}
	out := UploadInfoOut{Dockerfile: cmp.Or(g.dockerfile, "Dockerfile"), ContextDir: g.contextDir}
	// As the build does (runBuild): the Git source's switch, and always without one.
	if g.configPath.Valid || !ok {
		out.ConfigPath = cmp.Or(g.configPath.String, path.Join(g.contextDir, appconfig.FileName))
	}
	return out, nil
}

// UploadsInUse are the uploads that a queued or running build names: the sweep keeps them.
func UploadsInUse(db *store.Store) func(context.Context) (map[string]bool, error) {
	return func(ctx context.Context) (map[string]bool, error) {
		rows, err := db.R.QueryContext(ctx, `SELECT upload_id FROM builds WHERE source = 'upload' AND upload_id IS NOT NULL AND status IN ('queued', 'running')`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		used := map[string]bool{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			used[id] = true
		}
		return used, rows.Err()
	}
}

// uploadTarget is the service an upload may go to: not a database, on a server that takes
// built images, and
// with a bind mount only for a signed-in administrator (bindGate).
func (e *BuildEngine) uploadTarget(ctx context.Context, c actions.Call, ref string) (svcRow, error) {
	d := e.svc
	r, err := d.load(ctx, d.DB.R, ref)
	if err != nil {
		return r, err
	}
	// An upload is built on this server, wherever the app runs; the image is sent there.
	if r.server.Valid {
		if err := d.builtImageGate(ctx, "", r.server.String); err != nil {
			return r, err
		}
	}
	var db bool
	if err := d.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM databases WHERE service_id = ?1) OR EXISTS (SELECT 1 FROM db_poolers WHERE service_id = ?1)`, r.id).Scan(&db); err != nil {
		return r, err
	}
	if db {
		return r, actions.Conflict("this service is a database: it takes no upload")
	}
	var static, railpack bool
	if err := d.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM git_sources WHERE service_id = ?1 AND ifnull(static_folder, 0) <> 0),
		EXISTS (SELECT 1 FROM git_sources WHERE service_id = ?1 AND method = 'railpack')`, r.id).Scan(&static, &railpack); err != nil {
		return r, err
	}
	// An upload is built with a Dockerfile: ServerDock never switches the method by itself.
	if railpack {
		return r, actions.Conflict("this app is built with Railpack from its repository: it takes no upload. Choose Dockerfile as its build method first.")
	}
	if static {
		return r, actions.Conflict("this service is a static site built from a folder of its repository: it takes no upload yet")
	}
	return r, d.bindGate(ctx, d.DB.R, c, r.id)
}

// uploadError turns a failure of the uploads into the action's.
func uploadError(err error) error {
	switch {
	case errors.Is(err, uploads.ErrNotFound):
		return actions.NotFound("%s (ids end after ten minutes, and belong to who asked for them)", err.Error())
	case errors.Is(err, uploads.ErrBusy), errors.Is(err, uploads.ErrNotDone), errors.Is(err, uploads.ErrState):
		return actions.Conflict("%s", err.Error())
	case errors.Is(err, uploads.ErrNoSpace), errors.Is(err, uploads.ErrDir):
		return actions.Unavailable("%s", err.Error())
	}
	return err
}

func (e *BuildEngine) uploadBegin(ctx context.Context, c actions.Call, store *uploads.Store, in UploadBeginIn) (UploadBeginOut, error) {
	if e.Jobs == nil || e.Builder == nil || e.Uploads == nil || store == nil {
		return UploadBeginOut{}, actions.Unavailable("builds are not available on this server")
	}
	r, err := e.uploadTarget(ctx, c, in.Service)
	if err != nil {
		return UploadBeginOut{}, err
	}
	// Plan 0074: refused before the folder is received, and again when the build is queued.
	if err := jobs.RefuseLocked(ctx, e.DB.R, r.id, jobs.KindBuild, false); err != nil {
		return UploadBeginOut{}, err
	}
	id, until, err := store.Begin(ctx, uploads.OwnerOf(c.Actor), r.id, in.Bytes, in.UnpackedBytes)
	if err != nil {
		return UploadBeginOut{}, uploadError(err)
	}
	git, err := hasGit(ctx, e.DB.R, r.id)
	if err != nil {
		return UploadBeginOut{}, err
	}
	return UploadBeginOut{Upload: id, ExpiresAt: jobs.FormatTime(until), ReplacedByPush: git, NoPort: !r.containerPort.Valid}, nil
}

func (e *BuildEngine) startUpload(ctx context.Context, c actions.Call, store *uploads.Store, in StartUploadIn) (BuildStartOut, error) {
	if e.Jobs == nil || e.Builder == nil || e.Uploads == nil || store == nil {
		return BuildStartOut{}, actions.Unavailable("this server cannot build an upload")
	}
	// Judged again: a bind mount may have been added since the upload began.
	r, err := e.uploadTarget(ctx, c, in.Service)
	if err != nil {
		return BuildStartOut{}, err
	}
	// The build ends in a deploy.
	if err := mayRun(ctx, e.DB.R, e.svc.Hooks, r.id, 0, &c.Actor); err != nil {
		return BuildStartOut{}, err
	}
	if err := mayStart(ctx, e.DB.R, r.id, c.Actor, saidStart(ctx)); err != nil {
		return BuildStartOut{}, err
	}
	set, err := build.LoadSettings(ctx, e.DB.R)
	if err != nil {
		return BuildStartOut{}, err
	}
	size, done, err := store.Claim(uploads.OwnerOf(c.Actor), in.Upload, r.id, in.SHA256)
	if err != nil {
		return BuildStartOut{}, uploadError(err)
	}
	said := saidStart(ctx)
	q, err := e.Jobs.EnqueueBuild(ctx, jobs.NewBuild{
		// Asked again with the write, as for builds.start.
		InTx:      func(ctx context.Context, tx *sql.Tx) error { return mayStart(ctx, tx, r.id, c.Actor, said) },
		ServiceID: r.id, Ref: "upload", Trigger: jobs.TriggerUser, Actor: jobs.ActorOf(c.Actor),
		TimeoutS: BuildJobTimeout(set),
		Upload:   &jobs.BuildUpload{ID: in.Upload, SHA256: in.SHA256, Bytes: size}})
	pausePoint("upload_claim:before")
	done(err == nil)
	switch {
	case errors.Is(err, jobs.ErrDataSwitching):
		return BuildStartOut{}, actions.Conflict("%s", dataSwitchingMessage)
	case errors.Is(err, jobs.ErrServiceDeleting):
		return BuildStartOut{}, actions.Conflict("the service is being deleted")
	case errors.Is(err, jobs.ErrActorSessionGone):
		return BuildStartOut{}, &actions.DeniedError{Reason: SessionGoneMessage}
	case err != nil:
		return BuildStartOut{}, err
	}
	return BuildStartOut{Service: r.project + "/" + r.name, Build: q.Number, Job: q.JobID, Status: jobs.StateQueued, Superseded: len(q.Superseded) + len(q.CancelRunning)}, nil
}

// uploadLimit is what a one-app upload token is held to (actions.UploadLimit).
type uploadLimit struct{ db *store.Store }

// Service is the service an input is about: a job's from its build or deploy, else the one
// named in "service".
func (l uploadLimit) Service(ctx context.Context, in any) (int64, error) {
	var id int64
	var err error
	switch v := in.(type) {
	case RunBuildIn:
		err = l.db.R.QueryRowContext(ctx, `SELECT service_id FROM builds WHERE job_id = ?`, v.Job).Scan(&id)
	case RunDeployIn:
		err = l.db.R.QueryRowContext(ctx, `SELECT service_id FROM deploys WHERE job_id = ?`, v.Job).Scan(&id)
	default:
		var ref struct {
			Service string `json:"service"`
		}
		raw, merr := json.Marshal(in)
		if merr != nil || json.Unmarshal(raw, &ref) != nil {
			return 0, merr
		}
		project, name, ok := strings.Cut(ref.Service, "/")
		if !ok {
			return 0, nil
		}
		err = l.db.R.QueryRowContext(ctx, `SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, name).Scan(&id)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// Others names every other service.
func (l uploadLimit) Others(ctx context.Context, own int64) ([]string, error) {
	rows, err := l.db.R.QueryContext(ctx, `SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id <> ?`, own)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// RegisterUploads adds builds.upload_begin and builds.start_upload. Call it after
// RegisterServiceActions, which gives the build engine its services.
func (e *BuildEngine) RegisterUploads(r *actions.Registry, store *uploads.Store) {
	if e.svc == nil {
		panic("deploy: RegisterUploads comes after RegisterServiceActions")
	}
	r.SetUploadLimit(uploadLimit{e.DB})
	actions.Register(r, actions.Def[UploadInfoIn, UploadInfoOut]{
		Name: "builds.upload_info", Summary: "Where serverdock up finds an app's Dockerfile, context folder and serverdock.toml. An administrator, an admin token, or a token that may only upload to that app.",
		Risk: actions.RiskRead, Scope: actions.ScopeWrite, Target: func(in UploadInfoIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in UploadInfoIn) (UploadInfoOut, error) {
			return e.uploadInfo(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[UploadBeginIn, UploadBeginOut]{
		Name: "builds.upload_begin", Summary: "Ask to send a folder to a service (serverdock up). Gives an id for ten minutes. An administrator, an admin token, or a token that may only upload to that app.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: func(in UploadBeginIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in UploadBeginIn) (UploadBeginOut, error) {
			return e.uploadBegin(ctx, c, store, in)
		},
	})
	actions.Register(r, actions.Def[StartUploadIn, BuildStartOut]{
		Name: "builds.start_upload", Summary: "Build what was uploaded and, when the build succeeds, deploy it. An administrator, an admin token, or a token that may only upload to that app.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: func(in StartUploadIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in StartUploadIn) (BuildStartOut, error) {
			return e.startUpload(withStart(ctx, in.Start), c, store, in)
		},
	})
}
