package deploy

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// The investigate.* reads (plan 0038): what is wrong, why a deploy failed and what happened
// lately, in one call each. They are made for an AI client's first question, so none of them
// carries a log line, a command's output, a value of a variable or an audit argument.

const (
	investigateMaxHours = 168
	investigateMaxItems = 100
)

// InvestigateOverviewOut is the output of investigate.overview.
type InvestigateOverviewOut struct {
	Services int          `json:"services" doc:"how many services there are"`
	Problems []ProblemOut `json:"problems" doc:"empty when nothing is known to be wrong"`
}

// ProblemOut is one thing that is wrong now.
type ProblemOut struct {
	Service string `json:"service,omitempty" doc:"absent: the problem is about the server"`
	Problem string `json:"problem" doc:"not_running, state_unknown, last_deploy_failed, needs_attention, route_error or alert"`
	Detail  string `json:"detail"`
	Since   string `json:"since,omitempty" doc:"absent when ServerDock does not know"`
}

// InvestigateDeployIn is the input of investigate.deploy.
type InvestigateDeployIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Number  int    `json:"number,omitempty" doc:"the deploy's number; left out: the newest failed one"`
}

// Validate implements actions.Validator.
func (in InvestigateDeployIn) Validate() error {
	if in.Number < 0 {
		return errors.New("number must be 1 or more")
	}
	return ServiceRefIn{Service: in.Service}.Validate()
}

// InvestigateDeployOut is the output of investigate.deploy.
type InvestigateDeployOut struct {
	Service     string   `json:"service"`
	Number      int      `json:"number"`
	Kind        string   `json:"kind"`
	Status      string   `json:"status"`
	FailedStage string   `json:"failed_stage,omitempty"`
	ReasonCode  string   `json:"reason_code,omitempty"`
	Reason      string   `json:"reason,omitempty" doc:"ServerDock's own words, never the app's output"`
	AppSafe     string   `json:"app_safe,omitempty" doc:"yes, no or unknown: did the version before it keep serving?"`
	FinishedAt  string   `json:"finished_at,omitempty"`
	LastGood    int      `json:"last_good,omitempty" doc:"the newest deploy before it that went live; absent: none is kept"`
	Differs     []string `json:"differs,omitempty" doc:"which settings differ from the last good one: names only, never a value. Of the variables it says only that they changed"`
	Compared    bool     `json:"compared" doc:"false: there was nothing to compare with, so an empty differs says nothing"`
}

// InvestigateChangesIn is the input of investigate.changes.
type InvestigateChangesIn struct {
	Service string `json:"service,omitempty" doc:"<project>/<service>; left out: every service"`
	Hours   int    `json:"hours,omitempty" doc:"how far back, 1 to 168 (default 24)"`
}

// Validate implements actions.Validator.
func (in InvestigateChangesIn) Validate() error {
	if in.Hours < 0 || in.Hours > investigateMaxHours {
		return errors.New("hours must be between 1 and 168")
	}
	if in.Service == "" {
		return nil
	}
	return ServiceRefIn{Service: in.Service}.Validate()
}

// InvestigateChangesOut is the output of investigate.changes.
type InvestigateChangesOut struct {
	Since   string       `json:"since"`
	Changes []ChangeItem `json:"changes" doc:"newest first, at most 100"`
	More    bool         `json:"more" doc:"there were more than fit"`
}

// ChangeItem is one deploy or build.
type ChangeItem struct {
	At      string `json:"at"`
	Service string `json:"service"`
	Action  string `json:"action" doc:"deploy, redeploy, rollback, auto_update (an automatic update) or build"`
	Number  int    `json:"number"`
	Outcome string `json:"outcome" doc:"queued, running, succeeded, failed, cancelled or superseded"`
}

