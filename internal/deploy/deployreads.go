package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// deploys.list, deploys.recent, deploys.get and deploys.log (plan 0004 step 11): the reads of the
// deploy history, the live progress of a pull and the deploy log.

// DeployReadDeps is what the deploy reads need.
type DeployReadDeps struct {
	DB *store.Store
	// Progress is *Runner.Progress: the latest pull progress of a running deploy.
	// Nil means none is known.
	Progress func(deploy int64) (agentops.PullProgress, bool)
	// Logs reads the deploy logs; nil means none are kept on this server.
	Logs *DeployLogs
	// Box opens the serverdock.toml a deploy names, to say which settings came from it.
	Box *secretbox.Box
}

// DeploysListIn is the input of deploys.list.
type DeploysListIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Limit   int    `json:"limit,omitempty" doc:"how many deploys, newest first (1 to 200; default 50)"`
}

// Validate implements actions.Validator.
func (in DeploysListIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.Limit < 0 || in.Limit > KeepDeploys {
		return errors.New("limit must be between 1 and 200")
	}
	return nil
}

// DeployItem is one deploy of a service.
type DeployItem struct {
	Number     int    `json:"number"`
	Kind       string `json:"kind" doc:"deploy, redeploy, rollback or auto_update (an automatic update the system queued)"`
	Status     string `json:"status" doc:"queued, running, succeeded, failed, cancelled or superseded"`
	Stage      string `json:"stage,omitempty"`
	ReasonCode string `json:"reason_code,omitempty"`
	Reason     string `json:"reason,omitempty"`
	AppSafe    string `json:"app_safe,omitempty" doc:"yes, no or unknown: did the previous version keep serving?"`
	ImageRef   string `json:"image_ref,omitempty"`
	ImageID    string `json:"image_id,omitempty"`
	RepoDigest string `json:"repo_digest,omitempty"`
	// ImageRemoved: ServerDock removed this deploy's image (cleanup or a version delete).
	ImageRemoved bool `json:"image_removed" doc:"ServerDock removed this deploy's image from the server (disk cleanup or a version delete)"`
	// Rollback is present only for a deploy that was live once and is not live now.
	Rollback string `json:"rollback,omitempty" doc:"present for a version that was live once and is not live now: ready (ServerDock did not remove its image; Docker may still have lost it), pull_again (removed, but its registry digest pulls it again) or unavailable (removed and built here, or no digest: it cannot be rolled back to)"`
	// SchemaAhead is read from ServerDock's own rows, so it is there for every server.
	SchemaAhead int  `json:"schema_ahead,omitempty" doc:"present where rollback is: how many later deploys ran a command that may have changed the database; a rollback does not undo them"`
	Active      bool `json:"active" doc:"this is the service's live deploy"`
	WasLive     bool `json:"was_live" doc:"the deploy committed once: it can be rolled back to"`
	LogKept     bool `json:"log_kept" doc:"a deploy log file exists (read it with deploys.log)"`
	// TriggeredBy is the kind of caller that queued the deploy: user, token, mcp,
	// webhook or system. It never names a user or a token.
	TriggeredBy  string `json:"triggered_by,omitempty" doc:"who queued it: user, token, mcp, webhook or system"`
	By           string `json:"by,omitempty" doc:"the person or token that queued it, for example alice or alice, token ci; only for a signed-in session, so no AI client gets a name"`
	Strategy     string `json:"strategy,omitempty" doc:"blue_green or stop_first: the strategy this deploy's settings recorded (a rollback to it keeps it)"`
	SupersededBy int    `json:"superseded_by,omitempty" doc:"for a superseded deploy: the number of the deploy that replaced it in the queue"`
	CreatedAt    string `json:"created_at"`
	StartedAt    string `json:"started_at,omitempty"`
	FinishedAt   string `json:"finished_at,omitempty"`
}

