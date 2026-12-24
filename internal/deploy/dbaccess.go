package deploy

// Database access from outside (plan 0043, D), the routes' part: a database port has a
// target only while the running start of its container has passed the refusal check.
// The check is kept in memory, so after a restart of ServerDock every port is closed
// until its database was checked again. All of it is under the route lock.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// ErrDatabaseNotRefused means that a database let in what it must refuse: its access is
// removed. Any other error of a check means that nothing could be told: the port stays
// closed and the database is checked again.
var ErrDatabaseNotRefused = errors.New("the database does not ask for its password")

// databaseCheckBound is the time of one check, the reading of its password included.
const databaseCheckBound = 40 * time.Second

// acceptsWrongPassword is why a database that services.database_open names is never open.
const acceptsWrongPassword = "this database accepts a wrong password over the network"

// DatabaseCheck makes the check of one running database from the variables its live
// version runs with. check is the engine's refusal checks.
func DatabaseCheck(db *store.Store, box *secretbox.Box, check func(ctx context.Context, engine, addr, user, dbName, password string) error) func(context.Context, int64, string) error {
	return func(ctx context.Context, service int64, addr string) error {
		creds, err := databaseCreds(ctx, db, box, service)
		if err != nil {
			return err
		}
		return check(ctx, creds.engine, addr, creds.user, creds.dbName, creds.password)
	}
}

type dbCreds struct {
	engine, user, dbName, password, passVar string
}

// String never shows the password.
func (c dbCreds) String() string { return "database " + c.engine }

// accessVars are the variables of each engine that can be opened from outside: the
// password, the user and the database.
var accessVars = map[string][3]string{
	"postgres":   {"POSTGRES_PASSWORD", "POSTGRES_USER", "POSTGRES_DB"},
	"redis":      {"REDIS_PASSWORD", "", ""},
	"mongodb":    {"MONGO_INITDB_ROOT_PASSWORD", "MONGO_INITDB_ROOT_USERNAME", ""},
	"clickhouse": {"CLICKHOUSE_PASSWORD", "CLICKHOUSE_USER", ""},
}

// databaseCreds reads the engine of a managed database and, from the live version's
// variables, what signs in to it.
func databaseCreds(ctx context.Context, db *store.Store, box *secretbox.Box, service int64) (dbCreds, error) {
	var c dbCreds
	var name sql.NullString
	if err := db.R.QueryRowContext(ctx, `SELECT engine, db_name FROM databases WHERE service_id = ?`, service).Scan(&c.engine, &name); err != nil {
		return c, err
	}
	vars, ok := accessVars[c.engine]
	if !ok {
		return c, fmt.Errorf("access from outside cannot be checked for %q", c.engine)
	}
	live, err := Live(ctx, db, box, service)
	if err != nil {
		return c, fmt.Errorf("the database's variables cannot be read: %v", err)
	}
	c.passVar, c.password, c.dbName = vars[0], live.Env[vars[0]], name.String
	if vars[1] != "" {
		c.user = live.Env[vars[1]]
	}
	if v := live.Env[vars[2]]; vars[2] != "" && v != "" {
		c.dbName = v
	}
	if c.engine == "clickhouse" {
		c.dbName = "app"
	}
	return c, nil
}

// A verdict is what is known of the running start of one database.
type verdict int

const (
	dbChecking verdict = iota
	dbOK               // it refused what it must: its port may have a target
	dbUnclear          // nothing could be told: closed, checked again
	dbRefused          // it let in what it must refuse: closed, then removed
)

type dbState struct {
	key     string // "<container>@<its start>"
	verdict verdict
	reason  string
	name    string // <project>/<service>
	port    int
	wait    time.Duration // before the next check of an unclear one
	timer   *time.Timer
}

// dbNeed is a database port that wants a check, or whose database is flagged open.
type dbNeed struct {
	service      int64
	name         string
	port         int
	key, addr    string
	acceptsWrong bool
}

// databasePorts is the routes' knowledge of database access.
type databasePorts struct {
	state map[int64]*dbState
	holds map[int64]int // data being restored: closed whatever was checked
	ctx   context.Context
	stop  context.CancelFunc
	wg    sync.WaitGroup
}

