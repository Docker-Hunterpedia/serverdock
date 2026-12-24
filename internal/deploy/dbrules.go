package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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

// CheckDatabaseEnv refuses the variables of a database that would serve it openly: a password
// missing or empty, or a switch of the image that turns passwords off. The text names
// variables only, never a value.
func CheckDatabaseEnv(engine string, env map[string]string) error {
	// With any value at all, so that no reading of "1" is left to the image.
	if _, set := env["CLICKHOUSE_SKIP_USER_SETUP"]; set && engine == "clickhouse" {
		return errors.New("CLICKHOUSE_SKIP_USER_SETUP would open the database without a password: remove it")
	}
	for _, name := range DatabasePasswords(engine) {
		if env[name] == "" {
			return fmt.Errorf("the database would have no password: %s must have a value", name)
		}
	}
	return nil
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
}

// databaseAnswers is true for an app, and for a database once it has answered on its
// container's network address: during a first start the images run a temporary server that
// answers only locally.
func (rn *run) databaseAnswers(ctx context.Context, lastErr *string) bool {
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
	res, err := rn.r.cfg.Ops.DBReady(cctx, agentops.DBReadyArgs{Container: rn.cid, Service: rn.svc.id, Engine: rn.gate.engine})
	rn.op(ctx, err)
	switch {
	case err != nil:
		*lastErr = rn.opText(err, "the database could not be asked")
	case !res.Ready:
		*lastErr = res.Detail
	default:
		rn.gate.answered = true
	}
	return rn.gate.answered
}