// DeploysListOut is the output of deploys.list.
type DeploysListOut struct {
	Service string       `json:"service"`
	Deploys []DeployItem `json:"deploys"`
}

// DeploysRecentIn is the input of deploys.recent.
type DeploysRecentIn struct {
	Limit int `json:"limit,omitempty" doc:"how many deploys, newest first (1 to 20; default 8)"`
}

// Validate implements actions.Validator.
func (in DeploysRecentIn) Validate() error {
	if in.Limit < 0 || in.Limit > 20 {
		return errors.New("limit must be between 1 and 20")
	}
	return nil
}

// RecentDeploy is one deploy in deploys.recent: what the Home page shows of it.
type RecentDeploy struct {
	Service    string `json:"service" doc:"<project>/<service>"`
	Number     int    `json:"number"`
	Kind       string `json:"kind" doc:"deploy, redeploy, rollback or auto_update"`
	Status     string `json:"status" doc:"queued, running, succeeded, failed, cancelled or superseded"`
	ImageRef   string `json:"image_ref,omitempty"`
	Active     bool   `json:"active" doc:"this is the service's live deploy"`
	CreatedAt  string `json:"created_at"`
	StartedAt  string `json:"started_at,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
}

// DeploysRecentOut is the output of deploys.recent.
type DeploysRecentOut struct {
	Deploys []RecentDeploy `json:"deploys"`
}

// DeploysGetIn is the input of deploys.get and deploys.log.
type DeploysGetIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Number  int    `json:"number" doc:"the deploy's number"`
}

// Validate implements actions.Validator.
func (in DeploysGetIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.Number < 1 {
		return errors.New("number must be 1 or more")
	}
	return nil
}

// StageItem is one stage of a deploy.
type StageItem struct {
	Stage      string `json:"stage"`
	State      string `json:"state" doc:"pending, running, ok, failed or skipped"`
	StartedAt  string `json:"started_at,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

// PullProgressOut is the latest progress of the image pull of a running deploy
// (in memory: it is not stored; the final summary is the pull stage's detail).
type PullProgressOut struct {
	Layers     int    `json:"layers"`
	LayersDone int    `json:"layers_done"`
	Bytes      int64  `json:"bytes"`
	BytesTotal int64  `json:"bytes_total"`
	Status     string `json:"status,omitempty"`
}

// DeployConfigOut is what a deploy's snapshot froze besides its image: the env
// version it ran with (never a value), its mounts and limits. A deploy made before
// version 2 snapshots has none of it.
type DeployConfigOut struct {
	EnvVersion      int        `json:"env_version,omitempty" doc:"the number of the environment variables version this deploy runs with; 0 or absent: none"`
	FileVersion     int        `json:"file_version,omitempty" doc:"the number of the config files version this deploy runs with; 0 or absent: none"`
	StrategyForced  bool       `json:"strategy_forced,omitempty" doc:"the service's setting was blue_green, but a writable mount made this deploy stop_first"`
	Mounts          []MountOut `json:"mounts,omitempty"`
	MemoryMB        int        `json:"memory_mb,omitempty"`
	CPUsMilli       int        `json:"cpus_milli,omitempty"`
	NoNewPrivileges bool       `json:"no_new_privileges,omitempty"`
}

// MountOut is one mount a deploy recorded.
type MountOut struct {
	Kind     string `json:"kind" doc:"volume or bind"`
	Source   string `json:"source" doc:"the volume's short name, or the bind source path as saved"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

// DeploysGetOut is the output of deploys.get.
type DeploysGetOut struct {
	Service     string           `json:"service"`
	Deploy      DeployItem       `json:"deploy"`
	Stages      []StageItem      `json:"stages"`
	Progress    *PullProgressOut `json:"progress,omitempty" doc:"the pull's latest progress, only while the deploy is pulling"`
	Cancellable bool             `json:"cancellable" doc:"deploys.cancel would take effect now (false inside switch, commit, drain and stop_old, once a cancel was asked, and after the end)"`
	Commands    []TaskOut        `json:"commands,omitempty" doc:"the commands that ran before and after this deploy, oldest first; read what one printed with services.command_output"`
	Differs     []string         `json:"differs_from_live,omitempty" doc:"the settings this deploy ran with that the live version does not have (names, never values): image, commit, port, health_check, strategy, timings, environment, shared_variables, files, storage, memory, cpus, no_new_privileges, command, run_options, config_file, deploy_commands"`
	Config      *DeployConfigOut `json:"config,omitempty" doc:"what the deploy's snapshot froze: env version number, mounts, limits (absent when it froze none)"`
	FromFile    *FromFileOut     `json:"config_file,omitempty" doc:"what the deploy took from serverdock.toml: names of settings and numbers that were lowered"`
	WaitsFor    []string         `json:"waits_for,omitempty" doc:"while queued: the apps (<project>/<service>) whose deploys have to succeed first"`
	Ahead       *BuildAhead      `json:"waits_for_build,omitempty" doc:"while queued: the running build of this app that has to end first"`
	// ChangesData: an upgrade, a restore, a switch of a volume or a move. Running it again is not a redeploy.
	ChangesData bool   `json:"changes_data,omitempty" doc:"this deploy changes the app's data (upgrade, restore, volume switch or move); services.redeploy does not run it again"`
	by          string // the queuing actor's id, for Deploy.By
}

// DeploysLogOut is the output of deploys.log.
type DeploysLogOut struct {
	Service   string `json:"service"`
	Number    int    `json:"number"`
	Kept      bool   `json:"kept" doc:"false: there is no log; message says why"`
	Text      string `json:"text,omitempty" doc:"the log (at most 1 MiB), cleaned of control and bidirectional characters; show it as plain text"`
	Truncated bool   `json:"truncated,omitempty"`
	Message   string `json:"message,omitempty"`
}

type deployReads struct{ DeployReadDeps }

// RegisterDeployReadActions registers deploys.list, deploys.recent, deploys.get and deploys.log.
// It panics on a missing database (a wiring bug fails at start).
func RegisterDeployReadActions(r *actions.Registry, deps DeployReadDeps) {
	if deps.DB == nil {
		panic("deploy: RegisterDeployReadActions needs a database")
	}
	d := &deployReads{deps}
	actions.Register(r, actions.Def[DeploysListIn, DeploysListOut]{
		Name: "deploys.list", Summary: "List a service's deploys, newest first: status, stage, reason, whether it was once live, whether a log is kept.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, c actions.Call, in DeploysListIn) (DeploysListOut, error) {
			return d.list(ctx, in, c.Actor.Kind() == actions.KindUser)
		},
	})
	actions.Register(r, actions.Def[DeploysRecentIn, DeploysRecentOut]{
		Name: "deploys.recent", Summary: "The newest deploys of all services, for the Home page.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in DeploysRecentIn) (DeploysRecentOut, error) {
			return d.recent(ctx, in)
		},
	})
	actions.Register(r, actions.Def[DeploysGetIn, DeploysGetOut]{
		Name: "deploys.get", Summary: "One deploy: its stages, the live progress of its image pull, and whether it can be cancelled now.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, c actions.Call, in DeploysGetIn) (DeploysGetOut, error) {
			out, err := d.get(ctx, in)
			if err == nil && c.Actor.Kind() == actions.KindUser {
				out.Deploy.By = auth.ActorNames(ctx, d.DB.R)(out.Deploy.TriggeredBy, out.by)
			}
			return out, err
		},
	})
	actions.Register(r, actions.Def[DeploysGetIn, DeploysLogOut]{
		Name: "deploys.log", Summary: "The log of a deploy: its stages and the tail of its container's output (at most 1 MiB, cleaned). Container output can hold credentials, so an API token needs write scope; MCP never gets it. The app's secret values and the registry password are removed first; the read is audited (the intent is recorded before the log is read, and no log is shown if it cannot be).",
		Risk: actions.RiskRead, Scope: actions.ScopeWrite, AuditRead: true,
		Target: func(in DeploysGetIn) string { return fmt.Sprintf("%s#%d", in.Service, in.Number) },
		Execute: func(ctx context.Context, _ actions.Call, in DeploysGetIn) (DeploysLogOut, error) {
			return d.log(ctx, in)
		},
	})
}

const deployItemCols = `d.id, d.service_id, d.number, d.kind, d.status, d.stage, d.reason_code, d.reason, d.app_safe, json_extract(d.snapshot_json, '$.image_ref'),
	d.image_id, d.repo_digest, COALESCE(d.id = s.active_deploy_id, 0), d.committed_at IS NOT NULL, d.created_at, d.started_at, d.finished_at,
	d.actor_kind, d.actor_id, COALESCE((SELECT x.number FROM deploys x WHERE x.id = d.superseded_by), 0), COALESCE(json_extract(d.snapshot_json, '$.strategy'), ''),
	d.image_removed_at IS NOT NULL, CASE WHEN d.image_removed_at IS NOT NULL THEN d.snapshot_json END,
	EXISTS(SELECT 1 FROM app_moves m WHERE m.from_service_id = d.service_id AND m.state IN ` + appWaits + `)`

type itemRow struct {
	id, service int64
	actorID     string
	item        DeployItem
}

func scanItem(s rowScanner, extra ...any) (itemRow, error) {
	var r itemRow
	var stage, code, reason, safe, image, imageID, digest, started, finished sql.NullString
	var active, was, removed, moved bool
	var removedSnap sql.NullString
	dst := append([]any{&r.id, &r.service, &r.item.Number, &r.item.Kind, &r.item.Status, &stage, &code, &reason, &safe, &image, &imageID, &digest,
		&active, &was, &r.item.CreatedAt, &started, &finished, &r.item.TriggeredBy, &r.actorID, &r.item.SupersededBy, &r.item.Strategy, &removed, &removedSnap, &moved}, extra...)
	if err := s.Scan(dst...); err != nil {
		return r, err
	}
	r.item.Stage, r.item.ReasonCode, r.item.Reason, r.item.AppSafe = stage.String, code.String, reason.String, safe.String
	r.item.ImageRef, r.item.ImageID, r.item.RepoDigest = image.String, imageID.String, digest.String
	r.item.Active, r.item.WasLive, r.item.StartedAt, r.item.FinishedAt = active, was, started.String, finished.String
	r.item.ImageRemoved = removed
	if was && !active && !moved { // a moved app offers no Rollback (plan 0046): Go back is the way
		r.item.Rollback = rollbackState(removed, removedSnap, imageID, digest)
	}
	return r, nil
}

func (d *deployReads) serviceID(ctx context.Context, ref string) (int64, error) {
	project, name, err := splitRef(ref)
	if err != nil {
		return 0, actions.InvalidInput("%v", err)
	}
	var id int64
	err = d.DB.R.QueryRowContext(ctx, `SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, actions.NotFound("no service %s/%s", project, name)
	}
	return id, err
}

