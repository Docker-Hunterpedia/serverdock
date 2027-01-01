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
	"net"
	"slices"
	"strconv"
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
var databaseCheckBound = 40 * time.Second // tests shorten it

// acceptsWrongPassword is why a database that services.database_open names is never open.
const acceptsWrongPassword = "this database accepts a wrong password over the network"

// DatabaseCheck makes the check of one running database from the variables its live
// version runs with. check is the engine's refusal checks.
func DatabaseCheck(db *store.Store, box *secretbox.Box, authority func(context.Context, int64, string) (string, error),
	check func(ctx context.Context, engine, addr, user, dbName, password, rootPassword, authority string) error) func(context.Context, int64, string) error {
	return func(ctx context.Context, service int64, addr string) error {
		creds, err := databaseCreds(ctx, db, box, service)
		if err != nil {
			return err
		}
		// Also after opening: a later change must not leave a short one reachable.
		if v := creds.shortPassword(); v != "" {
			return fmt.Errorf("the password in %s is shorter than %d characters: set a longer one and deploy", v, minDatabasePassword)
		}
		var ca string
		if creds.engine == "mysql" {
			if ca, err = authority(ctx, service, addr); err != nil {
				return fmt.Errorf("its certificate authority cannot be read: %w", err)
			}
		}
		return check(ctx, creds.engine, addr, creds.user, creds.dbName, creds.password, creds.rootPassword, ca)
	}
}

// DatabaseAuthority is the certificate authority of the MySQL database that runs at addr,
// read from its container.
func (r *Routes) DatabaseAuthority(ctx context.Context, service int64, addr string) (string, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	ca, ok := r.ports.agent.(interface {
		DBCaRead(context.Context, string) (string, error)
	})
	if !ok {
		return "", errors.New("public ports are not available here")
	}
	for _, c := range r.state.snapshot() {
		if c.Service == service && c.IP == host && c.State == StateRunning {
			return ca.DBCaRead(ctx, c.ID)
		}
	}
	return "", errors.New("the database has no running container")
}

type dbCreds struct {
	engine, user, dbName, password, passVar string
	rootPassword, rootVar                   string // mysql only
}

// shortPassword names the variable of a password too short for a database that faces the
// internet, "" when none is.
func (c dbCreds) shortPassword() string {
	switch {
	case len(c.password) < minDatabasePassword:
		return c.passVar
	case c.rootVar != "" && len(c.rootPassword) < minDatabasePassword:
		return c.rootVar
	}
	return ""
}

// String never shows the password.
func (c dbCreds) String() string { return "database " + c.engine }

// accessVars are the variables of each engine that can be opened from outside: the
// password, the user and the database.
var accessVars = map[string][3]string{
	"postgres":   {"POSTGRES_PASSWORD", "POSTGRES_USER", "POSTGRES_DB"},
	"redis":      {"REDIS_PASSWORD", "", ""},
	"mysql":      {"MYSQL_PASSWORD", "MYSQL_USER", "MYSQL_DATABASE"},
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
	if c.engine == "mysql" {
		c.rootVar, c.rootPassword = "MYSQL_ROOT_PASSWORD", live.Env["MYSQL_ROOT_PASSWORD"]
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
	due     bool // the wait is over: the next send checks again
	failed  int  // unclear answers in a row for this start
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
	case st.due:
		return "closed: it could not be checked (" + st.reason + "); it is checked again", &dbNeed{service: f.Service, name: name, port: f.Port, key: key}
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
// lock is held, and list has just been confirmed or is what the agent already has; what
// is known of a database that list no longer names is forgotten.
func (r *Routes) lookAtDatabases(list []agentops.PortForward, needs []dbNeed) {
	for service := range r.ports.db.state {
		if !slices.ContainsFunc(list, func(f agentops.PortForward) bool { return f.Service == service && f.Mode != "" }) {
			r.dropDBState(service)
		}
	}
	for _, n := range needs {
		switch st := r.ports.db.state[n.service]; {
		case n.acceptsWrong:
			if st == nil || st.verdict != dbRefused {
				r.dropDBState(n.service)
				r.ports.db.state[n.service] = &dbState{verdict: dbRefused, reason: acceptsWrongPassword, name: n.name, port: n.port}
			}
		case st == nil || st.key != n.key || st.due:
			r.startCheck(n)
		}
	}
	for service, st := range r.ports.db.state {
		open := func(f agentops.PortForward) bool { return f.Service == service && f.Target != "" }
		// First closed, then removed: with no answer from the agent nothing is removed yet.
		if st.verdict == dbRefused && !r.ports.unknown && !slices.ContainsFunc(r.ports.sent, open) {
			r.removeAccess(service, st)
		}
	}
	r.clearClosing()
	r.noteDBProblems()
}

// clearClosing forgets the marks of removed access whose port the server no longer holds.
func (r *Routes) clearClosing() {
	if r.ports.unknown {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rows, err := r.db.R.QueryContext(ctx, `SELECT key, CAST(value AS INTEGER) FROM meta WHERE key LIKE ?`, closingPrefix+"%")
	if err != nil {
		return
	}
	var gone []string
	for rows.Next() {
		var key string
		var port int
		if rows.Scan(&key, &port) != nil {
			break
		}
		if !slices.ContainsFunc(r.ports.sent, func(f agentops.PortForward) bool {
			return f.Mode != "" && f.Target != "" && f.Port == port && closingKey(f.Service) == key
		}) {
			gone = append(gone, key)
		}
	}
	// A mark that stays only refuses more; the next send tries again.
	_ = rows.Close()
	for _, key := range gone {
		if err := r.db.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, key)
			return err
		}); err != nil {
			r.log.Warn("a closed database port is still noted as closing", "err", err.Error())
		}
	}
}

