package localops

// Database health (plan 0064 A). Both ops sign in as the database's administrator, so what
// they run must never be code of the app (A3): PostgreSQL with an empty search_path, every
// name written with its schema, in the database postgres; pg_stat_statements only from a
// schema that a superuser alone can write to. Every statement is a constant. What must not
// reach the panel is left out here (A2): no text of a running query, no argument of a Redis
// command. No error holds a word of the database's.

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

const (
	healthWait = 10 * time.Second

	healthBusy     = "The database did not answer within 10 seconds."
	healthUnread   = "It could not be read: the database did not answer."
	healthRefused  = "It could not be read: the database refused its administrator's password."
	healthNotSetUp = "pg_stat_statements is not set up in a way that ServerDock reads"
	healthNotReset = "the numbers could not be cleared"
)

// pgBounds: PGOPTIONS wins over what a role or a database has set for itself.
const (
	pgBounds   = "-c statement_timeout=5000 -c lock_timeout=2000 -c idle_in_transaction_session_timeout=10000 -c search_path="
	pgReadOnly = pgBounds + " -c default_transaction_read_only=on"
)

// statsOK is true when pg_stat_statements is in ServerDock's own schema, its view belongs to
// the extension, all three are a superuser's, and nobody else may make objects there.
const statsOK = `EXISTS (SELECT 1 FROM pg_catalog.pg_extension e
JOIN pg_catalog.pg_namespace n ON n.oid = e.extnamespace AND n.nspname = 'serverdock_stats'
JOIN pg_catalog.pg_roles eo ON eo.oid = e.extowner AND eo.rolsuper
JOIN pg_catalog.pg_roles so ON so.oid = n.nspowner AND so.rolsuper
JOIN pg_catalog.pg_class c ON c.relnamespace = n.oid AND c.relname = 'pg_stat_statements' AND c.relkind = 'v'
JOIN pg_catalog.pg_roles co ON co.oid = c.relowner AND co.rolsuper
JOIN pg_catalog.pg_depend d ON d.classid = 'pg_catalog.pg_class'::pg_catalog.regclass AND d.objid = c.oid AND d.refclassid = 'pg_catalog.pg_extension'::pg_catalog.regclass AND d.refobjid = e.oid AND d.deptype = 'e'
WHERE e.extname = 'pg_stat_statements'
AND NOT EXISTS (SELECT 1 FROM pg_catalog.aclexplode(n.nspacl) a WHERE a.privilege_type = 'CREATE' AND a.grantee <> n.nspowner))`

// Every function of the name that is called is the extension's and a superuser's too.
const (
	resetOK = statsOK + ownFunctions + `'pg_stat_statements_reset'` + extensions
	readOK  = statsOK + ownFunctions + `'pg_stat_statements'` + extensions
)

const ownFunctions = ` AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace AND n.nspname = 'serverdock_stats'
JOIN pg_catalog.pg_roles o ON o.oid = p.proowner
WHERE p.proname = `

const extensions = ` AND NOT (o.rolsuper AND EXISTS (SELECT 1 FROM pg_catalog.pg_depend d JOIN pg_catalog.pg_extension e ON e.oid = d.refobjid AND e.extname = 'pg_stat_statements'
WHERE d.classid = 'pg_catalog.pg_proc'::pg_catalog.regclass AND d.objid = p.oid AND d.refclassid = 'pg_catalog.pg_extension'::pg_catalog.regclass AND d.deptype = 'e')))`

const pgLibs = `SELECT pg_catalog.json_build_object('q', 'libs', 'libs', pg_catalog.current_setting('shared_preload_libraries'),
	'has', EXISTS (SELECT 1 FROM pg_catalog.pg_available_extensions x WHERE x.name = 'pg_stat_statements'),
	'there', EXISTS (SELECT 1 FROM pg_catalog.pg_extension x WHERE x.extname = 'pg_stat_statements'),
	'ok', ` + statsOK + `, 'free', ` + schemaFree + `);
`

// schemaFree: there is no schema of that name, or it is a superuser's alone.
const schemaFree = `NOT EXISTS (SELECT 1 FROM pg_catalog.pg_namespace n JOIN pg_catalog.pg_roles o ON o.oid = n.nspowner WHERE n.nspname = 'serverdock_stats'
AND (NOT o.rolsuper OR EXISTS (SELECT 1 FROM pg_catalog.aclexplode(n.nspacl) a WHERE a.privilege_type = 'CREATE' AND a.grantee <> n.nspowner)))`