// dbTarget decides the target of a database port: only the checked start of its running
// container. need is set when the database wants a look.
func (r *Routes) dbTarget(f *agentops.PortForward, c Container, found, acceptsWrong bool, name string) (why string, need *dbNeed) {
	st := r.ports.db.state[f.Service]
	key := c.ID + "@" + c.StartedAt
	switch {
	case acceptsWrong:
		return acceptsWrongPassword, &dbNeed{service: f.Service, name: name, port: f.Port, acceptsWrong: true}
	case r.ports.db.holds[f.Service] > 0:
		return "its data is being restored", nil
	case !found:
		return "", nil
	case st == nil || st.key != key:
		return "the database is being checked before the port opens", &dbNeed{service: f.Service, name: name, port: f.Port, key: key}
	case st.verdict == dbChecking:
		return "the database is being checked before the port opens", nil
	case st.verdict == dbUnclear:
		return "closed: it could not be checked (" + st.reason + "); it is checked again", nil
	case st.verdict == dbRefused:
		return st.reason, nil
	}
	f.Container, f.StartedAt = c.ID, c.StartedAt
	return "", nil
}

// lookAtDatabases starts the checks that are wanted and removes the access to databases
// that let in what they must refuse, once their ports are confirmed closed. The route
// lock is held, and want has just been confirmed or is what the agent already has.
func (r *Routes) lookAtDatabases(needs []dbNeed) {
	for _, n := range needs {
		switch st := r.ports.db.state[n.service]; {
		case n.acceptsWrong:
			if st == nil || st.verdict != dbRefused {
				r.dropDBState(n.service)
				r.ports.db.state[n.service] = &dbState{verdict: dbRefused, reason: acceptsWrongPassword, name: n.name, port: n.port}
			}
		case st == nil || st.key != n.key:
			r.startCheck(n, 0)
		}
	}
	for service, st := range r.ports.db.state {
		open := func(f agentops.PortForward) bool { return f.Service == service && f.Target != "" }
		// First closed, then removed: with no answer from the agent nothing is removed yet.
		if st.verdict == dbRefused && !r.ports.unknown && !slices.ContainsFunc(r.ports.sent, open) {
			r.removeAccess(service, st)
		}
	}
	r.noteDBProblems()
}

func (r *Routes) dropDBState(service int64) {
	if st := r.ports.db.state[service]; st != nil && st.timer != nil {
		st.timer.Stop()
	}
	delete(r.ports.db.state, service)
}

func (r *Routes) startCheck(n dbNeed, wait time.Duration) {
	if r.ports.stopped {
		return
	}
	r.dropDBState(n.service)
	st := &dbState{key: n.key, name: n.name, port: n.port, wait: wait, verdict: dbChecking}
	r.ports.db.state[n.service] = st
	check, ctx := r.DatabaseCheck, r.ports.db.ctx
	addr := n.addr
	r.ports.db.wg.Add(1)
	go func() {
		defer r.ports.db.wg.Done()
		cctx, cancel := context.WithTimeout(ctx, databaseCheckBound)
		defer cancel()
		err := errors.New("no check is available here")
		if check != nil {
			err = check(cctx, n.service, addr)
		}
		if r.acquire(ctx) != nil {
			return
		}
		defer r.release()
		if r.ports.db.state[n.service] != st || r.ports.stopped {
			return // another start of the container, or a restore: this answer is old
		}
		r.judge(n.service, st, err)
		if err := r.syncForwards(cctx, false); err != nil {
			r.log.Warn("the public ports could not be applied after a database check", "err", err.Error())
		}
	}()
}

// judge records the answer of a check; an unclear one is tried again, later each time.
func (r *Routes) judge(service int64, st *dbState, err error) {
	switch {
	case err == nil:
		st.verdict, st.reason = dbOK, ""
	case errors.Is(err, ErrDatabaseNotRefused):
		st.verdict, st.reason = dbRefused, err.Error()
	default:
		st.verdict, st.reason = dbUnclear, truncate(err.Error(), 200)
		st.wait = min(max(2*st.wait, r.ports.first), portRetryMost)
		st.timer = time.AfterFunc(st.wait, func() {
			if r.acquire(r.ports.db.ctx) != nil {
				return
			}
			defer r.release()
			if r.ports.db.state[service] != st || r.ports.stopped {
				return
			}
			st.key, st.timer = "", nil // due: the next send starts a check
			ctx, cancel := context.WithTimeout(r.ports.db.ctx, r.ports.bound)
			defer cancel()
			if err := r.syncForwards(ctx, false); err != nil {
				r.log.Warn("a database could not be checked again", "err", err.Error())
			}
		})
	}
	r.noteDBProblems()
}

