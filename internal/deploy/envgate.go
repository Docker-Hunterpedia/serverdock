package deploy

// A variable can run code: the loader, a shell or a language runtime reads some names at the
// start, and a saved command can hold a variable's value. Beside a bind mount whoever chooses
// what runs can read the host's files (bindGate), so such a variable is added or given
// another value only by a person with a fresh code.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// The names that make a program run other code, compared as Linux does (exact case). ENV is
// not one of them: a shell reads it only when it is interactive.
var (
	codeEnvNames = []string{
		"PATH", "GCONV_PATH", "BASH_ENV", "SHELLOPTS", "PS4",
		"NODE_OPTIONS", "NODE_PATH",
		"PYTHONPATH", "PYTHONHOME",
		"PERL5OPT", "PERL5LIB", "RUBYOPT", "RUBYLIB",
		"JAVA_TOOL_OPTIONS", "_JAVA_OPTIONS", "JDK_JAVA_OPTIONS",
		"PHPRC", "PHP_INI_SCAN_DIR",
		"DOTNET_STARTUP_HOOKS",
	}
	codeEnvPrefixes = []string{"LD_", "CORECLR_"}
)

func codeEnvName(n string) bool {
	return slices.Contains(codeEnvNames, n) || slices.ContainsFunc(codeEnvPrefixes, func(p string) bool { return strings.HasPrefix(n, p) })
}

// envGate is the bind rule for a change of variables from was to next of a service with a
// bind mount. also are commands that will run with them, beside the saved and the live ones.
// The refusal names the variable and never a value.
func envGate(ctx context.Context, q queryer, c actions.Call, service int64, was, next []envDocVar, also []string, person func(actions.Call) error) error {
	old := make(map[string]string, len(was))
	for _, v := range was {
		old[v.Name] = v.Value
	}
	var changed []string
	for _, v := range next {
		if o, ok := old[v.Name]; !ok || o != v.Value {
			changed = append(changed, v.Name)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	slices.Sort(changed)
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM service_volumes WHERE service_id = ? AND kind = 'bind' AND detached_at IS NULL`, service).Scan(&n); err != nil || n == 0 {
		return err
	}
	argv, err := commandArgs(ctx, q, service)
	if err != nil {
		return err
	}
	argv = append(argv, also...)
	for _, name := range changed {
		why := ""
		switch {
		case codeEnvName(name):
			why = "it can make the program run other code"
		case slices.ContainsFunc(argv, func(a string) bool { return strings.Contains(a, "$("+name+")") }):
			why = "a command of this service uses it as $(" + name + ")"
		default:
			continue
		}
		var de *actions.DeniedError
		if err := person(c); !errors.As(err, &de) {
			return err
		}
		reason := "this service has a bind mount, and " + why + ", so adding the variable " + name + " or changing its value needs an administrator's signed-in session with fresh two-factor confirmation: save it in the panel. API tokens cannot do it"
		if de.Code == "mfa_required" {
			reason = "fresh two-factor confirmation required: " + reason
		}
		return &actions.DeniedError{Reason: reason, Code: de.Code}
	}
	return nil
}

// commandArgs are the words of every command of the service: the saved start command, run
// options and health check, workers, deploy commands and scheduled jobs, and those of the
// live version (serverdock.toml can set them).
func commandArgs(ctx context.Context, q queryer, service int64) ([]string, error) {
	f, err := loadFrozen(ctx, q, service)
	if err != nil {
		return nil, err
	}
	var out []string
	add := func(command []string, before, after *DeployCommand, processes []Process, run *RunOptions) {
		out = append(out, command...)
		for _, c := range []*DeployCommand{before, after} {
			if c != nil {
				out = append(out, c.Command...)
			}
		}
		for _, p := range processes {
			out = append(out, p.Command...)
		}
		if run != nil {
			out = append(out, run.Entrypoint...)
			if run.Healthcheck != nil {
				out = append(out, run.Healthcheck.Command...)
			}
		}
	}
	add(f.command, f.before, f.after, f.processes, f.run)
	var live sql.NullString
	err = q.QueryRowContext(ctx, `SELECT d.snapshot_json FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, service).Scan(&live)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if live.Valid {
		s, err := liveFields(live.String)
		if err != nil {
			return nil, err
		}
		add(s.Command, s.Before, s.After, s.Processes, s.Run)
	}
	rows, err := q.QueryContext(ctx, `SELECT command_json FROM cron_jobs WHERE service_id = ?`, service)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		cmd, err := ParseCommandJSON(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, cmd...)
	}
	return out, rows.Err()
}

// liveFields reads the live version's snapshot for its commands and variables only. It is not
// judged: an older version's snapshot that today's rules refuse must not block a save.
func liveFields(raw string) (s Snapshot, err error) {
	return s, json.Unmarshal([]byte(raw), &s)
}

// rollbackEnvGate is envGate for a rollback, which runs the variables of the earlier version,
// those of its serverdock.toml with them: they are compared with what the live version runs.
func (d *svcDeps) rollbackEnvGate(ctx context.Context, q queryer, c actions.Call, service int64, snap Snapshot) error {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM service_volumes WHERE service_id = ? AND kind = 'bind' AND detached_at IS NULL`, service).Scan(&n); err != nil || n == 0 {
		return err
	}
	var live sql.NullString
	var cur sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT d.snapshot_json, s.env_version_id FROM services s LEFT JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, service).Scan(&live, &cur); err != nil {
		return err
	}
	runs := Snapshot{EnvVersionID: cur.Int64}
	if live.Valid {
		var err error
		if runs, err = liveFields(live.String); err != nil {
			return err
		}
	}
	was, err := d.effectiveEnv(ctx, q, service, runs)
	if err != nil {
		return err
	}
	next, err := d.effectiveEnv(ctx, q, service, snap)
	if err != nil {
		return err
	}
	var also []string
	also = append(also, snap.Command...)
	for _, p := range snap.Processes {
		also = append(also, p.Command...)
	}
	return envGate(ctx, q, c, service, was, next, also, d.bindPerson)
}

// effectiveEnv are the variables a version runs with: its env version, and those of its
// serverdock.toml that the version does not set.
func (d *svcDeps) effectiveEnv(ctx context.Context, q queryer, service int64, snap Snapshot) ([]envDocVar, error) {
	var vars []envDocVar
	if snap.EnvVersionID != 0 {
		_, doc, err := openEnvVersion(ctx, q, d.Box, service, snap.EnvVersionID)
		// A version that is gone runs nothing: everything then counts as added.
		if err != nil && !errors.Is(err, errEnvGone) {
			return nil, err
		}
		vars = doc.Vars
	}
	if snap.ConfigFileID == 0 {
		return vars, nil
	}
	file, err := readStored(ctx, q, d.Box, service, snap.ConfigFileID)
	if err != nil {
		return nil, err
	}
	for name, value := range file.Env {
		if !slices.ContainsFunc(vars, func(v envDocVar) bool { return v.Name == name }) {
			vars = append(vars, envDocVar{Name: name, Value: value})
		}
	}
	return vars, nil
}