const (
	pgClients = ` FROM pg_catalog.pg_stat_activity a WHERE a.backend_type = 'client backend' AND a.pid <> pg_catalog.pg_backend_pid()`
	pgKind    = `pg_catalog.upper(pg_catalog.substring(a.query, '^[[:space:]]*([A-Za-z]+)'))`
	pgSince   = `pg_catalog.extract('epoch', pg_catalog.clock_timestamp() - `
)

// The size is asked for by itself: it reads every file, and may take long.
const pgSize = `SELECT pg_catalog.json_build_object('q', 'size', 'bytes', pg_catalog.sum(pg_catalog.pg_database_size(d.oid))::pg_catalog.int8) FROM pg_catalog.pg_database d WHERE NOT d.datistemplate;
`

const pgNumbers = `SELECT pg_catalog.json_build_object('q', 'conn', 'used', (SELECT pg_catalog.count(*)` + pgClients + `), 'max', pg_catalog.current_setting('max_connections')::pg_catalog.int8);
SELECT pg_catalog.json_build_object('q', 'cache', 'hit', pg_catalog.sum(s.blks_hit)::pg_catalog.int8, 'miss', pg_catalog.sum(s.blks_read)::pg_catalog.int8) FROM pg_catalog.pg_stat_database s;
SELECT pg_catalog.json_build_object('q', 'act',
	'longest', COALESCE(pg_catalog.max(` + pgSince + `a.query_start)) FILTER (WHERE a.state = 'active'), 0)::pg_catalog.int8,
	'idle', COALESCE(pg_catalog.max(` + pgSince + `a.state_change)) FILTER (WHERE a.state ~~ 'idle in transaction%'), 0)::pg_catalog.int8,
	'waits', pg_catalog.count(*) FILTER (WHERE a.wait_event_type = 'Lock'))` + pgClients + `;
SELECT pg_catalog.json_build_object('q', 'run', 'kind', CASE WHEN ` + pgKind + ` IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE', 'MERGE', 'WITH') THEN ` + pgKind + ` ELSE 'other' END,
	's', ` + pgSince + `a.query_start)::pg_catalog.int8)` + pgClients + ` AND a.state = 'active' ORDER BY a.query_start LIMIT 5;
`

// The slow queries are read only where statsOK holds (\gexec runs what the row gives). The
// administrator's own statements in the database postgres are ServerDock's, and left out. The
// last row says that the statement ran: without it, no row is not "no slow query". Without
// texts the function is asked, which then does not load the file of texts; the view does.
func pgSlowRead(texts bool) string {
	text, from, ok := "", "serverdock_stats.pg_stat_statements(false)", readOK
	if texts {
		text, from, ok = `, 'text', pg_catalog.left(s.query, 8000)`, "serverdock_stats.pg_stat_statements", statsOK
	}
	return `SELECT $sd$(SELECT pg_catalog.json_build_object('q', 'slow', 'id', s.queryid::pg_catalog.text, 'calls', s.calls, 'mean', s.mean_exec_time, 'max', s.max_exec_time` + text + `)
FROM ` + from + ` s
WHERE s.queryid IS NOT NULL AND NOT (s.dbid = (SELECT d.oid FROM pg_catalog.pg_database d WHERE d.datname = pg_catalog.current_database()) AND s.userid = (SELECT r.oid FROM pg_catalog.pg_roles r WHERE r.rolname = current_user))
ORDER BY s.mean_exec_time DESC LIMIT 20)
UNION ALL SELECT pg_catalog.json_build_object('q', 'slowok')$sd$
WHERE pg_catalog.current_setting('shared_preload_libraries') ~ '(^|[ ,"])pg_stat_statements($|[ ,"])' AND ` + ok + `
\gexec
`
}

// The schema and the extension are made only where nothing of another role is in the way.
const pgSetup = `SELECT 'CREATE SCHEMA serverdock_stats' WHERE NOT EXISTS (SELECT 1 FROM pg_catalog.pg_namespace n WHERE n.nspname = 'serverdock_stats')
\gexec
SELECT 'CREATE EXTENSION pg_stat_statements SCHEMA serverdock_stats' WHERE NOT EXISTS (SELECT 1 FROM pg_catalog.pg_extension e WHERE e.extname = 'pg_stat_statements')
	AND EXISTS (SELECT 1 FROM pg_catalog.pg_namespace n JOIN pg_catalog.pg_roles o ON o.oid = n.nspowner AND o.rolsuper WHERE n.nspname = 'serverdock_stats'
	AND NOT EXISTS (SELECT 1 FROM pg_catalog.aclexplode(n.nspacl) a WHERE a.privilege_type = 'CREATE' AND a.grantee <> n.nspowner))
\gexec
`