// noteDBProblems publishes the databases that are closed because they could not be
// checked, for Needs attention.
func (r *Routes) noteDBProblems() {
	var out []PortProblem
	for service, st := range r.ports.db.state {
		if st.reason != "" && st.verdict == dbUnclear {
			out = append(out, PortProblem{Proto: "tcp", Port: st.port, Service: service, App: st.name, Database: true, Unchecked: true, Reason: st.reason})
		}
	}
	slices.SortFunc(out, func(a, b PortProblem) int { return a.Port - b.Port })
	r.ports.mu.Lock()
	defer r.ports.mu.Unlock()
	r.ports.dbProblems = out
}

// DatabaseAccessClosedKey is the alert of access that ServerDock removed.
func DatabaseAccessClosedKey(service int64) string {
	return fmt.Sprintf("%s:%d", alerts.KindDatabaseAccessClosed, service)
}

// removeAccess deletes the access to a database whose port is closed, and reports it. The
// alert is recorded in the same transaction, so a stop between the two cannot lose it.
func (r *Routes) removeAccess(service int64, st *dbState) {
	a := alerts.Alert{Key: DatabaseAccessClosedKey(service), Kind: alerts.KindDatabaseAccessClosed, Service: service, ServiceRef: st.name,
		Title:  fmt.Sprintf("Access to %s from outside was closed", st.name),
		Detail: fmt.Sprintf("%s. Open it again on the database page once it is fixed.", upperFirst(st.reason))}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	removed := false
	err := r.db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM port_forwards WHERE service_id = ? AND mode <> 'plain'`, service)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if removed = n > 0; err != nil || !removed {
			return err
		}
		return alerts.Record(ctx, tx, a, time.Now())
	})
	if err != nil {
		r.log.Error("access to a database could not be removed; its port stays closed", "service", service, "err", err.Error())
		return
	}
	r.dropDBState(service)
	if removed && r.PortAlerts != nil {
		r.PortAlerts.Raise(a)
	}
}

func upperFirst(s string) string {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return s
	}
	return string(s[0]-'a'+'A') + s[1:]
}

// DatabasesChanged has the ports looked at again: a database was flagged open.
func (r *Routes) DatabasesChanged(ctx context.Context) {
	if err := r.SyncPorts(ctx, false); err != nil && !errors.Is(err, errNoPorts) {
		r.log.Warn("the public ports could not be applied", "err", err.Error())
	}
}

// HoldDatabase closes the port of a database while its data is replaced in the running
// container, and has it checked again after release. It fails when the port cannot be
// confirmed closed.
func (r *Routes) HoldDatabase(ctx context.Context, service int64) (release func(), err error) {
	release = func() {}
	if r.ports.agent == nil {
		return release, nil
	}
	if err := r.acquire(ctx); err != nil {
		return release, err
	}
	defer r.release()
	r.ports.db.holds[service]++
	r.dropDBState(service)
	var once sync.Once
	release = func() {
		once.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), portApplyBound)
			defer cancel()
			if r.acquire(ctx) != nil {
				return
			}
			defer r.release()
			r.ports.db.holds[service]--
			r.dropDBState(service)
			if err := r.syncForwards(ctx, false); err != nil && !errors.Is(err, ErrRoutesNotReady) {
				r.log.Warn("the public ports could not be applied after a restore", "err", err.Error())
			}
		})
	}
	// Not ready means that nothing was sent yet: the port is closed already.
	if err := r.syncForwards(ctx, false); err != nil && !(errors.Is(err, ErrRoutesNotReady) && len(r.ports.sent) == 0 && !r.ports.unknown) {
		r.ports.db.holds[service]--
		return func() {}, fmt.Errorf("the database's port could not be closed first: %w", err)
	}
	return release, nil
}