// recent reads the newest rows by id, so it never walks the whole history.
func (d *deployReads) recent(ctx context.Context, in DeploysRecentIn) (DeploysRecentOut, error) {
	limit := in.Limit
	if limit == 0 {
		limit = 8
	}
	out := DeploysRecentOut{Deploys: []RecentDeploy{}}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT p.name || '/' || s.name, d.number, d.kind, d.status, COALESCE(json_extract(d.snapshot_json, '$.image_ref'), ''),
		COALESCE(d.id = s.active_deploy_id, 0), d.created_at, COALESCE(d.started_at, ''), COALESCE(d.finished_at, '')
		FROM deploys d JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id ORDER BY d.id DESC LIMIT ?`, limit)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var r RecentDeploy
		if err := rows.Scan(&r.Service, &r.Number, &r.Kind, &r.Status, &r.ImageRef, &r.Active, &r.CreatedAt, &r.StartedAt, &r.FinishedAt); err != nil {
			return out, err
		}
		out.Deploys = append(out.Deploys, r)
	}
	return out, rows.Err()
}

func (d *deployReads) list(ctx context.Context, in DeploysListIn, withNames bool) (DeploysListOut, error) {
	svc, err := d.serviceID(ctx, in.Service)
	if err != nil {
		return DeploysListOut{}, err
	}
	limit := in.Limit
	if limit == 0 {
		limit = 50
	}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT `+deployItemCols+` FROM deploys d JOIN services s ON s.id = d.service_id
		WHERE d.service_id = ? ORDER BY d.number DESC LIMIT ?`, svc, limit)
	if err != nil {
		return DeploysListOut{}, err
	}
	defer rows.Close()
	kept := d.Logs.Kept(svc)
	out := DeploysListOut{Service: in.Service, Deploys: []DeployItem{}}
	var actors []string
	for rows.Next() {
		r, err := scanItem(rows)
		if err != nil {
			return DeploysListOut{}, err
		}
		r.item.LogKept = kept[r.id]
		out.Deploys = append(out.Deploys, r.item)
		actors = append(actors, r.actorID)
	}
	if err := rows.Err(); err != nil {
		return DeploysListOut{}, err
	}
	rows.Close()
	for i := range out.Deploys {
		if err := d.schemaAhead(ctx, svc, &out.Deploys[i]); err != nil {
			return DeploysListOut{}, err
		}
	}
	if withNames {
		names := auth.ActorNames(ctx, d.DB.R)
		for i := range out.Deploys {
			out.Deploys[i].By = names(out.Deploys[i].TriggeredBy, actors[i])
		}
	}
	return out, nil
}