// The line of success comes from the statement that clears: a statement that fails gives none.
const pgReset = `SELECT 'SELECT pg_catalog.json_build_object(''q'', ''reset'', ''ok'', true) FROM (SELECT serverdock_stats.pg_stat_statements_reset()) x' WHERE ` + resetOK + `
\gexec
SELECT pg_catalog.json_build_object('q', 'check', 'ok', ` + resetOK + `);
`

// healthRow is one line of an answer, of PostgreSQL and MySQL.
type healthRow struct {
	Q       string  `json:"q"`
	Used    *int64  `json:"used"`
	Max     float64 `json:"max"`
	Bytes   *int64  `json:"bytes"`
	Hit     int64   `json:"hit"`
	Miss    int64   `json:"miss"`
	Longest *int64  `json:"longest"`
	Idle    *int64  `json:"idle"`
	Waits   *int64  `json:"waits"`
	Kind    string  `json:"kind"`
	Seconds int64   `json:"s"`

	ID    string  `json:"id"`
	Calls int64   `json:"calls"`
	Mean  float64 `json:"mean"`
	Text  *string `json:"text"`

	Libs  string `json:"libs"`
	Has   flag   `json:"has"`
	There flag   `json:"there"`
	OK    flag   `json:"ok"`
	On    flag   `json:"on"`
	Free  flag   `json:"free"`
}

// healthRows reads the lines that are objects; others are left to the caller.
func healthRows(run clientRun) ([]healthRow, error) {
	var out []healthRow
	for _, line := range run.lines() {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var r healthRow
		if json.Unmarshal([]byte(line), &r) != nil {
			return nil, unreadableAnswer()
		}
		out = append(out, r)
	}
	return out, nil
}

// add puts the row into res. text filters a query's text; asked is whether texts are given.
func (r healthRow) add(res *agentops.DBHealthResult, mysql, asked bool) {
	switch r.Q {
	case "conn":
		if r.Used != nil && r.Max > 0 {
			limit := int64(r.Max)
			res.Connections, res.MaxConnections = r.Used, &limit
		}
	case "size":
		res.SizeBytes = r.Bytes
	case "cache":
		// MySQL counts requests and those of them that missed.
		reads := r.Hit + r.Miss
		if mysql {
			reads = r.Hit
		}
		if reads > 0 {
			pct := 100 * float64(reads-r.Miss) / float64(reads)
			res.CacheHitPct, res.CacheReads = &pct, &reads
		}
	case "act":
		res.LongestS, res.IdleTxnS, res.LockWaits = r.Longest, r.Idle, r.Waits
	case "run":
		kind := r.Kind
		if !slices.Contains(agentops.QueryKinds, kind) {
			kind = "other"
		}
		if len(res.Running) < agentops.HealthRunningMax {
			res.Running = append(res.Running, agentops.DBRunning{Kind: kind, Seconds: max(0, r.Seconds)})
		}
	case "slow":
		if len(res.Slow) == agentops.HealthSlowMax {
			return
		}
		s := agentops.DBSlow{ID: agent.CleanText(r.ID, 64), Calls: r.Calls, MeanMs: r.Mean, MaxMs: r.Max}
		if asked && r.Text != nil {
			if t, ok := safeQueryText(*r.Text, mysql); ok {
				s.Text = &t
			}
		}
		res.Slow = append(res.Slow, s)
	}
}

// healthError is the fixed sentence for a client that failed.
func healthError(err error) error {
	if err == nil {
		return nil
	}
	if oe, ok := err.(*agent.OpError); ok && oe.Code == agent.CodeTimeout {
		return opErr(agent.CodeTimeout, healthBusy)
	}
	return err
}

// psqlAdmin runs a script as the administrator in the database postgres. A statement that
// fails or takes too long gives no line and the others run on.
func (h *handlers) psqlAdmin(ctx context.Context, container, admin, options, script string) (clientRun, error) {
	run, err := h.psql(ctx, container, admin, "postgres", script, []string{"PGOPTIONS=" + options}, "ON_ERROR_STOP=0")
	if err != nil {
		return run, healthError(err)
	}
	if run.code != 0 {
		return run, opErr(agent.CodeConflict, healthUnread)
	}
	return run, nil
}