func registerInvestigate(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[actions.None, InvestigateOverviewOut]{
		Name: "investigate.overview", Summary: "What is failing now, and since when: services that don't run, failed last deploys, routes that don't work and open alerts. No logs.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (InvestigateOverviewOut, error) {
			return d.investigateOverview(ctx)
		},
	})
	actions.Register(r, actions.Def[InvestigateDeployIn, InvestigateDeployOut]{
		Name: "investigate.deploy", Summary: "Why a deploy failed: the stage, ServerDock's own reason, and which settings differ from the last version that went live (names, never values). No logs.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in InvestigateDeployIn) (InvestigateDeployOut, error) {
			return d.investigateDeploy(ctx, in)
		},
	})
	actions.Register(r, actions.Def[InvestigateChangesIn, InvestigateChangesOut]{
		Name: "investigate.changes", Summary: "What changed lately: the deploys, automatic updates and builds of one service or of all, newest first, with how each ended.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in InvestigateChangesIn) (InvestigateChangesOut, error) {
			return d.investigateChanges(ctx, in)
		},
	})
}

func (d *svcDeps) investigateOverview(ctx context.Context) (InvestigateOverviewOut, error) {
	list, err := d.list(ctx)
	if err != nil {
		return InvestigateOverviewOut{}, err
	}
	out := InvestigateOverviewOut{Services: len(list.Services), Problems: []ProblemOut{}}
	add := func(service, problem, detail, since string) {
		out.Problems = append(out.Problems, ProblemOut{service, problem, detail, since})
	}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT a.kind, COALESCE(p.name || '/' || s.name, ''), a.title, a.first_at FROM alerts a
		LEFT JOIN services s ON s.id = a.service_id LEFT JOIN projects p ON p.id = s.project_id WHERE a.resolved_at IS NULL ORDER BY a.last_at DESC LIMIT 50`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var open []ProblemOut
	down := map[string]string{} // a service's stopped alert knows since when
	for rows.Next() {
		var kind, service, title string
		var first int64
		if err := rows.Scan(&kind, &service, &title, &first); err != nil {
			return out, err
		}
		since := time.Unix(first, 0).UTC().Format(time.RFC3339)
		if kind == "service_unhealthy" {
			down[service] = since
		}
		open = append(open, ProblemOut{service, "alert", title, since})
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	for _, s := range list.Services {
		switch s.State {
		case "running", "not_deployed":
		case ServiceUnknown:
			add(s.Service, "state_unknown", "ServerDock can't see now whether it runs", "")
		default:
			add(s.Service, "not_running", s.State, down[s.Service])
		}
		if l := s.LastDeploy; l != nil && l.Status == StatusFailed {
			add(s.Service, "last_deploy_failed", l.ReasonCode, l.FinishedAt)
		}
		if s.NeedsAttention != "" {
			add(s.Service, "needs_attention", s.NeedsAttention, "")
		}
		if s.RouteError != "" {
			add(s.Service, "route_error", s.RouteError, "")
		}
	}
	out.Problems = append(out.Problems, open...)
	return out, nil
}

func (d *svcDeps) investigateDeploy(ctx context.Context, in InvestigateDeployIn) (InvestigateDeployOut, error) {
	out := InvestigateDeployOut{Service: in.Service}
	row, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return out, err
	}
	var id int64
	var snap string
	var stage, code, reason, safe, finished sql.NullString
	err = d.DB.R.QueryRowContext(ctx, `SELECT id, number, kind, status, stage, reason_code, reason, app_safe, finished_at, snapshot_json FROM deploys
		WHERE service_id = ?1 AND ((?2 = 0 AND status = 'failed') OR number = ?2) ORDER BY id DESC LIMIT 1`, row.id, in.Number).
		Scan(&id, &out.Number, &out.Kind, &out.Status, &stage, &code, &reason, &safe, &finished, &snap)
	if errors.Is(err, sql.ErrNoRows) {
		if in.Number == 0 {
			return out, actions.NotFound("%s has no failed deploy", in.Service)
		}
		return out, actions.NotFound("no deploy #%d of %s", in.Number, in.Service)
	}
	if err != nil {
		return out, err
	}
	out.ReasonCode, out.Reason, out.AppSafe, out.FinishedAt = code.String, reason.String, safe.String, finished.String
	if out.Status == StatusFailed {
		out.FailedStage = stage.String
	}
	var good string
	err = d.DB.R.QueryRowContext(ctx, `SELECT number, snapshot_json FROM deploys WHERE service_id = ? AND id < ? AND committed_at IS NOT NULL ORDER BY id DESC LIMIT 1`, row.id, id).Scan(&out.LastGood, &good)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	was, err := ParseSnapshot(good)
	now, err2 := ParseSnapshot(snap)
	if err != nil || err2 != nil { // one from an older ServerDock: say that nothing was compared
		return out, nil
	}
	out.Compared, out.Differs = true, snapshotDiffers(was, now)
	return out, nil
}

// snapshotDiffers names the settings two deploys do not share.
func snapshotDiffers(a, b Snapshot) []string {
	var out []string
	for _, f := range []struct {
		name string
		a, b any
	}{
		{"image", a.ImageRef, b.ImageRef}, {"commit", a.Commit, b.Commit}, {"port", a.ContainerPort, b.ContainerPort}, {"health_check", a.Health, b.Health},
		{"strategy", a.Strategy, b.Strategy}, {"timings", [2]int{a.DrainS, a.StopGraceS}, [2]int{b.DrainS, b.StopGraceS}},
		{"environment", a.EnvVersionID, b.EnvVersionID}, {"shared_variables", a.sharedIDs(), b.sharedIDs()}, {"files", a.FileVersionID, b.FileVersionID}, {"storage", append([]SnapMount{}, a.Mounts...), append([]SnapMount{}, b.Mounts...)},
		{"memory", a.MemoryMB, b.MemoryMB}, {"cpus", a.CPUsMilli, b.CPUsMilli}, {"no_new_privileges", a.NoNewPrivileges, b.NoNewPrivileges},
		{"copies", max(a.Replicas, 1), max(b.Replicas, 1)}, {"processes", append([]Process{}, a.Processes...), append([]Process{}, b.Processes...)}, {"static", a.Static, b.Static},
		{"run_options", a.Run, b.Run}, {"config_file", a.ConfigFileID, b.ConfigFileID},
		{"command", append([]string{}, a.Command...), append([]string{}, b.Command...)}, {"deploy_commands", [2]*DeployCommand{a.Before, a.After}, [2]*DeployCommand{b.Before, b.After}},
	} {
		if !reflect.DeepEqual(f.a, f.b) {
			out = append(out, f.name)
		}
	}
	return out
}

func (d *svcDeps) investigateChanges(ctx context.Context, in InvestigateChangesIn) (InvestigateChangesOut, error) {
	hours := in.Hours
	if hours == 0 {
		hours = 24
	}
	from := d.Now().Add(-time.Duration(hours) * time.Hour).UTC().Format(timeLayout)
	out := InvestigateChangesOut{Since: from, Changes: []ChangeItem{}}
	var service int64
	if in.Service != "" {
		row, err := d.load(ctx, d.DB.R, in.Service)
		if err != nil {
			return out, err
		}
		service = row.id
	}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT c.created_at, p.name || '/' || s.name, c.action, c.number, c.status FROM (
			SELECT created_at, service_id, kind AS action, number, status FROM deploys WHERE created_at >= ?1 AND (?2 = 0 OR service_id = ?2)
			UNION ALL SELECT created_at, service_id, 'build', number, status FROM builds WHERE created_at >= ?1 AND (?2 = 0 OR service_id = ?2)
		) c JOIN services s ON s.id = c.service_id JOIN projects p ON p.id = s.project_id ORDER BY c.created_at DESC LIMIT ?3`, from, service, investigateMaxItems+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var c ChangeItem
		if err := rows.Scan(&c.At, &c.Service, &c.Action, &c.Number, &c.Outcome); err != nil {
			return out, err
		}
		out.Changes = append(out.Changes, c)
	}
	if len(out.Changes) > investigateMaxItems {
		out.Changes, out.More = out.Changes[:investigateMaxItems], true
	}
	return out, rows.Err()
}
