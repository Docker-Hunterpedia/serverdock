package deploy

// The switch of serverdock.toml and what the live version took from it (plan 0044, A,
// "Panel and API").

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/appconfig"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// SetConfigFileIn is the input of services.set_config_file.
type SetConfigFileIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Enabled bool   `json:"enabled" doc:"whether builds of this Git service read serverdock.toml"`
	Path    string `json:"path,omitempty" doc:"the file's path from the root of the repository; empty is serverdock.toml in the context folder"`
}

// Validate implements actions.Validator.
func (in SetConfigFileIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.Path != "" {
		if err := build.ValidConfigPath(in.Path); err != nil {
			return err
		}
	}
	return nil
}

// auditName is what the audit rows hold: the app, the switch and the path.
func (in SetConfigFileIn) auditName() string {
	if !in.Enabled {
		return in.Service + " off"
	}
	return strings.TrimSpace(in.Service + " on " + in.Path)
}

// LoweredOut is a number the file asked for that was lowered to the panel's.
type LoweredOut struct {
	Key  string `json:"key"`
	File int    `json:"file" doc:"what the file asks for: copies, MB, thousandths of a CPU, or seconds"`
	Used int    `json:"used" doc:"what the version runs with"`
}

// NotUsedOut is a setting the file names that the version does not run with, and why.
type NotUsedOut struct {
	Key    string `json:"key"`
	Reason string `json:"reason"`
}

// FromFileOut is what a version took from its serverdock.toml: names and numbers, never
// text of the file.
type FromFileOut struct {
	Commit  string       `json:"commit,omitempty"`
	Keys    []string     `json:"keys" doc:"the settings of the file the version runs with, such as app.port or env.LOG_LEVEL"`
	NotUsed []NotUsedOut `json:"not_used,omitempty" doc:"the settings the file names that the version does not run with"`
	Lowered []LoweredOut `json:"lowered,omitempty"`
	Lost    bool         `json:"lost,omitempty" doc:"the file can no longer be read; build again"`
}

// ConfigFileOut is the output of services.config_file and services.set_config_file.
type ConfigFileOut struct {
	Service string `json:"service"`
	Git     bool   `json:"git" doc:"the service has a Git source, and so a switch; without one only uploaded versions read the file"`
	Enabled bool   `json:"enabled"`
	Path    string `json:"path" doc:"as saved; empty is serverdock.toml in the context folder"`
	ReadAt  string `json:"read_at" doc:"where the next build looks"`
	// Missing: a path was typed, and the last build since then found no file there.
	Missing bool `json:"missing,omitempty" doc:"the last build found no file at the typed path, so it used the saved settings"`
	// Live is nil when the live version has no file.
	Live *FromFileOut `json:"live,omitempty"`
	Text string       `json:"text,omitempty" doc:"the live version's file, for administrators only"`
	// Values holds no command and no variable's value.
	Values map[string]string `json:"live_values,omitempty" doc:"what the live version runs with for the settings of the file that are numbers or words"`
}

// configReadAt is where the next build of a Git source looks for the file.
func configReadAt(g gitRow) string {
	if g.configPath.String != "" {
		return g.configPath.String
	}
	return path.Join(g.contextDir, appconfig.FileName)
}

// fromFileOf is what the version of s took from its file, and what of it it does not run:
// the one answer to that question, which the panel only shows.
func fromFileOf(ctx context.Context, q rowQuerier, box *secretbox.Box, service int64, f appconfig.File, s Snapshot) (*FromFileOut, error) {
	vars, err := panelVars(ctx, q, box, service, s.EnvVersionID)
	if err != nil {
		return nil, err
	}
	out := &FromFileOut{Commit: s.Commit, Keys: []string{}, Lowered: lowered(f, s)}
	for _, key := range fileKeys(f) {
		reason := ""
		part := strings.Split(key, ".")
		switch {
		case part[0] == "env" && slices.ContainsFunc(vars, func(v envDocVar) bool { return v.Name == part[1] }):
			reason = "the variable saved in the panel wins"
		case key == "deploy.before" && s.Before == nil, key == "deploy.after" && s.After == nil:
			reason = "a rollback runs no command around a deploy"
		case part[0] == "processes" && !slices.ContainsFunc(s.Processes, func(p Process) bool { return p.Name == part[1] }):
			reason = "that worker is not on the Processes card"
		case key == "app.strategy" && s.Strategy != *f.App.Strategy:
			reason = "a volume the app writes to forces stop-first"
		}
		if reason == "" {
			out.Keys = append(out.Keys, key)
		} else {
			out.NotUsed = append(out.NotUsed, NotUsedOut{Key: key, Reason: reason})
		}
	}
	return out, nil
}

