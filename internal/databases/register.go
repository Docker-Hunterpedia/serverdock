package databases

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// databases.register (plan 0044, E3) records a service that already runs a database, from a
// template or an adoption, so that it is dumped, tested and upgraded like a created one. It
// changes nothing of the service, and refuses everything ServerDock could not do that to.

// registrable are the engines whose dumps need only what is judged here.
var registrable = []string{Postgres, MySQL, Redis}

// RegisterIn is the input of databases.register.
type RegisterIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
}

// Validate implements actions.Validator.
func (in RegisterIn) Validate() error {
	project, name, ok := strings.Cut(in.Service, "/")
	if !ok || policy.ValidateName(project) != nil || policy.ValidateName(name) != nil {
		return errors.New("service: give <project>/<service>")
	}
	return nil
}

// RegisterOut is the output of databases.register.
type RegisterOut struct {
	Service      string `json:"service"`
	Engine       string `json:"engine"`
	Version      string `json:"version" doc:"the major version of the data"`
	DBName       string `json:"db_name,omitempty"`
	User         string `json:"user,omitempty"`
	Notice       string `json:"notice"`
	DatabaseOpen bool   `json:"database_open,omitempty" doc:"it accepted a wrong password over the network"`
}

// RegisterRegistration registers databases.register.
func RegisterRegistration(r *actions.Registry, d Deps) {
	if d.DB == nil || d.Registry == nil {
		panic("databases: RegisterRegistration needs the database and the registry")
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	// What databases.register refuses cannot be added afterwards either.
	r.SetGuard(d.keepRunOptions)
	actions.Register(r, actions.Def[RegisterIn, RegisterOut]{
		Name: "databases.register", Summary: "Record a service that already runs Postgres, MySQL or Redis as a database, so that it gets backups, restore tests and upgrades. It needs an official image with a version tag, one named volume at the image's data folder, its password variable and no open port, extra copy or own entrypoint. Nothing of the service changes. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in RegisterIn) string { return in.Service },
		Execute: d.register,
	})
}

// keepRunOptions refuses an entrypoint, user or working directory for a database: its
// backups and upgrades could not judge what runs.
func (d Deps) keepRunOptions(ctx context.Context, name string, in any) error {
	set, ok := in.(deploy.SetRunOptionsIn)
	if !ok || name != "services.set_run_options" || len(set.Run.Entrypoint) == 0 && set.Run.User == "" && set.Run.WorkingDir == "" {
		return nil
	}
	project, service, _ := strings.Cut(set.Service, "/")
	var database bool
	if err := d.DB.R.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM databases x JOIN services s ON s.id = x.service_id JOIN projects p ON p.id = s.project_id
		WHERE p.name = ? AND s.name = ?)`, project, service).Scan(&database); err != nil {
		return err
	}
	if database {
		return refuse("%s is a database: it keeps the image's own entrypoint, user and working directory", set.Service)
	}
	return nil
}

// engineOf is the engine and major version an image of an official repository says it is.
func engineOf(image string) (engine string, v EngineVersion, ok bool) {
	for _, e := range registrable {
		major, known := ImageVersion(e, image)
		if !known {
			continue
		}
		for _, offered := range versions[e] {
			if offered.Version == major {
				return e, offered, true
			}
		}
	}
	return "", EngineVersion{}, false
}

func refuse(format string, args ...any) error { return actions.Conflict(format, args...) }

// judge refuses a service that is not a database ServerDock can look after. It reads the
// settings only: a secret variable counts as set, and its value is never read.
func judge(s deploy.ServiceOut, env []deploy.EnvVarOut) (RegisterOut, error) {
	out := RegisterOut{Service: s.Service}
	engine, v, ok := engineOf(s.ImageRef)
	if !ok {
		return out, refuse("%s: the image must be the official postgres, mysql or redis image with a version ServerDock knows in its tag", s.Service)
	}
	out.Engine, out.Version = engine, v.Version
	switch {
	case s.PublicPort != nil:
		return out, refuse("%s has a public port: close it first", s.Service)
	case s.Replicas > 1 || len(s.Processes) > 0:
		return out, refuse("%s has more than one container: a database has one", s.Service)
	case s.Run != nil && (len(s.Run.Entrypoint) > 0 || s.Run.User != "" || s.Run.WorkingDir != ""):
		return out, refuse("%s has its own entrypoint, user or working directory in the run options, which ServerDock cannot judge: remove them first", s.Service)
	case engine == Redis && !slices.Equal(s.Command, deploy.RedisCommand):
		return out, refuse("%s: the command must be %s", s.Service, strings.Join(deploy.RedisCommand, " "))
	case engine != Redis && len(s.Command) > 0:
		return out, refuse("%s has its own command, which could open the database: remove it first", s.Service)
	}
	// The strategy needs no look: a writable volume always deploys stop-first.
	data := 0
	for _, m := range s.Volumes {
		switch {
		case m.Target != v.DataDir && !strings.HasPrefix(m.Target, v.DataDir+"/"):
			return out, refuse("%s mounts %s beside its data: a database has its data volume and nothing else", s.Service, m.Target)
		case m.Target == v.DataDir && m.Kind == policy.MountVolume && !m.ReadOnly:
			data++
		case m.Target == v.DataDir || strings.HasPrefix(m.Target, v.DataDir+"/"):
			return out, refuse("%s: %s must be one named volume, with nothing else mounted in it", s.Service, v.DataDir)
		}
	}
	if data != 1 {
		return out, refuse("%s: its data must be in a named volume at %s", s.Service, v.DataDir)
	}
	plain := map[string]string{} // secrets stand as set, without their value
	secret := map[string]bool{}
	for _, e := range env {
		if e.Secret || e.Value == nil {
			plain[e.Name], secret[e.Name] = "set", true
		} else {
			plain[e.Name] = *e.Value
		}
	}
	// A secret whose value the check reads is refused by name below.
	t := templates[engine]
	for _, name := range []string{t.UserVar, t.DBVar, "POSTGRES_HOST_AUTH_METHOD", "PGDATA"} {
		if secret[name] {
			return out, refuse("%s: %s must be a plain variable, not a secret", s.Service, name)
		}
	}
	if err := deploy.CheckDatabaseEnv(engine, plain); err != nil {
		return out, refuse("%s: %v", s.Service, err)
	}
	switch engine {
	case Postgres:
		out.User = plain[t.UserVar]
		if out.User == "" {
			out.User = "postgres"
		}
		out.DBName = plain[t.DBVar]
		if out.DBName == "" {
			out.DBName = out.User
		}
	case MySQL:
		if out.DBName = plain[t.DBVar]; out.DBName == "" {
			return out, refuse("%s: %s must name the database that is backed up", s.Service, t.DBVar)
		}
		if out.User = plain[t.UserVar]; out.User == "" {
			out.User = "root"
		}
	}
	// Both become arguments of the dump programs.
	for _, name := range []string{out.User, out.DBName} {
		if name != "" && !dbNameRe().MatchString(name) {
			return out, refuse("%s: the user and the database name must be a lowercase letter, then lowercase letters, digits and _", s.Service)
		}
	}
	return out, nil
}

func (d Deps) register(ctx context.Context, c actions.Call, in RegisterIn) (RegisterOut, error) {
	project, name, _ := strings.Cut(in.Service, "/")
	res, err := d.call(ctx, c, "services.get", map[string]any{"service": in.Service})
	if err != nil {
		return RegisterOut{}, err
	}
	s, ok := res.Out.(deploy.ServiceOut)
	if !ok {
		return RegisterOut{}, errors.New("databases: unexpected answer of services.get")
	}
	if s.Database {
		return RegisterOut{}, refuse("%s is a database already", in.Service)
	}
	// What is judged is what is recorded: nothing of it may change in between.
	before, err := judged(ctx, d.DB.R, project, name)
	if err != nil {
		return RegisterOut{}, err
	}
	res, err = d.call(ctx, c, "services.env_get", map[string]any{"service": in.Service})
	if err != nil {
		return RegisterOut{}, err
	}
	env, ok := res.Out.(deploy.EnvGetOut)
	if !ok {
		return RegisterOut{}, errors.New("databases: unexpected answer of services.env_get")
	}
	out, err := judge(s, env.Vars)
	if err != nil {
		return RegisterOut{}, err
	}
	var id int64
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var server, image string
		var domains, forwards int
		err := tx.QueryRowContext(ctx, `SELECT s.id, ifnull(p.server_name, ''), s.image_ref,
			(SELECT COUNT(*) FROM domains WHERE service_id = s.id), (SELECT COUNT(*) FROM port_forwards WHERE service_id = s.id)
			FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, name).Scan(&id, &server, &image, &domains, &forwards)
		if err != nil {
			return err
		}
		switch {
		case server != "":
			return refuse("databases work on this server only: backups do not reach another server yet")
		case image != s.ImageRef:
			return refuse("the service changed while it was being checked: try again")
		case domains > 0:
			return refuse("%s has a domain: remove it first", in.Service)
		case forwards > 0:
			return refuse("%s has an open port: close it first", in.Service)
		}
		now, err := judged(ctx, tx, project, name)
		if err != nil {
			return err
		}
		switch {
		case now != before:
			return refuse("the service changed while it was being checked: try again")
		case now.files:
			// These engines have no settings files of ServerDock's own, and one of the app's
			// could open the database to anyone.
			return refuse("%s has its own config files, saved or running, which could open the database: remove them and deploy first", in.Service)
		}
		// A deploy that waits or runs goes live after the record: it must be this version.
		if err := queuedImages(ctx, tx, id, func(ref string) error {
			if e, v, ok := engineOf(ref); !ok || e != out.Engine || v.Version != out.Version {
				return refuse("%s is being deployed with another version than its settings say: try again when that has finished", in.Service)
			}
			return nil
		}); err != nil {
			return err
		}
		// What runs is what holds the data: its version must be the one that is recorded.
		var live sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT d.snapshot_json FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, id).Scan(&live); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if live.Valid {
			snap, err := deploy.ParseSnapshot(live.String)
			if err != nil {
				return fmt.Errorf("databases: the live deploy's settings: %w", err)
			}
			if e, v, ok := engineOf(snap.ImageRef); !ok || e != out.Engine || v.Version != out.Version {
				return refuse("%s runs another version than its settings say: deploy it first", in.Service)
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO databases(service_id, engine, db_name, db_user, engine_version, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			id, out.Engine, out.DBName, out.User, out.Version, d.Now().UTC().Format(timeLayout))
		return err
	})
	if err != nil {
		return RegisterOut{}, err
	}
	out.Notice = "Recorded as a database. Set a backup schedule on its page."
	// Its own access rules came with its data: whether they let anyone in is tried, not read.
	open, checked := false, false
	if d.Open != nil {
		if open, err = d.Open(ctx, id); err == nil {
			checked = true
		}
	}
	switch {
	case !checked:
		out.Notice += " Whether it refuses a wrong password could not be checked yet: it is checked after its next deploy."
	case open:
		out.DatabaseOpen = true
		out.Notice += " Warning: it accepts a wrong password over the network. Its own access rules let anyone in who can reach it."
	}
	return out, nil
}

