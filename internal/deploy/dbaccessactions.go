package deploy

// The actions of database access from outside (plan 0043, D). Opening is a signed-in
// signed-in administrator's; closing is safe for anyone who may administer.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// minDatabasePassword is the shortest password of a database that faces the internet.
const minDatabasePassword = 20

// DatabaseOpenIn is the input of databases.open_access.
type DatabaseOpenIn struct {
	Service    string   `json:"service" doc:"<project>/<service> of a database"`
	PublicPort int      `json:"public_port" doc:"1024 to 65535, never a port ServerDock or SSH uses"`
	Allow      []string `json:"allow" doc:"1 to 50 ranges or addresses that may connect, none wider than IPv4 /16 or IPv6 /32"`
	Names      []string `json:"names" doc:"1 to 10 host names or IP addresses that clients connect to; the certificate is made for them"`
	Accept     []string `json:"accept,omitempty" doc:"every step of the dry run: the commands that already run with the database's password"`
}

// Validate implements actions.Validator.
func (in DatabaseOpenIn) Validate() error {
	if err := (PortRefIn{Service: in.Service, Proto: "tcp", PublicPort: in.PublicPort}).Validate(); err != nil {
		return err
	}
	if _, err := databaseRanges(in.Allow); err != nil {
		return err
	}
	if len(in.Names) == 0 || len(in.Names) > agentops.MaxDatabaseNames {
		return errors.New("give 1 to 10 host names or IP addresses that clients will connect to")
	}
	for _, n := range in.Names {
		if net.ParseIP(n) == nil && (len(n) > 253 || !certName().MatchString(n)) {
			return fmt.Errorf("names: %q is not a lowercase host name or an IP address", truncate(n, 60))
		}
	}
	return nil
}

// databaseRanges is portRanges for a database: a list, and no wide range.
func databaseRanges(list []string) ([]string, error) {
	if len(list) == 0 {
		return nil, errors.New("give the addresses that may connect: a database is never opened to everyone")
	}
	out, err := portRanges(list)
	if errors.Is(err, errEveryone) {
		return nil, errors.New("allow: a database is never opened to everyone; list the addresses that may connect")
	}
	if err != nil {
		return nil, err
	}
	for _, s := range out {
		p := netip.MustParsePrefix(s) // portRanges made it
		if p.Addr().Is4() && p.Bits() < 16 || !p.Addr().Is4() && p.Bits() < 32 {
			return nil, fmt.Errorf("allow: %q is wider than /16 (IPv6: /32)", s)
		}
	}
	return out, nil
}

// DatabaseRefIn names a database.
type DatabaseRefIn struct {
	Service string `json:"service" doc:"<project>/<service> of a database"`
}

// Validate implements actions.Validator.
func (in DatabaseRefIn) Validate() error {
	_, _, err := splitRef(in.Service)
	return err
}

// DatabaseCAIn is the input of databases.access_ca.
type DatabaseCAIn struct {
	Service string `json:"service,omitempty" doc:"<project>/<service> of a MySQL database; without it, or for another engine, the authority of this install"`
}

// Validate implements actions.Validator.
func (in DatabaseCAIn) Validate() error {
	if in.Service == "" {
		return nil
	}
	_, _, err := splitRef(in.Service)
	return err
}

// DatabaseClosedOut answers databases.close_access.
type DatabaseClosedOut struct {
	Applied bool   `json:"applied" doc:"the server confirmed that the port is closed"`
	Notice  string `json:"notice,omitempty"`
}

// DatabaseCAOut answers databases.access_ca.
type DatabaseCAOut struct {
	PEM string `json:"pem" doc:"the certificate clients check the databases with; it holds no key"`
}