func (r *Routes) dropDBState(service int64) {
	if st := r.ports.db.state[service]; st != nil && st.timer != nil {
		st.timer.Stop()
	}
	delete(r.ports.db.state, service)
}

func (r *Routes) startCheck(n dbNeed) {
	if r.ports.stopped {
		return
	}
	st := &dbState{key: n.key, name: n.name, port: n.port, verdict: dbChecking}
	// Checked again for the same start: it goes on waiting longer each time.
	if was := r.ports.db.state[n.service]; was != nil && was.key == n.key {
		st.wait, st.failed, st.reason = was.wait, was.failed, was.reason
	}
	r.dropDBState(n.service)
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
		// Its own bound, from here: the check may have used its own, and the lock was
		// waited for.
		sctx, done := context.WithTimeout(ctx, r.ports.bound)
		defer done()
		if err := r.syncForwards(sctx, false); err != nil {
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
		st.failed++
		st.wait = min(max(2*st.wait, r.ports.first), portRetryMost)
		st.timer = time.AfterFunc(st.wait, func() {
			if r.acquire(r.ports.db.ctx) != nil {
				return
			}
			defer r.release()
			if r.ports.db.state[service] != st || r.ports.stopped {
				return
			}
			st.due, st.timer = true, nil // the next send starts a check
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
// checked, for Needs attention: from the second time on, as a database that is still
// starting fails the first.
func (r *Routes) noteDBProblems() {
	var out []PortProblem
	for service, st := range r.ports.db.state {
		if st.failed >= 2 && (st.verdict == dbUnclear || st.verdict == dbChecking) {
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
			// Without a bound: given up, the port would stay closed as "being restored"
			// until a restart.
			if r.acquire(context.Background()) != nil {
				return
			}
			defer r.release()
			r.ports.db.holds[service]--
			r.dropDBState(service)
			ctx, cancel := context.WithTimeout(context.Background(), r.ports.bound)
			defer cancel()
			if err := r.syncForwards(ctx, false); err != nil && !errors.Is(err, ErrRoutesNotReady) {
				r.log.Warn("the public ports could not be applied after a restore", "err", err.Error())
			}
		})
	}
	// Not ready means that nothing was sent yet: the port is closed already.
	sctx, done := context.WithTimeout(ctx, r.ports.bound)
	defer done()
	if err := r.syncForwards(sctx, false); err != nil && !(errors.Is(err, ErrRoutesNotReady) && len(r.ports.sent) == 0 && !r.ports.unknown) {
		r.ports.db.holds[service]--
		return func() {}, fmt.Errorf("the database's port could not be closed first: %w", err)
	}
	return release, nil
}

// CheckSignIn runs DatabaseCheck on the running database of this server, whether or not it is
// open to the outside: a load asks it afterwards (plan 0057, D3 step 9).
func (r *Routes) CheckSignIn(ctx context.Context, service int64) error {
	if r.DatabaseCheck == nil {
		return errors.New("databases cannot be checked here")
	}
	var engine string
	var deploy int64
	if err := r.db.R.QueryRowContext(ctx, `SELECT x.engine, s.active_deploy_id FROM services s JOIN databases x ON x.service_id = s.id WHERE s.id = ? AND s.active_deploy_id IS NOT NULL`, service).Scan(&engine, &deploy); err != nil {
		return err
	}
	for _, c := range r.state.snapshot() {
		if c.Service == service && c.Deploy == deploy && c.State == StateRunning && c.IP != "" {
			return r.DatabaseCheck(ctx, service, net.JoinHostPort(c.IP, strconv.Itoa(DatabasePort(engine))))
		}
	}
	return errors.New("the database has no running container")
}
