package deploy

// A variable can run code: the loader, a shell or a language runtime reads some names at the
// start, and a saved command can hold a variable's value. Beside a bind mount whoever chooses
// what runs can read the host's files (bindGate), so such a variable is added or given
// another value only by a signed-in person.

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
		"ERL_FLAGS", "ERL_AFLAGS", "ERL_ZFLAGS", "ELIXIR_ERL_OPTIONS", "OPENSSL_CONF",
	}
	// Lua reads LUA_INIT_5_4 and the like before LUA_INIT.
	codeEnvPrefixes = []string{"LD_", "CORECLR_", "LUA_INIT"}
	// npm reads its settings from the environment in any case.
	codeEnvAnyCase = []string{"NPM_CONFIG_NODE_OPTIONS", "NPM_CONFIG_SCRIPT_SHELL"}
)

func codeEnvName(n string) bool {
	return slices.Contains(codeEnvNames, n) || slices.ContainsFunc(codeEnvPrefixes, func(p string) bool { return strings.HasPrefix(n, p) }) ||
		slices.ContainsFunc(codeEnvAnyCase, func(a string) bool { return strings.EqualFold(n, a) })
}

// envGate is the bind rule for a change of variables from was to next of a service with a
// bind mount. The refusal names the variable and never a value.
func envGate(ctx context.Context, q queryer, c actions.Call, service int64, was, next []envDocVar, person func(actions.Call) error) error {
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
	var name, why string
	if i := slices.IndexFunc(changed, codeEnvName); i >= 0 {
		name, why = changed[i], "it can make the program run other code"
	} else {
		var err error
		if name, err = usedByACommand(ctx, q, service, changed); err != nil || name == "" {
			return err
		}
		why = "a command of this service, or of an earlier version that can come back, uses it as $(" + name + ")"
	}
	var de *actions.DeniedError
	if err := person(c); !errors.As(err, &de) {
		return err
	}
	reason := "this service has a bind mount, and " + why + ", so adding the variable " + name + " or changing its value needs an administrator's signed-in session: save it in the panel. API tokens cannot do it"
	if de.Code == "mfa_required" {
		reason = "a signed-in session is required: " + reason
	}
	return &actions.DeniedError{Reason: reason, Code: de.Code}
}

// usedByACommand is the first of names that a command of the service takes as $(NAME), or "".
// The commands are the saved ones (start command, run options with the health check, workers,
// deploy commands, scheduled jobs) and those of every version that can still run, since
// redeploy takes its commands to the variables of today: one that was live, or is queued or
// running. serverdock.toml can set them. It stops at the first name it finds.
//
// A job's or a version's command is only looked at, never judged: a job holds shell text the
// start command's rule refuses, and what cannot be decoded cannot run, so it names nothing
// and keeps nobody from saving.
func usedByACommand(ctx context.Context, q queryer, service int64, names []string) (string, error) {
	f, err := loadFrozen(ctx, q, service)
	if err != nil {
		return "", err
	}
	in := func(command []string, before, after *DeployCommand, processes []Process, run *RunOptions) string {
		words := slices.Clone(command)
		for _, c := range []*DeployCommand{before, after} {
			if c != nil {
				words = append(words, c.Command...)
			}
		}
		for _, p := range processes {
			words = append(words, p.Command...)
		}
		if run != nil {
			words = append(words, run.Entrypoint...)
			if run.Healthcheck != nil {
				words = append(words, run.Healthcheck.Command...)
			}
		}
		return firstUsed(words, names)
	}
	if n := in(f.command, f.before, f.after, f.processes, f.run); n != "" {
		return n, nil
	}
	// each calls use with every row of a one-column query until it names one.
	each := func(query string, use func(string) (string, error)) (string, error) {
		rows, err := q.QueryContext(ctx, query, service)
		if err != nil {
			return "", err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return "", err
			}
			if n, err := use(raw); n != "" || err != nil {
				return n, err
			}
		}
		return "", rows.Err()
	}
	n, err := each(`SELECT command_json FROM cron_jobs WHERE service_id = ?`, func(raw string) (string, error) {
		var cmd []string
		if json.Unmarshal([]byte(raw), &cmd) != nil {
			return "", nil
		}
		return firstUsed(cmd, names), nil
	})
	if n != "" || err != nil {
		return n, err
	}
	// Only a snapshot with a $( in it is read: most have none, however many there are.
	return each(`SELECT snapshot_json FROM deploys WHERE service_id = ? AND (committed_at IS NOT NULL OR status IN ('queued', 'running'))
		AND instr(snapshot_json, '$(') > 0`, func(raw string) (string, error) {
		s, err := liveFields(raw)
		if err != nil {
			return "", nil
		}
		return in(s.Command, s.Before, s.After, s.Processes, s.Run), nil
	})
}

func firstUsed(words, names []string) string {
	for _, n := range names {
		if slices.ContainsFunc(words, func(w string) bool { return strings.Contains(w, "$("+n+")") }) {
			return n
		}
	}
	return ""
}

// liveFields reads a version's snapshot for its commands and variables only. It is not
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
	if !live.Valid {
		ids, _, err := currentSharedIDs(ctx, q, service)
		if err != nil {
			return err
		}
		runs.SharedProjectID, runs.SharedEnvironmentID = ids.project, ids.environment
	}
	if live.Valid {
		// A live version that cannot be decoded holds nothing: all then counts as added.
		var err error
		if runs, err = liveFields(live.String); err != nil {
			runs = Snapshot{}
		}
	}
	was, err := d.effectiveEnv(ctx, q, service, runs, true)
	if err != nil {
		return err
	}
	next, err := d.effectiveEnv(ctx, q, service, snap, false)
	if err != nil {
		return err
	}
	// Compared as they are filled in, so that an old PATH behind a reference is seen. A side
	// that cannot be filled in is not compared: then only a signed-in administrator may.
	was, errWas := resolveShared(ctx, q, d.Box, was, false, runs.sharedIDs())
	next, errNext := resolveShared(ctx, q, d.Box, next, false, snap.sharedIDs())
	if errWas != nil || errNext != nil {
		return d.bindPerson(c)
	}
	return envGate(ctx, q, c, service, was, next, d.bindPerson)
}

// effectiveEnv are the variables a version runs with: its env version, and those of its
// serverdock.toml that the version does not set. With lenient, for what runs now, a part that
// cannot be read any more (a file or a version gone with the secrets) holds nothing, so that
// it does not keep anyone from going back to a version that can be read.
func (d *svcDeps) effectiveEnv(ctx context.Context, q queryer, service int64, snap Snapshot, lenient bool) ([]envDocVar, error) {
	unreadable := func(err error) bool {
		var ue *actions.UserError
		return lenient && errors.As(err, &ue)
	}
	var vars []envDocVar
	if snap.EnvVersionID != 0 {
		_, doc, err := openEnvVersion(ctx, q, d.Box, service, snap.EnvVersionID)
		// A version that is gone runs nothing: everything then counts as added.
		if err != nil && !errors.Is(err, errEnvGone) && !unreadable(err) {
			return nil, err
		}
		vars = doc.Vars
	}
	if snap.ConfigFileID == 0 {
		return vars, nil
	}
	file, err := readStored(ctx, q, d.Box, service, snap.ConfigFileID)
	if unreadable(err) {
		return vars, nil
	}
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
