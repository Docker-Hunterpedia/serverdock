// Package dbhealth is database health (plan 0064 A): on request, what makes a managed
// database slow or full. Nothing is stored and nothing runs while nobody asks. Query texts are never stored, logged, recorded
// or put into an error.
package dbhealth

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Agent is the two ops of this server's agent.
type Agent interface {
	DBHealth(context.Context, agentops.DBHealthArgs) (agentops.DBHealthResult, error)
	DBSlowQueries(context.Context, agentops.DBSlowArgs) (agentops.DBSlowResult, error)
}

// Config is what database health needs.
type Config struct {
	DB    *store.Store
	Box   *secretbox.Box
	Agent Agent
	Log   *slog.Logger
	// Registry is how the database is deployed again (services.redeploy), as the same actor.
	Registry *actions.Registry
	// Target is the running container of "<project>/<service>" on this server.
	Target func(ctx context.Context, ref string) (service int64, container string, err error)
	// DiskFree is the free room of this server's disk; nil or an error: not known.
	DiskFree func() (uint64, error)
}

// readings is how many databases are asked at once; one at a time each.
const readings = 2

// Health serves the databases.health* and databases.slow_queries_set actions.
type Health struct {
	c    Config
	mu   sync.Mutex
	busy map[int64]bool
	// changing are the databases whose slow queries are being turned on or off. A change takes
	// long, so it takes no place of the readings.
	changing map[int64]bool
	// poll and wait are the pauses of turning slow queries on; tests shorten them.
	poll, answerWait, limit time.Duration
}

// New makes it. Nothing of it runs while nobody asks.
func New(c Config) *Health {
	return &Health{c: c, busy: map[int64]bool{}, changing: map[int64]bool{}, poll: time.Second, answerWait: 60 * time.Second, limit: restartLimit}
}

func (h *Health) take(service int64) (func(), error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.busy[service] || len(h.busy) >= readings {
		return nil, actions.Conflict("busy, try again")
	}
	h.busy[service] = true
	return func() {
		h.mu.Lock()
		delete(h.busy, service)
		h.mu.Unlock()
	}, nil
}

func (h *Health) startChange(service int64) (func(), error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.changing[service] {
		return nil, actions.Conflict("%s", beingChanged)
	}
	h.changing[service] = true
	return func() {
		h.mu.Lock()
		delete(h.changing, service)
		h.mu.Unlock()
	}, nil
}

func (h *Health) isChanging(service int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.changing[service]
}

// database is one managed database.
type database struct {
	service                 int64
	ref, engine, user, slow string
	command                 string
	// deploying: a deploy of it is queued or running, so what is live may change.
	deploying bool
	// stopped by a person (plan 0052): nothing here may start it.
	stopped bool
}

func (h *Health) find(ctx context.Context, ref string) (database, error) {
	d := database{ref: ref}
	project, name, ok := strings.Cut(ref, "/")
	if !ok {
		return d, actions.InvalidInput("service: <project>/<service>")
	}
	var server sql.NullString
	err := h.c.DB.R.QueryRowContext(ctx, `SELECT s.id, d.engine, d.db_user, EXISTS (SELECT 1 FROM deploys y WHERE y.service_id = s.id AND y.status IN ('queued', 'running')),
		s.stopped_at IS NOT NULL, ifnull(s.command_json, ''), p.server_name
		FROM services s JOIN projects p ON p.id = s.project_id JOIN databases d ON d.service_id = s.id
		WHERE p.name = ? AND s.name = ?`, project, name).Scan(&d.service, &d.engine, &d.user, &d.deploying, &d.stopped, &d.command, &server)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return d, actions.NotFound("no database %s", ref)
	case err != nil:
		return d, err
	case server.Valid:
		return d, actions.Conflict("Health works on this server only")
	}
	d.slow, err = deploy.LivePreload(ctx, h.c.DB.R, d.service)
	return d, err
}

// access is who the agent signs in as.
type access struct {
	container, admin, password string
}

// access finds the running container and reads the administrator from the variables.
func (h *Health) access(ctx context.Context, d database) (access, error) {
	var a access
	service, container, err := h.c.Target(ctx, d.ref)
	if err != nil {
		return a, err
	}
	if service != d.service {
		return a, actions.Conflict("the service changed while this was asked: try again")
	}
	a.container = container
	env, _, err := deploy.Current(ctx, h.c.DB, h.c.Box, d.service)
	if err != nil {
		return a, actions.Unavailable("the variables of this database cannot be read right now")
	}
	passVar := ""
	switch d.engine {
	case "postgres":
		if a.admin = env["POSTGRES_USER"]; a.admin == "" {
			a.admin = d.user
		}
	case "mysql":
		passVar = "MYSQL_ROOT_PASSWORD"
	case "redis":
		passVar = "REDIS_PASSWORD"
	case "mongodb":
		passVar = "MONGO_INITDB_ROOT_PASSWORD"
		if a.admin = env["MONGO_INITDB_ROOT_USERNAME"]; a.admin == "" {
			a.admin = d.user
		}
	}
	if passVar != "" {
		if a.password = env[passVar]; a.password == "" {
			return a, actions.Conflict("the variables of this database hold no %s", passVar)
		}
	}
	return a, nil
}

// said turns the agent's answer into the person's: the sentences of these ops are
// ServerDock's own and hold nothing of the database.
func said(err error) error {
	var oe *agent.OpError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &oe) && (oe.Code == agent.CodeConflict || oe.Code == agent.CodeTimeout):
		return actions.Conflict("%s", oe.Msg)
	}
	return actions.Unavailable("It could not be read: the database could not be asked.")
}