// facts are the settings of a service that decide whether it may be a database, as they are
// stored.
type facts struct {
	image, command, run, processes, mounts string
	publicPort, replicas, env, file        int64
	files                                  bool
}

func judged(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, project, name string) (facts, error) {
	var f facts
	err := q.QueryRowContext(ctx, `SELECT s.image_ref, ifnull(s.command_json, ''), ifnull(s.run_json, ''), ifnull(s.processes_json, ''),
		ifnull((SELECT group_concat(kind || ' ' || target || ' ' || read_only, char(10)) FROM (SELECT * FROM service_volumes WHERE service_id = s.id AND detached_at IS NULL ORDER BY target)), ''),
		ifnull(s.public_port, 0), ifnull(s.replicas, 1), ifnull(s.env_version_id, 0), ifnull(s.file_version_id, 0),
		EXISTS(SELECT 1 FROM service_file_versions v WHERE v.id = s.file_version_id AND json_array_length(v.paths_json) > 0)
			OR EXISTS(SELECT 1 FROM deploys d JOIN service_file_versions v ON v.id = json_extract(d.snapshot_json, '$.file_version_id')
				WHERE d.id = s.active_deploy_id AND json_array_length(v.paths_json) > 0)
		FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, name).
		Scan(&f.image, &f.command, &f.run, &f.processes, &f.mounts, &f.publicPort, &f.replicas, &f.env, &f.file, &f.files)
	return f, err
}

// queuedImages calls f with the image of every deploy of a service that waits or runs.
func queuedImages(ctx context.Context, tx *sql.Tx, service int64, f func(ref string) error) error {
	rows, err := tx.QueryContext(ctx, `SELECT ifnull(json_extract(snapshot_json, '$.image_ref'), '') FROM deploys WHERE service_id = ? AND status IN ('queued', 'running')`, service)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return err
		}
		if err := f(ref); err != nil {
			return err
		}
	}
	return rows.Err()
}