// schemaAhead counts the releases a rollback to item would leave in the database.
func (d *deployReads) schemaAhead(ctx context.Context, service int64, item *DeployItem) (err error) {
	if item.Rollback != "" {
		item.SchemaAhead, err = releasesAfter(ctx, d.DB.R, service, item.Number)
	}
	return err
}

func (d *deployReads) one(ctx context.Context, ref string, number int, extra ...any) (itemRow, error) {
	project, name, err := splitRef(ref)
	if err != nil {
		return itemRow{}, actions.InvalidInput("%v", err)
	}
	r, err := scanItem(d.DB.R.QueryRowContext(ctx, `SELECT `+deployItemCols+`, COALESCE(j.cancel_requested, 0), j.id IS NOT NULL
		FROM deploys d JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id LEFT JOIN jobs j ON j.id = d.job_id
		WHERE p.name = ? AND s.name = ? AND d.number = ?`, project, name, number), extra...)
	if errors.Is(err, sql.ErrNoRows) {
		return itemRow{}, actions.NotFound("no deploy #%d of %s", number, ref)
	}
	return r, err
}

// fromFile is what the deploy of s took from its file.
func (d *deployReads) fromFile(ctx context.Context, service int64, s Snapshot) *FromFileOut {
	lost := &FromFileOut{Commit: s.Commit, Keys: []string{}, Lost: true}
	file, err := readStored(ctx, d.DB.R, d.Box, service, s.ConfigFileID)
	if err != nil {
		return lost
	}
	out, err := fromFileOf(ctx, d.DB.R, d.Box, service, file, s)
	if err != nil {
		return lost
	}
	return out
}