func registerDatabaseAccess(r *actions.Registry, d *svcDeps) {
	target := func(in DatabaseOpenIn) string {
		return fmt.Sprintf("%s tcp/%d ranges=%d", in.Service, in.PublicPort, len(in.Allow))
	}
	actions.Register(r, actions.Def[DatabaseOpenIn, PortChangeOut]{
		Name: "databases.open_access", Summary: "Let a Postgres, MySQL, Redis, MongoDB or ClickHouse database be reached from outside over TLS, from a list of addresses; also changes the port, the addresses or the names. Needs a signed-in administrator; API tokens are always denied. Run it dry first and accept its steps.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, Target: target,
		DryRun: func(ctx context.Context, _ actions.Call, in DatabaseOpenIn) (actions.Plan, error) {
			p, err := d.databaseReady(ctx, in)
			if err != nil {
				return actions.Plan{}, err
			}
			return actions.Plan{Summary: fmt.Sprintf("Open %s on port %d. These already run with the database's password; read and accept each.", in.Service, in.PublicPort), Steps: p.runs}, nil
		},
		Execute: func(ctx context.Context, _ actions.Call, in DatabaseOpenIn) (PortChangeOut, error) {
			return d.openDatabase(ctx, in)
		},
	})
	actions.Register(r, actions.Def[DatabaseRefIn, DatabaseClosedOut]{
		Name: "databases.close_access", Summary: "Close a database to the outside. Open connections are cut.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in DatabaseRefIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in DatabaseRefIn) (DatabaseClosedOut, error) {
			return d.closeDatabase(ctx, in.Service)
		},
	})
	actions.Register(r, actions.Def[DatabaseCAIn, DatabaseCAOut]{
		Name: "databases.access_ca", Summary: "The certificate authority that clients of an opened database check it with. MySQL has its own: name the database.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Execute: func(ctx context.Context, _ actions.Call, in DatabaseCAIn) (DatabaseCAOut, error) {
			return d.databaseCA(ctx, in.Service)
		},
	})
}

// databasePlan is what opening a database needs to know about it.
type databasePlan struct {
	cur   svcRow
	mode  string
	allow []string
	names []string
	runs  []string // the commands that already run with its password
	con   Container
	addr  string
	port  int // what the database listens on inside its container
}

