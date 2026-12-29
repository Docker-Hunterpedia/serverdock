package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// What plan 0042 asks of every way a database's variables or image change or are deployed, and
// of its health gate. Package databases imports this one, so the rules are here.

// databaseHealthTimeoutS is the health limit of every database, the ones made before it too:
// a slow first start that is removed in the middle leaves a half-made directory.
const databaseHealthTimeoutS = 600

// databaseVars are, by engine, the variables the image's entrypoint reads (those with the
// engine's prefix) and may have on a managed database. Everything else with the prefix is
// refused: the others turn the password off or replace it (*_FILE, POSTGRES_HOST_AUTH_METHOD,
// CLICKHOUSE_SKIP_USER_SETUP, MYSQL_ALLOW_EMPTY_PASSWORD), give the initialisation arguments
// of its own (POSTGRES_INITDB_ARGS), put the password on a command line (CLICKHOUSE_DB) or
// let the user make others (CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT). Redis's image reads none.
var databaseVars = map[string]struct {
	prefix  string
	allowed []string
}{
	"postgres":   {"POSTGRES_", []string{"POSTGRES_PASSWORD", "POSTGRES_USER", "POSTGRES_DB", "POSTGRES_HOST_AUTH_METHOD"}},
	"mysql":      {"MYSQL_", []string{"MYSQL_ROOT_PASSWORD", "MYSQL_PASSWORD", "MYSQL_USER", "MYSQL_DATABASE"}},
	"mongodb":    {"MONGO_", []string{"MONGO_INITDB_ROOT_USERNAME", "MONGO_INITDB_ROOT_PASSWORD", "MONGO_INITDB_DATABASE"}},
	"clickhouse": {"CLICKHOUSE_", []string{"CLICKHOUSE_USER", "CLICKHOUSE_PASSWORD"}},
}

// CheckDatabaseEnv refuses the variables of a database that would serve it openly: a password
// missing or empty, or a variable of the image that is not one of databaseVars. The text
// names variables only, never a value.
func CheckDatabaseEnv(engine string, env map[string]string) error {
	rule := databaseVars[engine]
	for _, name := range slices.Sorted(maps.Keys(env)) {
		if rule.prefix != "" && strings.HasPrefix(name, rule.prefix) && !slices.Contains(rule.allowed, name) {
			return fmt.Errorf("%s is not allowed on a managed database, as it can open it or replace its password: remove it (allowed: %s)", name, strings.Join(rule.allowed, ", "))
		}
	}
	if err := CheckPGData(engine, env); err != nil {
		return err
	}
	if m, set := env["POSTGRES_HOST_AUTH_METHOD"]; set && engine == "postgres" && m != "scram-sha-256" && m != "md5" {
		return errors.New("POSTGRES_HOST_AUTH_METHOD may only be scram-sha-256 or md5: remove it")
	}
	// The name goes into the server's user file, and backups sign in with it.
	if u, set := env["CLICKHOUSE_USER"]; set && engine == "clickhouse" && u != "app" {
		return errors.New("CLICKHOUSE_USER of a managed database is app")
	}
	for _, name := range DatabasePasswords(engine) {
		if env[name] == "" {
			return fmt.Errorf("the database would have no password: %s must have a value", name)
		}
	}
	return nil
}

// CheckPGData refuses PGDATA on a managed Postgres (plan 0042, D): the helpers that copy,
// convert and set passwords look where the image puts the data, so an upgrade would compare one
// folder and start the database on another, which would be empty.
func CheckPGData(engine string, env map[string]string) error {
	if _, set := env["PGDATA"]; set && engine == "postgres" {
		return errors.New("PGDATA is not allowed on a managed Postgres: ServerDock does not look there. If the database was made with it, its data is in that folder and removing the variable starts an empty database: dump the data first")
	}
	return nil
}

// RedisCommand is the command of a managed Redis (the template of package databases): the one
// command that may be set on it, to repair one that lost its password.
var RedisCommand = []string{"redis-server", "--requirepass", "$(REDIS_PASSWORD)", "--appendonly", "no"}

// redisAsksForPassword is whether a Redis command still has the password part: without it the
// server is open, whatever the variables say.
func redisAsksForPassword(command []string) bool {
	i := slices.Index(command, "--requirepass")
	return i >= 0 && i+1 < len(command) && command[i+1] == "$(REDIS_PASSWORD)" &&
		!slices.Contains(command[i+2:], "--requirepass")
}

// CheckDatabaseImage refuses a MongoDB 8 older than 8.0.37: those crash on some kernels after
// they have started, and can damage their data.
func CheckDatabaseImage(engine, image string) error {
	if engine != "mongodb" {
		return nil
	}
	tag, found := strings.CutPrefix(strings.TrimPrefix(strings.TrimPrefix(image, "docker.io/"), "library/"), "mongo:")
	if !found {
		return nil
	}
	tag, _, _ = strings.Cut(tag, "@")
	tag, _, _ = strings.Cut(tag, "-")
	p := strings.Split(tag, ".")
	if len(p) == 3 && p[0] == "8" && p[1] == "0" {
		if n, err := strconv.Atoi(p[2]); err == nil && n < 37 {
			return errors.New("MongoDB 8 must be 8.0.37 or later: older releases can damage their data on some kernels")
		}
	}
	return nil
}

