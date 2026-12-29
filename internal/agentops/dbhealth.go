package agentops

import (
	"context"
	"errors"
	"fmt"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// Database health (plan 0064 A): db_health reads what makes a database slow or full,
// db_slow_queries turns on and clears the record of slow queries. Both ask only constant
// questions, as the database's administrator. An answer holds no text of a running query and
// no argument of a Redis command: the agent leaves them out, there is no field for them.

// What db_slow_queries does.
const (
	SlowState = "state" // PostgreSQL: what is loaded at the start
	SlowSetup = "setup" // PostgreSQL: makes the extension in its own schema
	SlowReset = "reset" // PostgreSQL and MySQL: the numbers start again from zero
)

// Whether slow queries are recorded.
const (
	SlowOn          = "on"
	SlowOff         = "off"
	SlowUnavailable = "unavailable"
)

// Bounds of db_health.
const (
	HealthSlowMax    = 20
	HealthRunningMax = 5
	HealthTextMax    = 2000
	HealthSlowLog    = 50
)

// QueryKinds are the kinds a running query may be given; anything else is "other".
var QueryKinds = []string{"SELECT", "INSERT", "UPDATE", "DELETE", "MERGE", "WITH", "other"}

// DBHealthArgs asks one database for its numbers.
type DBHealthArgs struct {
	Container string `json:"container"`
	Service   int64  `json:"service"`
	Engine    string `json:"engine"`
	// Admin is PostgreSQL's or MongoDB's administrator.
	Admin string `json:"admin"`
	// Password is the administrator's (MySQL root, Redis, MongoDB); PostgreSQL's socket is used.
	Password Hidden[string] `json:"password"`
	Texts    bool           `json:"texts"`
}

func checkHealthTarget(container string, service int64, engine, admin, password string) error {
	err := errors.Join(checkContainer(container), checkService(service))
	switch engine {
	case "postgres", "mongodb":
		if !explorerDBRe().MatchString(admin) {
			err = errors.Join(err, fmt.Errorf("%w: admin", errArgs))
		}
	case "mysql", "redis":
	default:
		return errors.Join(err, fmt.Errorf("%w: engine", errArgs))
	}
	if engine != "postgres" && password == "" {
		err = errors.Join(err, fmt.Errorf("%w: password", errArgs))
	}
	return err
}

// Check validates the request.
func (a DBHealthArgs) Check() error {
	return checkHealthTarget(a.Container, a.Service, a.Engine, a.Admin, a.Password.Get())
}

func (a DBHealthArgs) wire() any {
	type plain DBHealthArgs
	return struct {
		plain
		Password string `json:"password"`
	}{plain(a), a.Password.Get()}
}

// DBRunning is a query that runs now: what kind it is and for how long.
type DBRunning struct {
	Kind    string `json:"kind" doc:"SELECT, INSERT, UPDATE, DELETE, MERGE, WITH or other"`
	Seconds int64  `json:"seconds"`
}

// DBSlow is one line of the slow queries: of Redis one command of its slow log.
type DBSlow struct {
	ID     string  `json:"id" doc:"the database's own number of the query"`
	Calls  int64   `json:"calls,omitempty"`
	MeanMs float64 `json:"mean_ms,omitempty"`
	MaxMs  float64 `json:"max_ms"`
	// Command and At are Redis's: the command's name, and when it ran (Unix seconds).
	Command string `json:"command,omitempty"`
	At      int64  `json:"at,omitempty"`
	// Text is only there when texts were asked for and the filter was certain of it.
	Text *string `json:"text,omitempty"`
}

// DBHealthResult is db_health's. A number that is not there is not known: never zero.
type DBHealthResult struct {
	Connections    *int64   `json:"connections,omitempty"`
	MaxConnections *int64   `json:"max_connections,omitempty"`
	SizeBytes      *int64   `json:"size_bytes,omitempty"`
	CacheHitPct    *float64 `json:"cache_hit_pct,omitempty"`
	CacheReads     *int64   `json:"cache_reads,omitempty" doc:"how many reads the hits are of"`
	LongestS       *int64   `json:"longest_query_s,omitempty"`
	IdleTxnS       *int64   `json:"idle_transaction_s,omitempty" doc:"the oldest transaction that is open and idle"`
	LockWaits      *int64   `json:"lock_waits,omitempty"`
	MemoryBytes    *int64   `json:"memory_bytes,omitempty"`
	MemoryMaxBytes *int64   `json:"memory_max_bytes,omitempty" doc:"0: no limit is set"`
	Evicted        *int64   `json:"evicted_keys,omitempty"`

	Running []DBRunning `json:"running"`
	// Slow is the slow queries; SlowState is on, off or unavailable, empty for an engine
	// without them.
	SlowState string   `json:"slow_state,omitempty"`
	Slow      []DBSlow `json:"slow"`
	// SlowFailed: they are recorded and could not be read this time.
	SlowFailed bool `json:"slow_unread,omitempty"`
}

// DBSlowArgs turns the record of slow queries on, clears it or asks how it is set up.
type DBSlowArgs struct {
	Container string         `json:"container"`
	Service   int64          `json:"service"`
	Engine    string         `json:"engine"`
	Admin     string         `json:"admin"`
	Password  Hidden[string] `json:"password"`
	What      string         `json:"what"`
}

// Check validates the request.
func (a DBSlowArgs) Check() error {
	err := checkHealthTarget(a.Container, a.Service, a.Engine, a.Admin, a.Password.Get())
	switch {
	case a.Engine == "postgres" && (a.What == SlowState || a.What == SlowSetup || a.What == SlowReset):
	case a.Engine == "mysql" && a.What == SlowReset:
	default:
		err = errors.Join(err, fmt.Errorf("%w: what", errArgs))
	}
	return err
}

func (a DBSlowArgs) wire() any {
	type plain DBSlowArgs
	return struct {
		plain
		Password string `json:"password"`
	}{plain(a), a.Password.Get()}
}

// DBSlowResult is db_slow_queries', of PostgreSQL.
type DBSlowResult struct {
	// Libraries is the value of shared_preload_libraries.
	Libraries string `json:"libraries"`
	// Has is whether the image has pg_stat_statements.
	Has bool `json:"has"`
	// Blocked: the extension cannot be made where ServerDock reads it (it is installed somewhere
	// else, or a schema of that name is not a superuser's alone). Trying again does not help.
	Blocked bool `json:"blocked,omitempty"`
}

// DBHealth runs db_health.
func (c *Client) DBHealth(ctx context.Context, a DBHealthArgs) (DBHealthResult, error) {
	var r DBHealthResult
	if err := a.Check(); err != nil {
		return r, err
	}
	err := c.call(ctx, agent.OpDBHealth, a.wire(), &r, nil)
	return r, err
}

// DBSlowQueries runs db_slow_queries.
func (c *Client) DBSlowQueries(ctx context.Context, a DBSlowArgs) (DBSlowResult, error) {
	var r DBSlowResult
	if err := a.Check(); err != nil {
		return r, err
	}
	err := c.call(ctx, agent.OpDBSlowQueries, a.wire(), &r, nil)
	return r, err
}