func (d *deployReads) get(ctx context.Context, in DeploysGetIn) (DeploysGetOut, error) {
	var cancelAsked, hasJob bool
	r, err := d.one(ctx, in.Service, in.Number, &cancelAsked, &hasJob)
	if err != nil {
		return DeploysGetOut{}, err
	}
	out := DeploysGetOut{Service: in.Service, Deploy: r.item, Stages: []StageItem{}, by: r.actorID}
	r.item.LogKept = d.Logs.Kept(r.service)[r.id]
	if err := d.schemaAhead(ctx, r.service, &r.item); err != nil {
		return DeploysGetOut{}, err
	}
	out.Deploy = r.item
	if out.Ahead, err = buildAhead(ctx, d.DB.R, "deploys", r.id); err != nil {
		return DeploysGetOut{}, err
	}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT stage, state, started_at, finished_at, detail FROM deploy_stages WHERE deploy_id = ? ORDER BY rowid`, r.id)
	if err != nil {
		return DeploysGetOut{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var s StageItem
		var started, finished, detail sql.NullString
		if err := rows.Scan(&s.Stage, &s.State, &started, &finished, &detail); err != nil {
			return DeploysGetOut{}, err
		}
		s.StartedAt, s.FinishedAt, s.Detail = started.String, finished.String, detail.String
		out.Stages = append(out.Stages, s)
	}
	if err := rows.Err(); err != nil {
		return DeploysGetOut{}, err
	}
	rows.Close()
	if out.Commands, err = tasksWhere(ctx, d.DB.R, `t.deploy_id = ? ORDER BY t.id`, r.id); err != nil {
		return DeploysGetOut{}, err
	}
	live := r.item.Status == StatusQueued || r.item.Status == StatusRunning
	if live && r.item.Stage == StagePull && d.Progress != nil {
		if p, ok := d.Progress(r.id); ok {
			out.Progress = &PullProgressOut{Layers: p.Layers, LayersDone: p.LayersDone, Bytes: p.Bytes, BytesTotal: p.BytesTotal, Status: agent.CleanText(p.Status, 64)}
		}
	}
	if r.item.Status == StatusQueued {
		if out.WaitsFor, err = d.waitsFor(ctx, r.id); err != nil {
			return DeploysGetOut{}, err
		}
	}
	out.Cancellable = live && hasJob && !cancelAsked && CancellableStage(r.item.Stage)
	if err := d.DB.R.QueryRowContext(ctx, `SELECT json_extract(snapshot_json, '$.switch') IS NOT NULL OR COALESCE(json_extract(snapshot_json, '$.move'), 0) > 0
		FROM deploys WHERE id = ?`, r.id).Scan(&out.ChangesData); err != nil {
		return DeploysGetOut{}, err
	}
	var raw string
	var active sql.NullString
	if err := d.DB.R.QueryRowContext(ctx, `SELECT d.snapshot_json, l.snapshot_json FROM deploys d JOIN services s ON s.id = d.service_id
		LEFT JOIN deploys l ON l.id = s.active_deploy_id AND l.id != d.id WHERE d.id = ?`, r.id).Scan(&raw, &active); err == nil {
		if own, err := ParseSnapshot(raw); err == nil && own.ConfigFileID != 0 {
			out.FromFile = d.fromFile(ctx, r.service, own)
		}
		if own, err := ParseSnapshot(raw); err == nil && active.Valid {
			if now, err := ParseSnapshot(active.String); err == nil {
				out.Differs = snapshotDiffers(own, now)
			}
		}
		if snap, err := ParseSnapshot(raw); err == nil && snap.hasV2Fields() {
			c := &DeployConfigOut{EnvVersion: snap.EnvVersion, FileVersion: snap.FileVersion, StrategyForced: snap.StrategyForced, MemoryMB: snap.MemoryMB, CPUsMilli: snap.CPUsMilli, NoNewPrivileges: snap.NoNewPrivileges}
			for _, m := range snap.Mounts {
				c.Mounts = append(c.Mounts, MountOut{Kind: m.Kind, Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly})
			}
			out.Config = c
		}
	}
	return out, nil
}

func (d *deployReads) log(ctx context.Context, in DeploysGetIn) (DeploysLogOut, error) {
	r, err := d.one(ctx, in.Service, in.Number, new(bool), new(bool))
	if err != nil {
		return DeploysLogOut{}, err
	}
	out := DeploysLogOut{Service: in.Service, Number: in.Number}
	// Read through the redactor only: the app's secret values and the registry password
	// are removed from the text BEFORE it is cut. When they cannot be gathered nothing
	// is shown (fail closed).
	text, truncated, err := d.Logs.ReadRedacted(ctx, r.service, r.id)
	switch {
	case err == nil:
		out.Kept, out.Text, out.Truncated = true, text, truncated
		return out, nil
	case errors.Is(err, ErrSecretsUnavailable):
		return DeploysLogOut{}, actions.Unavailable("the log cannot be shown safely right now")
	case errors.Is(err, ErrLogBusy):
		return DeploysLogOut{}, actions.Unavailable("deploy logs are being read right now; try again in a moment")
	case !errors.Is(err, ErrNoLog):
		return DeploysLogOut{}, actions.Unavailable("the log of deploy #%d could not be read", in.Number)
	}
	switch {
	case d.Logs == nil || d.Logs.Root == "":
		out.Message = "Deploy logs are not kept on this server"
	case r.item.Status == StatusQueued || r.item.Status == StatusRunning:
		out.Message = "No log yet: a deploy's log is kept when its container is removed"
	case r.item.Active:
		out.Message = "No log yet: the log of the live version is kept when a newer deploy replaces it"
	default:
		var recent bool
		if err := d.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM (SELECT id FROM deploys WHERE service_id = ? ORDER BY number DESC LIMIT ?) WHERE id = ?)`,
			r.service, LogKeep, r.id).Scan(&recent); err != nil {
			return DeploysLogOut{}, err
		}
		if recent {
			out.Message = "No log was kept for this deploy: it never ran a container, or the log could not be written"
		} else {
			out.Message = NoLogMessage
		}
	}
	return out, nil
}