// databaseReady refuses, in words, everything that can be seen without asking the database.
func (d *svcDeps) databaseReady(ctx context.Context, in DatabaseOpenIn) (databasePlan, error) {
	var p databasePlan
	if err := d.needProxy(); err != nil {
		return p, err
	}
	cur, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return p, err
	}
	// A load closed it, and the accounts in use when it ends are the dump's (plan 0057).
	var loading bool
	if err := d.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM loads WHERE service_id = ? AND state = 'running')`, cur.id).Scan(&loading); err != nil {
		return p, err
	}
	if loading {
		return p, actions.Conflict("data is being loaded into this database: open it when the load has ended")
	}
	var remote, pooler, flagged bool
	var engine sql.NullString
	if err := d.DB.R.QueryRowContext(ctx, `SELECT p.server_name IS NOT NULL, EXISTS (SELECT 1 FROM db_poolers WHERE service_id = s.id),
		s.database_open, (SELECT engine FROM databases WHERE service_id = s.id) FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, cur.id).
		Scan(&remote, &pooler, &flagged, &engine); err != nil {
		return p, err
	}
	switch {
	case pooler:
		return p, actions.Conflict("a pooler is not opened from outside: open its database")
	case !engine.Valid:
		return p, actions.Conflict("%s is not a managed database", in.Service)
	case remote:
		return p, actions.Conflict("database access from outside is not available for databases on another server")
	case flagged:
		return p, actions.Conflict("%s, so it is never opened: repair its access rules and deploy it again", acceptsWrongPassword)
	}
	p.cur, p.mode = cur, "tls"
	switch engine.String {
	case "postgres", "mysql":
		p.mode = engine.String
	}
	if p.allow, err = databaseRanges(in.Allow); err != nil {
		return p, actions.InvalidInput("%v", err)
	}
	p.names = slices.Compact(slices.Sorted(slices.Values(in.Names)))
	// The first name given is the one the connection string carries.
	p.names = append([]string{in.Names[0]}, slices.DeleteFunc(p.names, func(n string) bool { return n == in.Names[0] })...)
	if err := policy.ValidatePublicPort(in.PublicPort, d.ReservedPorts...); err != nil {
		return p, actions.InvalidInput("%v", err)
	}
	if slices.Contains(sshPorts(os.DirFS("/")), in.PublicPort) {
		return p, actions.Conflict("port %d is the server's SSH port", in.PublicPort)
	}
	if err := databaseIdle(ctx, d.DB.R, cur.id); err != nil {
		return p, err
	}
	mounts, err := loadMounts(ctx, d.DB.R, cur.id)
	if err != nil {
		return p, err
	}
	if len(pendingChanges(frozenOf(cur, mounts), cur.activeSnap)) > 0 {
		return p, actions.Conflict("a saved change of this database waits for a deploy: deploy it first")
	}
	d.ensureRoutes(ctx)
	if !d.Routes.Ready() {
		return p, actions.Unavailable("the containers have not been listed yet since the start; try again in a moment")
	}
	var deploy sql.NullInt64
	var ip sql.NullString
	var port int
	if err := d.DB.R.QueryRowContext(ctx, `SELECT s.active_deploy_id, d.ip, COALESCE(s.container_port, 0) FROM services s LEFT JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, cur.id).
		Scan(&deploy, &ip, &port); err != nil {
		return p, err
	}
	containers := d.Routes.state.snapshot()
	i := slices.IndexFunc(containers, func(c Container) bool {
		return c.Service == cur.id && c.Deploy == deploy.Int64 && c.IP == ip.String && c.State == StateRunning
	})
	// A database ServerDock made has no container port: it listens on its engine's own.
	if port == 0 {
		port = DatabasePort(engine.String)
	}
	if i < 0 || ip.String == "" || port == 0 {
		return p, actions.Conflict("the database has no running container: deploy it first")
	}
	p.con, p.addr, p.port = containers[i], net.JoinHostPort(ip.String, strconv.Itoa(port)), port
	creds, err := databaseCreds(ctx, d.DB, d.Box, cur.id)
	if err != nil {
		return p, actions.Conflict("%v", err)
	}
	if v := creds.shortPassword(); v != "" {
		return p, actions.Conflict("the password in %s is shorter than %d characters: set a longer one and deploy first", v, minDatabasePassword)
	}
	p.runs, err = d.runsWithPassword(ctx, cur.id)
	return p, err
}

// DatabasePort is the port a managed database of the engine listens on; 0 for an unknown
// engine. It matches the templates of internal/databases.
func DatabasePort(engine string) int {
	return map[string]int{"postgres": 5432, "mysql": 3306, "redis": 6379, "mongodb": 27017, "clickhouse": 9000}[engine]
}

// databaseIdle refuses while anything of the database is queued or running.
func databaseIdle(ctx context.Context, q queryer, service int64) error {
	var busy bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM jobs WHERE lock_key = ? AND state IN ('queued', 'running'))`, jobs.LockKey(service)).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return actions.Conflict("a change of this database is queued or running: try again when it has finished")
	}
	return nil
}