// liveValues are what the live version runs with for the settings its file names, where the
// setting is a number or a word: never a command or a variable's value.
func liveValues(f appconfig.File, s Snapshot) map[string]string {
	all := map[string]string{
		"app.port": strconv.Itoa(s.ContainerPort), "app.strategy": strings.ReplaceAll(s.Strategy, "_", "-"),
		"app.drain": strconv.Itoa(s.DrainS) + " s", "app.stop_grace": strconv.Itoa(s.StopGraceS) + " s",
		"app.memory": strconv.Itoa(s.MemoryMB) + " MB", "app.cpus": strconv.FormatFloat(float64(s.CPUsMilli)/1000, 'f', -1, 64) + " CPU",
		"app.replicas": strconv.Itoa(max(s.Replicas, 1)),
		"health.path":  s.Health.Path, "health.timeout": strconv.Itoa(s.Health.TimeoutS) + " s", "health.passes": strconv.Itoa(s.Health.Passes),
	}
	if s.Static != nil {
		all["static.dir"] = s.Static.Dir
		all["static.spa"] = map[bool]string{true: "index.html for an unknown address", false: "no index.html for an unknown address"}[s.Static.SPA]
	}
	for _, p := range s.Processes {
		all["processes."+p.Name+".replicas"] = strconv.Itoa(p.Replicas)
	}
	out := map[string]string{}
	for _, key := range fileKeys(f) {
		if v, ok := all[key]; ok {
			out[key] = v
		}
	}
	return out
}

// fileKeys are the names of the settings a file gives, in its own words.
func fileKeys(f appconfig.File) []string {
	out := []string{}
	add := func(set bool, key string) {
		if set {
			out = append(out, key)
		}
	}
	a, h := f.App, f.Health
	add(a.Port != nil, "app.port")
	add(a.Command != nil, "app.command")
	add(a.Replicas != nil, "app.replicas")
	add(a.Strategy != nil, "app.strategy")
	add(a.StopGraceS != nil, "app.stop_grace")
	add(a.DrainS != nil, "app.drain")
	add(a.MemoryMB != nil, "app.memory")
	add(a.CPUsMilli != nil, "app.cpus")
	add(h.Path != nil, "health.path")
	add(h.TimeoutS != nil, "health.timeout")
	add(h.Passes != nil, "health.passes")
	for _, n := range slices.Sorted(maps.Keys(f.Processes)) {
		add(f.Processes[n].Command != nil, "processes."+n+".command")
		add(f.Processes[n].Replicas != nil, "processes."+n+".replicas")
	}
	add(f.Before != nil, "deploy.before")
	add(f.After != nil, "deploy.after")
	for _, n := range slices.Sorted(maps.Keys(f.Env)) {
		out = append(out, "env."+n)
	}
	add(f.Build.Dockerfile != nil, "build.dockerfile")
	for _, n := range slices.Sorted(maps.Keys(f.Build.Args)) {
		out = append(out, "build.args."+n)
	}
	add(len(f.Build.Secrets) != 0, "build.secrets")
	add(len(f.Require) != 0, "require.env")
	if f.Static != nil {
		out = append(out, "static.dir")
		add(f.Static.SPA != nil, "static.spa")
	}
	return out
}

// lowered are the numbers of the file that the version does not run with because the panel's
// are smaller.
func lowered(f appconfig.File, s Snapshot) []LoweredOut {
	var out []LoweredOut
	add := func(key string, file *int, used int) {
		if file != nil && used != 0 && *file > used {
			out = append(out, LoweredOut{Key: key, File: *file, Used: used})
		}
	}
	add("app.replicas", f.App.Replicas, max(s.Replicas, 1))
	add("app.memory", f.App.MemoryMB, s.MemoryMB)
	add("app.cpus", f.App.CPUsMilli, s.CPUsMilli)
	add("health.timeout", f.Health.TimeoutS, s.Health.TimeoutS)
	if f.Before != nil && s.Before != nil {
		add("deploy.before", &f.Before.TimeoutS, s.Before.TimeoutS)
	}
	if f.After != nil && s.After != nil {
		add("deploy.after", &f.After.TimeoutS, s.After.TimeoutS)
	}
	for _, n := range slices.Sorted(maps.Keys(f.Processes)) {
		if i := slices.IndexFunc(s.Processes, func(p Process) bool { return p.Name == n }); i >= 0 {
			add("processes."+n+".replicas", f.Processes[n].Replicas, s.Processes[i].Replicas)
		}
	}
	return out
}