// Rollback states of a version that was live once (plan 0019 D6).
const (
	RollbackReady       = "ready"
	RollbackPullAgain   = "pull_again"
	RollbackUnavailable = "unavailable"
)

// rollbackState says what a rollback to the deploy can count on, from the database alone.
// An image removed outside ServerDock is not known until a rollback tries it, so ready
// means only that ServerDock did not remove it.
func rollbackState(removed bool, snapshot, imageID, digest sql.NullString) string {
	if !removed {
		return RollbackReady
	}
	if digestPullable(snapshot.String, imageID, digest) {
		return RollbackPullAgain
	}
	return RollbackUnavailable
}

// digestPullable: the deploy has a repo digest that passes the snapshot's validation
// (the same check pinned makes) and is not an image built on this server, which no
// registry has.
func digestPullable(snapshot string, imageID, digest sql.NullString) bool {
	snap, err := pinned(snapshot, imageID, digest)
	if err != nil || snap.RepoDigest == "" {
		return false
	}
	r, err := policy.ParseRef(snap.RepoDigest)
	if err != nil || strings.EqualFold(r.Host, build.ImageHost) {
		return false
	}
	return true
}

// waitsFor names the apps whose jobs the queued deploy still waits for (jobs, job_waits).
func (d *deployReads) waitsFor(ctx context.Context, deploy int64) ([]string, error) {
	rows, err := d.DB.R.QueryContext(ctx, `SELECT DISTINCT p.name || '/' || s.name FROM deploys d
		JOIN job_waits w ON w.job_id = d.job_id JOIN jobs j ON j.id = w.after_job_id AND j.state <> 'succeeded'
		JOIN services s ON j.lock_key = 'service:' || s.id JOIN projects p ON p.id = s.project_id
		WHERE d.id = ? ORDER BY 1`, deploy)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		out = append(out, ref)
	}
	return out, rows.Err()
}