// Why health or slow queries are not there.
const (
	noClickHouse   = "Health is not available for ClickHouse."
	noSlowMongo    = "Slow queries are not shown for MongoDB yet."
	noSlowMySQL    = "Slow queries are not available: performance_schema is off in this MySQL. ServerDock does not turn it on."
	noSlowPostgres = "Slow queries are not available: this database has no pg_stat_statements that ServerDock reads."

	beingChanged = "Slow queries are being turned on or off. Read again when it has ended."
	isStopped    = "This database is stopped: start it first."
	underWay     = "A deploy of this database is under way: see its deploys."
	notRecording = "The database is set to load the module, but no query times are recorded. Turn it on to finish, or turn it off."
)

// Slow says whether slow queries are recorded and what can be done about it.
type Slow struct {
	State      string `json:"state,omitempty" doc:"on, off or unavailable; empty: not known, or this engine has none here"`
	Why        string `json:"why,omitempty"`
	CanTurnOn  bool   `json:"can_turn_on,omitempty" doc:"databases.slow_queries_set can turn it on"`
	CanTurnOff bool   `json:"can_turn_off,omitempty" doc:"ServerDock started the running version with the module, so it can turn it off"`
	CanZero    bool   `json:"can_reset,omitempty"`
}

// Out is one reading.
type Out struct {
	Service string `json:"service"`
	Engine  string `json:"engine"`
	// Unavailable: nothing is read for this engine.
	Unavailable string                   `json:"unavailable,omitempty"`
	ReadAt      string                   `json:"read_at,omitempty"`
	Reading     *agentops.DBHealthResult `json:"reading,omitempty"`
	Findings    []Finding                `json:"findings"`
	Slow        Slow                     `json:"slow"`
	Texts       bool                     `json:"texts" doc:"query texts were asked for"`
	Unread      string                   `json:"unread,omitempty" doc:"why nothing was read, when there is still something to do about it"`
}

func slowOf(d database, state string) Slow {
	s := Slow{State: state}
	switch d.engine {
	case "postgres":
		if d.deploying {
			s.Why = underWay
			return s
		}
		// What it was started with can be taken off, whether or not the database answers.
		s.CanTurnOff = d.slow != ""
		switch state {
		case agentops.SlowOn:
			s.CanZero = true
		case agentops.SlowOff:
			s.CanTurnOn = true
			if d.slow != "" {
				s.Why = notRecording
			}
		case agentops.SlowUnavailable:
			s.Why = noSlowPostgres
		}
	case "mysql":
		s.CanZero = state == agentops.SlowOn
		if state == agentops.SlowUnavailable {
			s.Why = noSlowMySQL
		}
	case "mongodb":
		s.Why = noSlowMongo
	}
	return s
}

// read asks the database once.
func (h *Health) read(ctx context.Context, ref string, texts bool) (Out, error) {
	d, err := h.find(ctx, ref)
	if err != nil {
		return Out{}, err
	}
	out := Out{Service: ref, Engine: d.engine, Findings: []Finding{}, Texts: texts}
	switch d.engine {
	case "postgres", "mysql", "redis", "mongodb":
	default:
		out.Unavailable = noClickHouse
		return out, nil
	}
	if d.stopped {
		out.Unread = isStopped
		return out, nil
	}
	if h.isChanging(d.service) {
		out.Unread = beingChanged
		return out, nil
	}
	res, err := h.reading(ctx, d, texts)
	if err != nil {
		// Turning it off needs no answer of the database: the card for that stays.
		var said *actions.UserError
		if d.engine != "postgres" || d.slow == "" && !d.deploying || !errors.As(err, &said) {
			return out, err
		}
		out.Unread, out.Slow = said.Msg, slowOf(d, "")
		return out, nil
	}
	var free *int64
	if h.c.DiskFree != nil {
		if n, err := h.c.DiskFree(); err == nil {
			v := int64(min(n, 1<<62))
			free = &v
		}
	}
	out.ReadAt, out.Reading = time.Now().UTC().Format(time.RFC3339), &res
	out.Findings, out.Slow = Findings(res, free), slowOf(d, res.SlowState)
	return out, nil
}

// reading takes one of the places and reads the database.
func (h *Health) reading(ctx context.Context, d database, texts bool) (agentops.DBHealthResult, error) {
	var res agentops.DBHealthResult
	release, err := h.take(d.service)
	if err != nil {
		return res, err
	}
	defer release()
	a, err := h.access(ctx, d)
	if err != nil {
		return res, err
	}
	args := agentops.DBHealthArgs{Container: a.container, Service: d.service, Engine: d.engine, Admin: a.admin, Password: agentops.Hide(a.password), Texts: texts}
	if args.Check() != nil {
		return res, actions.Conflict("It could not be read: the name of the database's administrator has characters that ServerDock does not sign in with")
	}
	res, err = h.c.Agent.DBHealth(ctx, args)
	return res, said(err)
}

// reset starts the numbers of the slow queries again from zero.
func (h *Health) reset(ctx context.Context, ref string) error {
	d, err := h.find(ctx, ref)
	if err != nil {
		return err
	}
	if d.engine != "postgres" && d.engine != "mysql" {
		return actions.Conflict("the numbers of this database cannot be cleared")
	}
	if h.isChanging(d.service) {
		return actions.Conflict("%s", beingChanged)
	}
	release, err := h.take(d.service)
	if err != nil {
		return err
	}
	defer release()
	a, err := h.access(ctx, d)
	if err != nil {
		return err
	}
	_, err = h.c.Agent.DBSlowQueries(ctx, agentops.DBSlowArgs{Container: a.container, Service: d.service, Engine: d.engine,
		Admin: a.admin, Password: agentops.Hide(a.password), What: agentops.SlowReset})
	return said(err)
}