// runsWithPassword lists the cron jobs and deploy commands of a service, which run with
// its variables.
func (d *svcDeps) runsWithPassword(ctx context.Context, service int64) ([]string, error) {
	out := []string{}
	line := func(what, argv string) error {
		var args []string
		if err := json.Unmarshal([]byte(argv), &args); err != nil {
			return fmt.Errorf("reading the commands of the database: %w", err)
		}
		out = append(out, what+": "+strings.Join(args, " "))
		return nil
	}
	var before, after sql.NullString
	if err := d.DB.R.QueryRowContext(ctx, `SELECT before_deploy_json, after_deploy_json FROM services WHERE id = ?`, service).Scan(&before, &after); err != nil {
		return nil, err
	}
	for _, c := range []struct {
		what string
		raw  sql.NullString
	}{{"before each deploy", before}, {"after each deploy", after}} {
		cmd, err := parseDeployCommand(c.raw)
		if err != nil {
			return nil, err
		}
		if cmd != nil {
			out = append(out, c.what+": "+strings.Join(cmd.Command, " "))
		}
	}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT name, schedule, command_json FROM cron_jobs WHERE service_id = ? ORDER BY name`, service)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, schedule, argv string
		if err := rows.Scan(&name, &schedule, &argv); err != nil {
			return nil, err
		}
		if err := line(fmt.Sprintf("cron job %s (%s)", name, schedule), argv); err != nil {
			return nil, err
		}
	}
	return out, rows.Err()
}

// stillSo repeats, inside the opening transaction, what databaseReady saw: the check of
// the database takes a while, and anyone who may write can have changed things meanwhile.
// Nothing is written yet and there is one writer, so the other reads see what tx sees.
func (d *svcDeps) stillSo(ctx context.Context, tx *sql.Tx, p databasePlan, in DatabaseOpenIn) error {
	if err := databaseIdle(ctx, tx, p.cur.id); err != nil {
		return err
	}
	changed := actions.Conflict("the database was changed meanwhile: look again and open it again")
	cur, err := d.load(ctx, tx, in.Service)
	if err != nil {
		return err
	}
	mounts, err := loadMounts(ctx, tx, p.cur.id)
	if err != nil {
		return err
	}
	var flagged bool
	var deploy sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT database_open, active_deploy_id FROM services WHERE id = ?`, p.cur.id).Scan(&flagged, &deploy); err != nil {
		return err
	}
	if cur.id != p.cur.id || flagged || deploy.Int64 != p.con.Deploy || len(pendingChanges(frozenOf(cur, mounts), cur.activeSnap)) > 0 {
		return changed
	}
	runs, err := d.runsWithPassword(ctx, p.cur.id)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(runs, func(s string) bool { return !slices.Contains(in.Accept, s) }) {
		return changed
	}
	creds, err := databaseCreds(ctx, d.DB, d.Box, p.cur.id)
	if err != nil || creds.shortPassword() != "" {
		return changed
	}
	// The start of the container that was asked, not a later one.
	if !slices.ContainsFunc(d.Routes.state.snapshot(), func(c Container) bool {
		return c.ID == p.con.ID && c.StartedAt == p.con.StartedAt && c.State == StateRunning
	}) {
		return changed
	}
	return nil
}