func (d *svcDeps) configFile(ctx context.Context, ref string) (ConfigFileOut, error) {
	r, err := d.load(ctx, d.DB.R, ref)
	if err != nil {
		return ConfigFileOut{}, err
	}
	g, git, err := loadGit(ctx, d.DB.R, r.id)
	if err != nil {
		return ConfigFileOut{}, err
	}
	out := ConfigFileOut{Service: r.project + "/" + r.name, Git: git, Enabled: !git || g.configPath.Valid, Path: g.configPath.String}
	out.ReadAt = configReadAt(g)
	if git && g.configPath.String != "" {
		err := d.DB.R.QueryRowContext(ctx, `SELECT b.config_file_id IS NULL FROM builds b JOIN git_sources g ON g.service_id = b.service_id
			WHERE b.service_id = ? AND b.status = 'succeeded' AND julianday(b.created_at) >= julianday(g.updated_at) ORDER BY b.id DESC LIMIT 1`, r.id).Scan(&out.Missing)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return ConfigFileOut{}, err
		}
	}
	live, err := ParseSnapshot(r.activeSnap.String)
	if !r.activeSnap.Valid || err != nil || live.ConfigFileID == 0 {
		return out, nil
	}
	out.Live = &FromFileOut{Commit: live.Commit, Keys: []string{}}
	data, err := openConfig(ctx, d.DB.R, d.Box, r.id, live.ConfigFileID)
	if err != nil {
		out.Live.Lost = true
		return out, nil
	}
	file, err := appconfig.Read(data, appconfig.Options{Stored: true})
	if err != nil {
		out.Live.Lost = true
		return out, nil
	}
	out.Text = string(data)
	if out.Live, err = fromFileOf(ctx, d.DB.R, d.Box, r.id, file, live); err != nil {
		return ConfigFileOut{}, err
	}
	out.Values = liveValues(file, live)
	return out, nil
}

func (d *svcDeps) setConfigFile(ctx context.Context, c actions.Call, in SetConfigFileIn) (ConfigFileOut, error) {
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		cur, err := d.load(ctx, tx, in.Service)
		if err != nil {
			return err
		}
		var was sql.NullString
		err = tx.QueryRowContext(ctx, `SELECT config_path FROM git_sources WHERE service_id = ?`, cur.id).Scan(&was)
		if err == sql.ErrNoRows {
			return actions.Conflict("this service has no Git source, so it has no switch: versions built from an upload read serverdock.toml")
		}
		if err != nil {
			return err
		}
		now := sql.NullString{String: in.Path, Valid: in.Enabled}
		if !in.Enabled {
			now.String = ""
		}
		if now == was {
			return nil
		}
		// It chooses what runs.
		if err := d.bindGate(ctx, tx, c, cur.id); err != nil {
			return err
		}
		if err := accessGate(ctx, tx, c, cur.id, d.Now()); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE git_sources SET config_path = ?, updated_at = ? WHERE service_id = ?`, now, d.stamp(), cur.id)
		return err
	})
	if err != nil {
		return ConfigFileOut{}, err
	}
	return d.configFile(ctx, in.Service)
}

func registerConfigFileActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[SetConfigFileIn, ConfigFileOut]{
		Name: "services.set_config_file", Summary: "Switch serverdock.toml on or off for a Git service, and say where it is in the repository. Whoever can push to the branch then sets the settings the file names, within the panel's limits. Takes effect at the next build.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin,
		Target:      func(in SetConfigFileIn) string { return in.Service },
		AuditTarget: func(in SetConfigFileIn) string { return in.auditName() },
		Execute: func(ctx context.Context, c actions.Call, in SetConfigFileIn) (ConfigFileOut, error) {
			return d.setConfigFile(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[ServiceRefIn, ConfigFileOut]{
		Name: "services.config_file", Summary: "A service's serverdock.toml: whether it is read and where, and the text the live version was built with and what it set.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, AuditRead: true,
		Target: func(in ServiceRefIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in ServiceRefIn) (ConfigFileOut, error) {
			return d.configFile(ctx, in.Service)
		},
	})
}