// noAnswer is what a script that gave no line it must give ran into.
func noAnswer(run clientRun) error {
	if strings.Contains(run.errText, "statement timeout") || strings.Contains(run.errText, "lock timeout") {
		return opErr(agent.CodeTimeout, healthBusy)
	}
	return opErr(agent.CodeConflict, healthUnread)
}

func (h *handlers) pgHealth(ctx context.Context, a agentops.DBHealthArgs, res *agentops.DBHealthResult) error {
	run, err := h.psqlAdmin(ctx, a.Container, a.Admin, pgReadOnly, pgLibs+pgNumbers+pgSlowRead(a.Texts))
	if err != nil {
		return err
	}
	rows, err := healthRows(run)
	if err != nil {
		return err
	}
	slowRead := false
	for _, r := range rows {
		switch r.Q {
		case "libs":
			switch {
			case !preloads(r.Libs, "pg_stat_statements"):
				res.SlowState = agentops.SlowOff
				if !bool(r.Has) {
					res.SlowState = agentops.SlowUnavailable
				}
			case bool(r.OK):
				res.SlowState = agentops.SlowOn
			case bool(r.There):
				res.SlowState = agentops.SlowUnavailable
			default:
				res.SlowState = agentops.SlowOff
			}
		case "slowok":
			slowRead = true
		}
		r.add(res, false, a.Texts)
	}
	if res.Connections == nil {
		return noAnswer(run)
	}
	res.SlowFailed = res.SlowState == agentops.SlowOn && !slowRead
	// Last and by itself: when it takes too long, only the size is missing.
	if run, err = h.psqlAdmin(ctx, a.Container, a.Admin, pgReadOnly, pgSize); err == nil {
		if rows, err = healthRows(run); err == nil {
			for _, r := range rows {
				r.add(res, false, false)
			}
		}
	}
	return nil
}

// preloads reports whether the value of shared_preload_libraries names lib.
func preloads(value, lib string) bool {
	for _, l := range strings.Split(value, ",") {
		if strings.Trim(l, ` "`) == lib {
			return true
		}
	}
	return false
}

func (h *handlers) dbHealth(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a agentops.DBHealthArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if _, err := h.container(ctx, a.Container, a.Service); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, healthWait)
	defer cancel()
	res := agentops.DBHealthResult{Running: []agentops.DBRunning{}, Slow: []agentops.DBSlow{}}
	var err error
	switch a.Engine {
	case "postgres":
		err = h.pgHealth(ctx, a, &res)
	case "mysql":
		err = h.myHealth(ctx, a, &res)
	case "redis":
		err = h.redisHealth(ctx, a, &res)
	case "mongodb":
		err = h.mongoHealth(ctx, a, &res)
	}
	if err != nil {
		return nil, err
	}
	return res, nil
}

func (h *handlers) dbSlowQueries(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a agentops.DBSlowArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if _, err := h.container(ctx, a.Container, a.Service); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, healthWait)
	defer cancel()
	res := agentops.DBSlowResult{}
	if a.Engine == "mysql" {
		return res, h.myReset(ctx, a)
	}
	script, options := pgLibs, pgReadOnly
	switch a.What {
	case agentops.SlowSetup:
		script, options = pgSetup+pgLibs, pgBounds
	case agentops.SlowReset:
		script, options = pgReset, pgBounds
	}
	run, err := h.psqlAdmin(ctx, a.Container, a.Admin, options, script)
	if err != nil {
		return nil, err
	}
	rows, err := healthRows(run)
	if err != nil {
		return nil, err
	}
	cleared := false
	for _, r := range rows {
		switch r.Q {
		case "libs":
			// Blocked: trying again does not help. Anything else that keeps a setup from being
			// right may pass.
			res.Libraries, res.Has = agent.CleanText(r.Libs, 1000), bool(r.Has)
			res.Blocked = !bool(r.OK) && (bool(r.There) || !bool(r.Free))
			if a.What == agentops.SlowSetup && !bool(r.OK) && !res.Blocked {
				return nil, opErr(agent.CodeConflict, healthNotSetUp)
			}
			return res, nil
		case "reset":
			cleared = bool(r.OK)
		case "check":
			switch {
			case !bool(r.OK):
				return nil, opErr(agent.CodeConflict, healthNotSetUp)
			case !cleared:
				return nil, opErr(agent.CodeConflict, healthNotReset)
			}
			return res, nil
		}
	}
	return nil, noAnswer(run)
}

// atoi is a number of a database's answer; false: there is none.
func atoi(s string) (int64, bool) {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return n, err == nil
}