func (d *svcDeps) openDatabase(ctx context.Context, in DatabaseOpenIn) (PortChangeOut, error) {
	var none PortChangeOut
	p, err := d.databaseReady(ctx, in)
	if err != nil {
		return none, err
	}
	if slices.ContainsFunc(p.runs, func(s string) bool { return !slices.Contains(in.Accept, s) }) {
		return none, actions.Conflict("read what already runs with the database's password and accept all of it: the list has changed")
	}
	r := d.Routes
	if r.ports.agent == nil || r.DatabaseCheck == nil {
		return none, errNoPorts
	}
	cctx, cancel := context.WithTimeout(ctx, databaseCheckBound)
	defer cancel()
	switch err := r.DatabaseCheck(cctx, p.cur.id, p.addr); {
	case errors.Is(err, ErrDatabaseNotRefused):
		return none, actions.Conflict("the database was not opened: %s", err)
	case err != nil:
		return none, actions.Conflict("the database could not be checked, so it was not opened: %s", truncate(err.Error(), 200))
	}
	// Before anything is saved: without its authority a client cannot check the database.
	// MySQL's connections are passed through, so it is the database's own.
	if p.mode == agentops.PortModeMySQL {
		if _, err := d.databaseCA(ctx, in.Service); err != nil {
			return none, err
		}
	} else if r.PrepareDatabaseCA != nil {
		if err := r.PrepareDatabaseCA(); err != nil {
			d.Log.Error("the database certificate authority cannot be made or read", "err", err.Error())
			return none, actions.Unavailable("the database certificate authority cannot be made or read (see the server log): nothing was opened")
		}
	}
	allow, err := json.Marshal(p.allow)
	if err != nil {
		return none, err
	}
	names, err := json.Marshal(p.names)
	if err != nil {
		return none, err
	}
	ref := PortRefIn{Service: in.Service, Proto: "tcp", PublicPort: in.PublicPort}
	var before *savedAccess
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		// What was seen and accepted before the check must still be so.
		if err := d.stillSo(ctx, tx, p, in); err != nil {
			return err
		}
		var owner int64
		switch err := tx.QueryRowContext(ctx, `SELECT service_id FROM port_forwards WHERE proto = 'tcp' AND public_port = ?`, in.PublicPort).Scan(&owner); {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		case owner != p.cur.id:
			return actions.Conflict("tcp port %d is already used by another app", in.PublicPort)
		}
		var used bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM services WHERE public_port = ?)`, in.PublicPort).Scan(&used); err != nil {
			return err
		}
		if used {
			return actions.Conflict("port %d is the public port of a service", in.PublicPort)
		}
		var forwards, ranges int
		if err := tx.QueryRowContext(ctx, `SELECT count(*), COALESCE(sum(json_array_length(allow_json)), 0) FROM port_forwards WHERE service_id <> ? OR mode = 'plain'`, p.cur.id).Scan(&forwards, &ranges); err != nil {
			return err
		}
		if forwards+1 > agentops.MaxPortForwards || ranges+len(p.allow) > agentops.MaxPortRanges {
			return actions.Conflict("a server has at most %d public ports and %d address ranges in all", agentops.MaxPortForwards, agentops.MaxPortRanges)
		}
		var was savedAccess
		switch err := tx.QueryRowContext(ctx, `SELECT public_port, container_port, mode, allow_json, names_json, created_at FROM port_forwards WHERE service_id = ? AND mode <> 'plain'`, p.cur.id).
			Scan(&was.public, &was.container, &was.mode, &was.allow, &was.names, &was.created); {
		case err == nil:
			before = &was
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM port_forwards WHERE service_id = ? AND mode <> 'plain'`, p.cur.id); err != nil {
			return err
		}
		now := d.Now().Unix()
		_, err := tx.ExecContext(ctx, `INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, allow_json, names_json, public, created_at, updated_at)
			VALUES (?, 'tcp', ?, ?, ?, ?, ?, 0, ?, ?)`, p.cur.id, in.PublicPort, p.port, p.mode, string(allow), string(names), now, now)
		return portRefusal(err)
	})
	if err != nil {
		return none, err
	}
	// The check above was of this start of the container: it opens without another.
	if err := r.noteChecked(ctx, p.cur.id, p.con, in.Service, in.PublicPort); err != nil {
		return none, err
	}
	out, err := d.applyPort(ctx, ref)
	if err != nil {
		return none, err
	}
	if refused := r.rawRefusal(p.cur.id); len(refused) > 0 {
		apps := d.serviceRefs(ctx, refused)
		if err := d.restoreAccess(ctx, p.cur.id, before); err != nil {
			return none, err
		}
		d.applyPort(ctx, ref) //nolint:errcheck // the port had no target: it is closed either way
		return none, actions.Conflict("these apps were made before raw sockets were dropped and must be deployed again first: %s", strings.Join(apps, ", "))
	}
	if r.PortAlerts != nil {
		r.PortAlerts.Resolve(DatabaseAccessClosedKey(p.cur.id))
	}
	return out, nil
}

// savedAccess is a database's access as it was before a change that did not take.
type savedAccess struct {
	public, container  int
	mode, allow, names string
	created            int64
}

// restoreAccess puts back what was open before a change that the agent refused.
func (d *svcDeps) restoreAccess(ctx context.Context, service int64, was *savedAccess) error {
	return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM port_forwards WHERE service_id = ? AND mode <> 'plain'`, service); err != nil || was == nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, allow_json, names_json, public, created_at, updated_at)
			VALUES (?, 'tcp', ?, ?, ?, ?, ?, 0, ?, ?)`, service, was.public, was.container, was.mode, was.allow, was.names, was.created, d.Now().Unix())
		return err
	})
}