// databaseEngine is the engine of a service that is a database, else "".
func databaseEngine(ctx context.Context, q rowReader, service int64) (string, error) {
	var engine string
	err := q.QueryRowContext(ctx, `SELECT engine FROM databases WHERE service_id = ?`, service).Scan(&engine)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return engine, err
}

func docEnv(vars []envDocVar) map[string]string {
	m := make(map[string]string, len(vars))
	for _, v := range vars {
		m[v.Name] = v.Value
	}
	return m
}

// checkDatabaseVars judges variables about to be saved for a service.
func checkDatabaseVars(ctx context.Context, q rowReader, service int64, vars []envDocVar) error {
	engine, err := databaseEngine(ctx, q, service)
	if err != nil || engine == "" {
		return err
	}
	// Backups, the explorer, poolers and upgrades read a database's variables as saved.
	if hasRefs(vars) {
		return actions.Conflict("a managed database cannot use shared variables: give the value itself")
	}
	if err := CheckDatabaseEnv(engine, docEnv(vars)); err != nil {
		return actions.Conflict("%v", err)
	}
	return nil
}

// checkDatabaseRef judges an image about to be saved for a service.
func checkDatabaseRef(ctx context.Context, q rowReader, service int64, image string) error {
	engine, err := databaseEngine(ctx, q, service)
	if err != nil || engine == "" {
		return err
	}
	if err := CheckDatabaseImage(engine, image); err != nil {
		return actions.Conflict("%v", err)
	}
	return nil
}

// checkDatabaseDeploy judges what a deploy of a database would run: the snapshot's image and
// its variables.
func checkDatabaseDeploy(ctx context.Context, q rowQuerier, box *secretbox.Box, service int64, snap Snapshot) error {
	engine, err := databaseEngine(ctx, q, service)
	if err != nil || engine == "" {
		return err
	}
	if err := CheckDatabaseImage(engine, snap.ImageRef); err != nil {
		return actions.Conflict("%v", err)
	}
	// An entrypoint can ignore the command and the variables that are judged here.
	if snap.Run != nil && len(snap.Run.Entrypoint) > 0 {
		return actions.Conflict("this database has its own entrypoint in the run options, which could start it without a password, so it is not deployed: the running version stays")
	}
	if engine == "redis" && !redisAsksForPassword(snap.Command) {
		return actions.Conflict("the command of this database no longer asks for a password, so it is not deployed: the running version stays. The command must hold --requirepass $(REDIS_PASSWORD)")
	}
	var vars []envDocVar
	if snap.EnvVersionID != 0 {
		_, doc, err := openEnvVersion(ctx, q, box, service, snap.EnvVersionID)
		if err != nil {
			// A missing or unreadable version has its own refusal, with its own words.
			return nil
		}
		vars = doc.Vars
	}
	if err := CheckDatabaseEnv(engine, docEnv(vars)); err != nil {
		return actions.Conflict("%v", err)
	}
	return nil
}

// checkDatabaseRun is checkDatabaseDeploy when the deploy runs: it covers the deploys that are
// queued by other ways than the service actions.
func (rn *run) checkDatabaseRun(ctx context.Context) *failure {
	err := checkDatabaseDeploy(ctx, rn.r.cfg.DB.R, rn.r.cfg.Box, rn.svc.id, rn.snap)
	var ue *actions.UserError
	switch {
	case errors.As(err, &ue):
		return &failure{code: CodePolicy, msg: ue.Msg}
	case err != nil:
		return rn.dbFailure(ctx, err)
	}
	return nil
}

// dbGate is what the health gate remembers about the service's database.
type dbGate struct {
	read     bool
	engine   string
	answered bool
	refused  bool // the database will not take its password
}

// databaseAnswers is true for an app, and for a database once it has answered on its
// container's network address: during a first start the images run a temporary server that
// answers only locally.
func (rn *run) databaseAnswers(ctx context.Context, cid string, lastErr *string) bool {
	if !rn.gate.read {
		// db_ready is an op of this server's agent only: a database on an enrolled server,
		// made before that was refused, keeps the gate it had.
		var engine string
		err := rn.r.cfg.DB.R.QueryRowContext(ctx, `SELECT d.engine FROM databases d JOIN services s ON s.id = d.service_id
			JOIN projects p ON p.id = s.project_id WHERE d.service_id = ? AND p.server_name IS NULL`, rn.svc.id).Scan(&engine)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			*lastErr = "the database's record could not be read"
			return false
		}
		rn.gate = dbGate{read: true, engine: engine}
	}
	if rn.gate.engine == "" || rn.gate.answered {
		return true
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := rn.r.cfg.Ops.DBReady(cctx, agentops.DBReadyArgs{Container: cid, Service: rn.svc.id, Engine: rn.gate.engine})
	rn.op(ctx, err)
	switch {
	case err != nil:
		*lastErr = rn.opText(err, "the database could not be asked")
	case !res.Ready:
		*lastErr, rn.gate.refused = res.Detail, res.Refused
	default:
		rn.gate.answered = true
	}
	return rn.gate.answered
}

// DatabaseImageVars are the variables the image of engine reads, its passwords included: what
// a preview's database starts from (plan 0045).
func DatabaseImageVars(engine string) []string {
	return append(slices.Clone(databaseVars[engine].allowed), DatabasePasswords(engine)...)
}
