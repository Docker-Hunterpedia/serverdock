package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// What a deploy records of the service's configuration (plan 0005 step 7): the
// env version, the mounts, the limits and no-new-privileges are read when the
// deploy is QUEUED and frozen in its snapshot. The runner reads nothing else, so a
// later set_volumes, set_resources or env_set never changes a queued deploy.

// EnvLostMessage is why a deploy of a service whose variables were lost with the
// master key is refused (admin reset --forget-app-secrets).
const EnvLostMessage = "Its environment variables were lost with the master key; save them again before deploying"

// frozen is the configuration of a service at one moment.
type frozen struct {
	envID     int64 // services.env_version_id; 0 = none
	envNumber int
	shared    sharedIDs
	lost      bool
	mounts    []SnapMount
	memoryMB  int
	cpusMilli int
	nnp       bool
	command   []string // services.command_json (plan 0008); nil = the image's own
	// before and after are the commands around a deploy (plan 0037).
	before, after *DeployCommand
	// The config files (plan 0038): services.file_version_id, 0 = none.
	fileID     int64
	fileNumber int
	filesLost  bool
	// Plan 0043: replicas is at least 1.
	replicas  int
	processes []Process
	static    *StaticSpec
	run       *RunOptions // services.run_json (plan 0044); nil = none
	// The source's serverdock.toml switch (plan 0044): git says the service has a Git
	// source; configPath is nil when that source does not read the file. They are not
	// recorded in a snapshot, but a change between read and enqueue refuses it.
	git          bool
	configPath   *string
	staticFolder bool   // a static site built from a folder of the repository
	preload      string // a database's: the libraries its live deploy was started with for slow queries (plan 0064)
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// loadFrozen reads the configuration of one service.
func loadFrozen(ctx context.Context, q queryer, service int64) (frozen, error) {
	var f frozen
	var env, mem, cpus, number, file, fileNumber sql.NullInt64
	var lost, nnp, filesLost int
	var isDatabase bool
	var names sql.NullString
	var cmd, before, after, processes, static, run, config sql.NullString
	err := q.QueryRowContext(ctx, `SELECT s.env_version_id, v.version, s.env_lost, s.memory_mb, s.cpus_milli, s.no_new_privileges, s.command_json, s.before_deploy_json, s.after_deploy_json,
		s.file_version_id, fv.version, s.files_lost, s.replicas, s.processes_json, s.static_json, s.run_json, v.names_json,
		g.service_id IS NOT NULL, g.config_path, ifnull(g.static_folder, 0),
		EXISTS (SELECT 1 FROM databases db WHERE db.service_id = s.id)
		FROM services s LEFT JOIN service_env_versions v ON v.id = s.env_version_id AND v.service_id = s.id
		LEFT JOIN service_file_versions fv ON fv.id = s.file_version_id AND fv.service_id = s.id
		LEFT JOIN git_sources g ON g.service_id = s.id WHERE s.id = ?`, service).
		Scan(&env, &number, &lost, &mem, &cpus, &nnp, &cmd, &before, &after, &file, &fileNumber, &filesLost, &f.replicas, &processes, &static, &run, &names, &f.git, &config, &f.staticFolder, &isDatabase)
	if errors.Is(err, sql.ErrNoRows) {
		return f, actions.NotFound("the service no longer exists")
	}
	if err != nil {
		return f, err
	}
	if config.Valid {
		f.configPath = &config.String
	}
	// Only an app that refers to a shared variable freezes the versions: for the others a
	// change of one is no change (plan 0051).
	if names.Valid && strings.Contains(names.String, `"ref":true`) {
		if f.shared, _, err = currentSharedIDs(ctx, q, service); err != nil {
			return f, err
		}
	}
	f.envID, f.envNumber, f.lost = env.Int64, int(number.Int64), lost == 1
	f.memoryMB, f.cpusMilli, f.nnp = int(mem.Int64), int(cpus.Int64), nnp == 1
	f.fileID, f.fileNumber, f.filesLost = file.Int64, int(fileNumber.Int64), filesLost == 1
	if cmd.Valid {
		if f.command, err = ParseCommandJSON(cmd.String); err != nil {
			return f, err
		}
	}
	if f.before, err = parseDeployCommand(before); err != nil {
		return f, err
	}
	if f.after, err = parseDeployCommand(after); err != nil {
		return f, err
	}
	if processes.Valid {
		if err := json.Unmarshal([]byte(processes.String), &f.processes); err != nil {
			return f, errors.New("the stored processes cannot be read")
		}
	}
	if static.Valid {
		if err := agent.DecodeArgs(json.RawMessage(static.String), &f.static); err != nil {
			return f, errors.New("the stored static setting cannot be read")
		}
	}
	if f.run, err = parseRunOptions(run); err != nil {
		return f, err
	}
	if isDatabase {
		if f.preload, err = LivePreload(ctx, q, service); err != nil {
			return f, err
		}
	}
	f.preload = PreloadFor(ctx, service, f.preload)
	f.mounts, err = loadMounts(ctx, q, service)
	return f, err
}

// argv is the command a deploy of this configuration runs. While a PostgreSQL database
// records slow queries (plan 0064 A6), the libraries its start loads are named after its own
// command; track_utility = off keeps statements such as ALTER ROLE out of the record.
func (f frozen) argv() []string {
	argv := append([]string(nil), f.command...)
	if f.preload != "" {
		if len(argv) == 0 {
			argv = []string{"postgres"}
		}
		argv = append(argv, "-c", "shared_preload_libraries="+f.preload, "-c", "pg_stat_statements.track_utility=off")
	}
	if len(argv) == 0 {
		return nil
	}
	return argv
}

// loadMounts reads a service's mounts (the non-detached rows). The cursor is closed
// before it returns, so the caller holds one reader connection at a time.
func loadMounts(ctx context.Context, q queryer, service int64) ([]SnapMount, error) {
	rows, err := q.QueryContext(ctx, `SELECT kind, name, host_path, target, read_only, part FROM service_volumes WHERE service_id = ? AND detached_at IS NULL ORDER BY id`, service)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SnapMount
	for rows.Next() {
		m, err := scanMount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// loadAllMounts reads the mounts of every service in ONE query, grouped by service.
func loadAllMounts(ctx context.Context, q queryer) (map[int64][]SnapMount, error) {
	rows, err := q.QueryContext(ctx, `SELECT kind, name, host_path, target, read_only, part, service_id FROM service_volumes WHERE detached_at IS NULL ORDER BY service_id, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]SnapMount{}
	for rows.Next() {
		var m SnapMount
		var name, path sql.NullString
		var ro int
		var svc int64
		if err := rows.Scan(&m.Kind, &name, &path, &m.Target, &ro, &m.Part, &svc); err != nil {
			return nil, err
		}
		m.Source, m.ReadOnly = name.String, ro == 1
		if m.Kind == policy.MountBind {
			m.Source = path.String
		}
		out[svc] = append(out[svc], m)
	}
	return out, rows.Err()
}

func scanMount(rows *sql.Rows) (SnapMount, error) {
	var m SnapMount
	var name, path sql.NullString
	var ro int
	if err := rows.Scan(&m.Kind, &name, &path, &m.Target, &ro, &m.Part); err != nil {
		return m, err
	}
	m.Source, m.ReadOnly = name.String, ro == 1
	if m.Kind == policy.MountBind {
		m.Source = path.String
	}
	return m, nil
}

// refuseLost is the refusal of a service whose variables or config files were lost, or
// whose processes, mounts and static setting do not agree.
func (f frozen) refuseLost() error {
	if f.lost {
		return actions.Conflict("%s", EnvLostMessage)
	}
	if f.filesLost {
		return actions.Conflict("%s", FilesLostMessage)
	}
	if err := checkShape(f.replicas, f.processes, f.static, f.mounts, f.command); err != nil {
		return actions.Conflict("%v", err)
	}
	return nil
}

// comparable is f as checkFrozen compares it with was. The switch of serverdock.toml is a
// Git source's: a source that came or went is another change of what runs, refused with its
// own reason by the rules of that.
func (f frozen) comparable(was frozen) frozen {
	if f.git != was.git {
		f.git, f.configPath = was.git, was.configPath
	}
	return f
}

// equal reports whether two readings are the same configuration. withEnv leaves the
// env version, the config files and the commands around a deploy out when false (a rollback
// takes its variables and files from its target and runs no command).
func (f frozen) equal(g frozen, withEnv bool) bool {
	if f.lost != g.lost || f.filesLost != g.filesLost || f.memoryMB != g.memoryMB || f.cpusMilli != g.cpusMilli || f.nnp != g.nnp || len(f.mounts) != len(g.mounts) || !slices.Equal(f.command, g.command) ||
		f.staticFolder != g.staticFolder || f.git != g.git || (f.configPath == nil) != (g.configPath == nil) || f.configPath != nil && *f.configPath != *g.configPath ||
		f.replicas != g.replicas || f.preload != g.preload || !f.run.equal(g.run) || !f.static.equal(g.static) || !slices.EqualFunc(f.processes, g.processes, Process.equal) {
		return false
	}
	if withEnv && (f.envID != g.envID || f.shared != g.shared || f.fileID != g.fileID || !f.before.equal(g.before) || !f.after.equal(g.after)) {
		return false
	}
	for i := range f.mounts {
		if f.mounts[i] != g.mounts[i] {
			return false
		}
	}
	return true
}

// changedMessage is what a request is told when the configuration changed between
// the moment it was read and the moment the deploy was queued.
const changedMessage = "the service's variables, files, storage or limits were changed while this deploy was being queued; try again"

// effectiveStrategy is the strategy a deploy runs with: a writable mount forces
// stop-first (two containers must never write to one volume). forced says the
// service's own setting was blue-green.
func effectiveStrategy(setting string, mounts []SnapMount) (strategy string, forced bool) {
	for _, m := range mounts {
		if !m.ReadOnly {
			return jobs.StrategyStopFirst, setting != jobs.StrategyStopFirst
		}
	}
	return setting, false
}

// strategySetting is the service's own strategy setting a snapshot was made from.
func strategySetting(s Snapshot) string {
	if s.StrategyForced {
		return jobs.StrategyBlueGreen
	}
	return s.Strategy
}

// apply records the configuration in s: the env version and the config files (unless
// keepEnv, which a rollback uses for its target's), the mounts, the limits, and the effective
// strategy computed from the strategy setting and the recorded mounts. The
// timeout the queue derives from s.Settings follows the effective strategy.
func (f frozen) apply(s *Snapshot, setting string, keepEnv bool) {
	if !keepEnv {
		s.EnvVersion, s.EnvVersionID = f.envNumber, f.envID
		s.SharedProjectID, s.SharedEnvironmentID = f.shared.project, f.shared.environment
		s.FileVersion, s.FileVersionID = f.fileNumber, f.fileID
		s.Before, s.After = f.before, f.after
	} else {
		s.Before, s.After = nil, nil
	}
	s.Mounts = append([]SnapMount(nil), f.mounts...)
	s.MemoryMB, s.CPUsMilli, s.NoNewPrivileges = f.memoryMB, f.cpusMilli, f.nnp
	s.Replicas = 0
	if f.replicas > 1 {
		s.Replicas = f.replicas
	}
	s.Processes, s.Static = slices.Clone(f.processes), f.static
	s.Run = f.run
	s.Command = f.argv()
	s.Strategy, s.StrategyForced = effectiveStrategy(setting, s.Mounts)
}

// ParseCommandJSON decodes services.command_json and checks it (plan 0008).
func ParseCommandJSON(s string) ([]string, error) {
	var cmd []string
	if err := json.Unmarshal([]byte(s), &cmd); err != nil {
		return nil, errors.New("the stored command is not a list of strings")
	}
	if err := policy.ValidateCommand(cmd); err != nil {
		return nil, err
	}
	return cmd, nil
}