// noteChecked records that this start of the database's container passed the check.
func (r *Routes) noteChecked(ctx context.Context, service int64, c Container, name string, port int) error {
	if err := r.acquire(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	defer r.release()
	r.dropDBState(service)
	r.ports.db.state[service] = &dbState{key: c.ID + "@" + c.StartedAt, verdict: dbOK, name: name, port: port}
	return nil
}

// rawRefusal lists the services whose containers kept the database's port closed.
func (r *Routes) rawRefusal(service int64) []int64 {
	r.ports.mu.Lock()
	defer r.ports.mu.Unlock()
	return r.ports.raw[service]
}

func (d *svcDeps) serviceRefs(ctx context.Context, ids []int64) []string {
	out := []string{}
	for _, id := range ids {
		name := "a container that belongs to no app"
		_ = d.DB.R.QueryRowContext(ctx, `SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, id).Scan(&name)
		out = append(out, name)
	}
	return out
}

func (d *svcDeps) closeDatabase(ctx context.Context, service string) (DatabaseClosedOut, error) {
	var out DatabaseClosedOut
	cur, err := d.load(ctx, d.DB.R, service)
	if err != nil {
		return out, err
	}
	var port int
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT public_port FROM port_forwards WHERE service_id = ? AND mode <> 'plain'`, cur.id).Scan(&port)
		if errors.Is(err, sql.ErrNoRows) {
			return actions.NotFound("%s is not open from outside", service)
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM port_forwards WHERE service_id = ? AND mode <> 'plain'`, cur.id); err != nil {
			return err
		}
		return markClosing(ctx, tx, cur.id, port)
	})
	if err != nil {
		return out, err
	}
	done, err := d.applyPort(ctx, PortRefIn{Service: service, Proto: "tcp", PublicPort: port})
	if err != nil {
		return out, err
	}
	out.Applied = done.Applied
	if !out.Applied {
		out.Notice = "removed, but the server has not confirmed that the port is closed; it is tried again by itself, and a restart of ServerDock closes it"
	}
	if out.Applied && d.Routes.PortAlerts != nil {
		d.Routes.PortAlerts.Resolve(DatabaseAccessClosedKey(cur.id))
	}
	return out, nil
}

func (d *svcDeps) databaseCA(ctx context.Context, service string) (DatabaseCAOut, error) {
	ca, ok := d.Routes.ports.agent.(interface {
		DBCaRead(context.Context, string) (string, error)
	})
	if !ok {
		return DatabaseCAOut{}, actions.Unavailable("public ports are not available here")
	}
	container, none := "", "no database was opened yet"
	if service != "" {
		id, mysql, err := d.mysqlContainer(ctx, service)
		if err != nil {
			return DatabaseCAOut{}, err
		}
		if mysql {
			container, none = id, "the database has no certificate authority file"
		}
	}
	pem, err := ca.DBCaRead(ctx, container)
	var refused *agent.OpError
	switch {
	case errors.As(err, &refused) && refused.Code == agent.CodeConflict:
		// What is wrong with the file, in the agent's own words.
		return DatabaseCAOut{}, actions.Conflict("%s", refused.Msg)
	case agentops.IsCode(err, agent.CodeNotFound):
		return DatabaseCAOut{}, actions.NotFound("%s", none)
	case err != nil:
		return DatabaseCAOut{}, actions.Unavailable("the server could not be asked")
	}
	return DatabaseCAOut{PEM: pem}, nil
}

// mysqlContainer is the running container of a service that is a MySQL database of this
// server; mysql is false for any other service.
func (d *svcDeps) mysqlContainer(ctx context.Context, service string) (id string, mysql bool, err error) {
	cur, err := d.load(ctx, d.DB.R, service)
	if err != nil {
		return "", false, err
	}
	var deploy int64
	err = d.DB.R.QueryRowContext(ctx, `SELECT COALESCE(s.active_deploy_id, 0) FROM databases b JOIN services s ON s.id = b.service_id
		JOIN projects p ON p.id = s.project_id WHERE s.id = ? AND b.engine = 'mysql' AND p.server_name IS NULL`, cur.id).Scan(&deploy)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	d.ensureRoutes(ctx)
	for _, c := range d.Routes.state.snapshot() {
		if c.Service == cur.id && c.Deploy == deploy && c.State == StateRunning {
			return c.ID, true, nil
		}
	}
	return "", false, actions.Conflict("the database has no running container: deploy it first")
}

// certName is a lowercase host name, as the certificate takes it.
var certName = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)
})
