package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
)

// Public ports (plan 0043, D): what the routes send to the forwarder. The actions are in
// portactions.go.

// forward is one saved port forward that may be opened.
type forward struct {
	id       int64
	database bool
}

// forwardsToOpen lists the forwards that may be open. A held one (since a state restore,
// until an admin confirms it) is never among them. An error means none may be opened.
func forwardsToOpen(ctx context.Context, q queryer) ([]forward, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, mode <> 'plain' FROM port_forwards WHERE held = 0 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []forward
	for rows.Next() {
		var f forward
		if err := rows.Scan(&f.id, &f.database); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// DatabaseAccessOpen reports whether any database of this server may be reached from
// outside. The local agent asks before it starts a container made with raw sockets.
func DatabaseAccessOpen(ctx context.Context, db *sql.DB) (bool, error) {
	list, err := forwardsToOpen(ctx, db)
	if err != nil || slices.ContainsFunc(list, func(f forward) bool { return f.database }) {
		return err == nil, err
	}
	// A port that was removed and is not yet confirmed closed counts as open.
	var closing bool
	err = db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM meta WHERE key LIKE ?)`, closingPrefix+"%").Scan(&closing)
	return closing, err
}

// PortsAgent is what opens the public ports of this server: *agentops.Client.
type PortsAgent interface {
	PortsApply(ctx context.Context, forwards []agentops.PortForward, retry bool) ([]agentops.PortStatus, error)
	PortsRead(ctx context.Context) ([]agentops.PortTrace, error)
}

// PortAlerts is where the routes say that a port needs a person: *alerts.Engine.
type PortAlerts interface {
	Raise(alerts.Alert)
	Resolve(key string)
}

const (
	// portSendBound bounds one ports_apply inside an apply of the routes: a hanging Docker
	// behind one app's port must not use up another app's deploy.
	portSendBound = 5 * time.Second
	// While a change is unconfirmed it is sent again, waiting twice as long each time.
	portRetryFirst = 5 * time.Second
	portRetryMost  = 5 * time.Minute
)

// portsState is what one server's routes keep about its forwarder. A nil func is "there is
// nothing to send, and so nothing left to close". All but agent, mu and problems is under
// the route lock.
type portsState struct {
	before, after func(context.Context) error
	confirm       func(context.Context, int64) error

	agent   PortsAgent
	sent    []agentops.PortForward // the list the agent last confirmed
	unsure  []agentops.PortForward // what sends without an answer named since
	unknown bool                   // send again: the agent may not hold sent
	resend  bool                   // a target was refused, or what may connect changed
	told    bool                   // PortsSent was called once
	retry   bool                   // the next send binds the failed ports again

	bound, first time.Duration // tests shorten them
	wait         time.Duration
	timer        *time.Timer
	stopped      bool
	alerted      bool
	again        atomic.Bool // a resend was asked for; set without the route lock
	queued       atomic.Bool // a sync waits for the route lock

	db databasePorts

	mu         sync.Mutex // guards problems: Needs attention must not wait for an apply
	problems   []PortProblem
	dbProblems []PortProblem
	raw        map[int64][]int64 // database ports kept closed by raw sockets, and by whom
}

// PortProblem is a public port that needs a person. Port 0: a change is not confirmed.
type PortProblem struct {
	Proto    string
	Port     int
	Service  int64
	App      string // "<project>/<service>"
	Reason   string
	Database bool // a database's port
	// Unchecked: the port is closed because the database could not be checked.
	Unchecked bool
}

// PortProblems are the ports that could not be opened, or one entry for a change the
// server has not confirmed.
func (r *Routes) PortProblems() []PortProblem {
	r.ports.mu.Lock()
	defer r.ports.mu.Unlock()
	return slices.Concat(r.ports.problems, r.ports.dbProblems)
}

func (r *Routes) setPortProblems(p []PortProblem) {
	r.ports.mu.Lock()
	defer r.ports.mu.Unlock()
	r.ports.problems = p
}

// portsBefore runs before a proxy_apply, under the route lock: forwards that are gone or
// have no target are closed first. portsAfter sends the full list after it.
func (r *Routes) portsBefore(ctx context.Context) error {
	if r.ports.before == nil {
		return nil
	}
	return r.ports.before(ctx)
}

func (r *Routes) portsAfter(ctx context.Context) error {
	if r.ports.after == nil {
		return nil
	}
	return r.ports.after(ctx)
}

// portsConfirm returns nil only when the agent's forwards no longer name a container of
// the service other than the one its routes now point at, so the previous one may be
// stopped or removed. A service without a forward always confirms.
func (r *Routes) portsConfirm(ctx context.Context, service int64) error {
	if r.ports.confirm == nil {
		return nil
	}
	return r.ports.confirm(ctx, service)
}

// enablePorts makes these routes send the public ports to a.
func (r *Routes) enablePorts(a PortsAgent) {
	r.ports.agent, r.ports.bound, r.ports.first = a, portSendBound, portRetryFirst
	r.ports.db.state, r.ports.db.holds = map[int64]*dbState{}, map[int64]int{}
	r.ports.db.ctx, r.ports.db.stop = context.WithCancel(context.Background())
	bounded := func(f func(context.Context) error) func(context.Context) error {
		return func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, r.ports.bound)
			defer cancel()
			return f(ctx)
		}
	}
	r.ports.before, r.ports.after, r.ports.confirm = bounded(r.closeForwards), bounded(r.sendForwards), r.confirmForwards
}

func samePort(a agentops.PortForward) func(agentops.PortForward) bool {
	return func(b agentops.PortForward) bool { return a.Proto == b.Proto && a.Port == b.Port }
}

// closeForwards closes what is gone or has no target any more, and takes who may connect
// from the new list. It opens nothing and moves no target whose container still runs: a
// port must be free before the proxy takes it, and a port that stays is never closed for
// the length of an apply. The old container is stopped only after portsConfirm.
func (r *Routes) closeForwards(ctx context.Context) error {
	if len(r.ports.sent) == 0 && !r.ports.unknown {
		return nil
	}
	want, _, _, err := r.buildForwards(ctx)
	if err != nil {
		return err
	}
	containers := r.state.snapshot()
	keep := []agentops.PortForward{}
	for _, old := range r.ports.sent {
		i := slices.IndexFunc(want, samePort(old))
		if i < 0 || want[i].Service != old.Service {
			continue
		}
		f := want[i]
		switch {
		case f.Target == "":
		case f.Mode != "": // a database port goes only where buildForwards says
		case old.Target == "":
			f.Target = ""
		case runsAt(containers, old.Service, old.Target):
			f.Target = old.Target
		}
		keep = append(keep, f)
	}
	// An answer that was lost may have opened a port that sent does not name.
	if !r.ports.unknown && slices.EqualFunc(keep, r.ports.sent, sameForward) {
		return nil
	}
	return r.applyForwards(ctx, keep, false)
}

// runsAt reports whether a container of service runs at the address of target.
func runsAt(containers []Container, service int64, target string) bool {
	host, _, err := net.SplitHostPort(target)
	return err == nil && slices.ContainsFunc(containers, func(c Container) bool {
		return c.Service == service && c.IP == host && c.State == StateRunning
	})
}

// sendForwards makes the agent's ports the ones the database and the containers say.
func (r *Routes) sendForwards(ctx context.Context) error {
	want, _, needs, err := r.buildForwards(ctx)
	if err != nil {
		return err
	}
	if r.ports.again.Swap(false) {
		r.ports.resend = true // cleared by the send that is confirmed
	}
	again := r.ports.unknown || r.ports.resend || r.ports.retry && len(r.PortProblems()) > 0
	if again || !slices.EqualFunc(want, r.ports.sent, sameForward) {
		if err := r.applyForwards(ctx, want, r.ports.retry); err != nil {
			return err
		}
	}
	r.lookAtDatabases(want, needs)
	// Also when there was nothing to send: the first time says that the ports are as saved.
	if !r.ports.told {
		r.portsSent()
	}
	return nil
}

func (r *Routes) portsSent() {
	r.ports.told = true
	if r.PortsSent != nil {
		r.PortsSent()
	}
}

func sameForward(a, b agentops.PortForward) bool {
	return a.Proto == b.Proto && a.Port == b.Port && a.Service == b.Service && a.Target == b.Target &&
		a.Public == b.Public && slices.Equal(a.Allow, b.Allow) &&
		a.Mode == b.Mode && slices.Equal(a.Names, b.Names) && a.Container == b.Container && a.StartedAt == b.StartedAt
}

// narrows reports whether list closes, or lets fewer connect to, a port the agent may
// hold open.
func (r *Routes) narrows(list []agentops.PortForward) bool {
	return slices.ContainsFunc(slices.Concat(r.ports.sent, r.ports.unsure), func(old agentops.PortForward) bool {
		if old.Target == "" {
			return false
		}
		i := slices.IndexFunc(list, samePort(old))
		if i < 0 || list[i].Target == "" {
			return true
		}
		now := list[i]
		return !now.Public && (old.Public || slices.ContainsFunc(old.Allow, func(a string) bool { return !slices.Contains(now.Allow, a) }))
	})
}

// PortUnconfirmedKey is the alert of a close or narrowing without an answer. A start of
// ServerDock resolves it: no port is open then.
const PortUnconfirmedKey = alerts.KindPortUnconfirmed + ":this-server"

func (r *Routes) applyForwards(ctx context.Context, list []agentops.PortForward, retry bool) error {
	got, err := r.ports.agent.PortsApply(ctx, list, retry)
	if err != nil {
		// A send that was called off says nothing about the agent: the server is stopping,
		// or whoever asked gave up. The retry asks again.
		calledOff := errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled)
		if !calledOff && r.narrows(list) && !r.ports.alerted && r.PortAlerts != nil {
			r.ports.alerted = true
			r.PortAlerts.Raise(alerts.Alert{Key: PortUnconfirmedKey, Kind: alerts.KindPortUnconfirmed,
				Title:  "A public port may still be open",
				Detail: "A public port was to be closed or limited to fewer addresses, and the server has not confirmed it. It is tried again; see the ports of your apps."})
		}
		r.ports.unknown = true
		for _, f := range list {
			if !slices.ContainsFunc(r.ports.unsure, func(x agentops.PortForward) bool { return sameForward(x, f) }) {
				r.ports.unsure = append(r.ports.unsure, f)
			}
		}
		r.setPortProblems([]PortProblem{{Reason: "a change of the public ports is not confirmed by the server"}})
		r.armPortRetry()
		return fmt.Errorf("applying the public ports: %w", err)
	}
	r.ports.sent, r.ports.unsure, r.ports.unknown, r.ports.resend, r.ports.wait = list, nil, false, false, 0
	r.portsSent()
	if r.ports.timer != nil {
		r.ports.timer.Stop()
		r.ports.timer = nil
	}
	if r.ports.alerted {
		r.ports.alerted = false
		r.PortAlerts.Resolve(PortUnconfirmedKey)
	}
	var problems []PortProblem
	raw := map[int64][]int64{}
	for i, s := range got {
		if len(s.RawServices) > 0 && i < len(list) {
			raw[list[i].Service] = s.RawServices
		}
		if s.State == agentops.PortRefused {
			r.ports.resend = true // tried again at the next apply
		}
		if (s.State == agentops.PortFailed || s.State == agentops.PortRefused) && i < len(list) {
			p := PortProblem{Proto: s.Proto, Port: s.Port, Service: list[i].Service, Database: list[i].Mode != "", Reason: s.Error}
			// Without the name the line still tells the port.
			_ = r.db.R.QueryRowContext(ctx, `SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, p.Service).Scan(&p.App)
			problems = append(problems, p)
		}
	}
	r.setPortProblems(problems)
	r.ports.mu.Lock()
	r.ports.raw = raw
	r.ports.mu.Unlock()
	return nil
}

// armPortRetry runs only while a change is unconfirmed: nothing waits otherwise.
func (r *Routes) armPortRetry() {
	if r.ports.timer != nil || r.ports.stopped {
		return
	}
	r.ports.wait = min(max(2*r.ports.wait, r.ports.first), portRetryMost)
	r.ports.timer = time.AfterFunc(r.ports.wait, r.retryPorts)
}

func (r *Routes) retryPorts() {
	// Without a bound: giving up would leave the timer set, and no retry would follow.
	ctx := context.Background()
	if err := r.acquire(ctx); err != nil {
		return
	}
	defer r.release()
	r.ports.timer = nil
	if r.ports.stopped || !r.ports.unknown {
		return
	}
	bctx, done := context.WithTimeout(ctx, r.ports.bound)
	defer done()
	if err := r.syncForwards(bctx, false); err != nil {
		r.log.Warn("the public ports are still not confirmed", "err", err.Error())
	}
	if r.ports.unknown {
		r.armPortRetry()
	}
}

// StopPorts ends the retries, for a server that stops.
func (r *Routes) StopPorts() {
	if r.ports.db.stop != nil {
		r.ports.db.stop()
		defer r.ports.db.wg.Wait() // after the lock is free
	}
	r.lock <- struct{}{}
	defer r.release()
	for service := range r.ports.db.state {
		r.dropDBState(service)
	}
	r.ports.stopped = true
	if r.ports.timer != nil {
		r.ports.timer.Stop()
		r.ports.timer = nil
	}
}

// ResendPorts sends the list again: a container network was made, and the agent reads
// which addresses may never connect at each send.
func (r *Routes) ResendPorts(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, portSendBound)
	defer cancel()
	// Noted first: with the lock busy, the next send makes it.
	r.ports.again.Store(true)
	if r.ports.agent == nil || r.acquire(ctx) != nil {
		return
	}
	defer r.release()
	if len(r.ports.sent) == 0 && !r.ports.unknown {
		return
	}
	if err := r.syncForwards(ctx, false); err != nil {
		r.log.Warn("the public ports could not be sent again", "err", err.Error())
	}
}

func (r *Routes) confirmForwards(ctx context.Context, service int64) error {
	if err := r.acquire(ctx); err != nil {
		return err
	}
	defer r.release()
	// Nothing was ever sent, so nothing is open, listed containers or not (a server
	// without the proxy never lists them for its routes).
	if len(r.ports.sent) == 0 && !r.ports.unknown && !r.state.Ready() {
		return nil
	}
	named := slices.ContainsFunc(slices.Concat(r.ports.sent, r.ports.unsure), func(f agentops.PortForward) bool { return f.Service == service && f.Target != "" })
	if !named {
		var has bool
		if err := r.db.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM port_forwards WHERE service_id = ?)`, service).Scan(&has); err != nil || !has {
			return err
		}
	}
	return r.syncForwards(ctx, false)
}

// SyncPorts sends the public ports now and reports whether the agent confirmed them; retry
// also tries the ports again that could not be bound.
func (r *Routes) SyncPorts(ctx context.Context, retry bool) error {
	if r.ports.agent == nil {
		return errNoPorts
	}
	if err := r.acquire(ctx); err != nil {
		r.queueSync()
		return err
	}
	defer r.release()
	// The lock is not held for longer than inside an apply: a send without an answer is
	// tried again by itself.
	ctx, cancel := context.WithTimeout(ctx, r.ports.bound)
	defer cancel()
	return r.syncForwards(ctx, retry)
}

// queueSync makes a sync that could not get the route lock once the lock is free: what
// was saved, a close too, must not wait for the next change of some route. One waits at a
// time, and Needs attention shows the change as unconfirmed meanwhile. It always binds the
// failed ports again: that also serves a caller who asked for it while another waited, and
// clears the line where nothing is left to send.
func (r *Routes) queueSync() {
	r.ports.mu.Lock()
	if !slices.ContainsFunc(r.ports.problems, func(p PortProblem) bool { return p.Port == 0 }) {
		r.ports.problems = append(r.ports.problems, PortProblem{Reason: "a change of the public ports is not confirmed by the server"})
	}
	r.ports.mu.Unlock()
	if !r.ports.queued.CompareAndSwap(false, true) {
		return
	}
	go func() {
		if r.acquire(context.Background()) != nil {
			return
		}
		defer r.release()
		// From here a new failure to get the lock queues again.
		r.ports.queued.Store(false)
		if r.ports.stopped {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), r.ports.bound)
		defer cancel()
		if err := r.syncForwards(ctx, true); err != nil {
			r.log.Warn("the public ports are still not confirmed", "err", err.Error())
		}
		if r.ports.unknown {
			r.armPortRetry()
		}
	}()
}

var errNoPorts = errors.New("public ports are not available here")

// syncForwards is closeForwards and sendForwards outside an apply. The route lock is held.
func (r *Routes) syncForwards(ctx context.Context, retry bool) error {
	if !r.state.Ready() {
		return ErrRoutesNotReady // nothing has been sent: the ports are closed
	}
	replicas, err := replicaAddrs(ctx, r.db.R)
	if err != nil {
		return err
	}
	r.replicas = replicas
	if err := r.closeForwards(ctx); err != nil {
		return err
	}
	r.ports.retry = retry
	defer func() { r.ports.retry = false }()
	return r.sendForwards(ctx)
}

// buildForwards is the complete list for the agent, in a stable order, and for each closed
// port why it has no target. A forward has a target only while the version its app serves
// has a running container. The route lock is held and r.replicas is loaded.
func (r *Routes) buildForwards(ctx context.Context) ([]agentops.PortForward, map[portName]string, []dbNeed, error) {
	rows, err := r.db.R.QueryContext(ctx, `
		SELECT f.proto, f.public_port, f.container_port, f.allow_json, f.public, s.id,
		       s.public_port IS NOT NULL OR EXISTS (SELECT 1 FROM domains x WHERE x.service_id = s.id),
		       COALESCE(s.container_port, 0),
		       COALESCE(CASE WHEN json_valid(d.snapshot_json) THEN json_extract(d.snapshot_json, '$.container_port') END, 0),
		       COALESCE(s.active_deploy_id, 0), COALESCE(d.ip, ''), f.mode, f.names_json, s.database_open, p.name || '/' || s.name
		FROM port_forwards f JOIN services s ON s.id = f.service_id JOIN projects p ON p.id = s.project_id
		LEFT JOIN deploys d ON d.id = s.active_deploy_id
		WHERE f.held = 0 AND p.server_name IS NULL ORDER BY f.proto, f.public_port`)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("reading the public ports: %w", err)
	}
	defer rows.Close()
	containers := r.state.snapshot()
	list, why := []agentops.PortForward{}, map[portName]string{}
	var needs []dbNeed
	for rows.Next() {
		var f agentops.PortForward
		var port, saved, live int
		var deploy int64
		var allow, ip string
		var web, acceptsWrong bool
		var mode, names, ref string
		if err := rows.Scan(&f.Proto, &f.Port, &port, &allow, &f.Public, &f.Service, &web, &saved, &live, &deploy, &ip, &mode, &names, &acceptsWrong, &ref); err != nil {
			return nil, nil, nil, err
		}
		if err := json.Unmarshal([]byte(allow), &f.Allow); err != nil {
			return nil, nil, nil, fmt.Errorf("reading the public ports: %w", err)
		}
		if mode != "plain" {
			f.Mode = agentops.PortModeTLS
			if mode == agentops.PortModePostgres || mode == agentops.PortModeMySQL {
				f.Mode = mode
			}
			if err := json.Unmarshal([]byte(names), &f.Names); err != nil {
				return nil, nil, nil, fmt.Errorf("reading the public ports: %w", err)
			}
		}
		name := portName{f.Proto, f.Port}
		switched := 0
		reason := "the app has no running container"
		if o, ok := r.overrideOf(f.Service); ok {
			switch o.Kind {
			case OverrideMaintenance, OverrideNotRunning:
				deploy, reason = 0, "the app is being deployed or removed"
			case OverrideUpstream:
				deploy, ip, switched = o.Deploy, o.IP, o.Port
			}
		}
		switch {
		case f.Mode != "":
			a := r.firstRunning(containers, f.Service, deploy, ip, "")
			i := slices.IndexFunc(containers, func(c Container) bool {
				return c.Service == f.Service && c.Deploy == deploy && c.IP == a && c.State == StateRunning
			})
			found := a != "" && i >= 0
			var c Container
			if found {
				c = containers[i]
			}
			closed, need := r.dbTarget(&f, c, found, acceptsWrong, ref)
			if need != nil {
				need.addr = net.JoinHostPort(a, strconv.Itoa(port))
				needs = append(needs, *need)
			}
			switch {
			case f.Container != "":
				f.Target = net.JoinHostPort(a, strconv.Itoa(port))
			case closed != "":
				why[name] = closed
			default:
				why[name] = reason
			}
		// A forward to the web port would go around the logins and protection of the app.
		// A rollback or a saved change can make it one: it is checked at each send.
		case f.Proto == "tcp" && web && (port == saved || port == live || port == switched):
			why[name] = "it is the app's web port now, which is only reached through its domain or public port"
		default:
			if a := r.firstRunning(containers, f.Service, deploy, ip, r.currentHost(name)); a != "" {
				f.Target = net.JoinHostPort(a, strconv.Itoa(port))
			} else {
				why[name] = reason
			}
		}
		list = append(list, f)
	}
	return list, why, needs, rows.Err()
}

type portName struct {
	proto string
	port  int
}

// currentHost is the address the port goes to now, "" for none.
func (r *Routes) currentHost(name portName) string {
	for _, f := range r.ports.sent {
		if f.Proto == name.proto && f.Port == name.port {
			host, _, _ := net.SplitHostPort(f.Target)
			return host
		}
	}
	return ""
}

// firstRunning is the address of a running main container of deploy, "" for none: the one
// the port goes to now while it runs, so that a port moves only when its own copy goes or
// rests, else the first.
func (r *Routes) firstRunning(containers []Container, service, deploy int64, ip, current string) string {
	if deploy <= 0 {
		return ""
	}
	ips := r.replicas[deploy]
	if len(ips) < 2 {
		ips = []string{ip}
	}
	runs := func(a string) bool { return ownContainerIn(containers, service, deploy, a, StateRunning) }
	if slices.Contains(ips, current) && runs(current) {
		return current
	}
	if i := slices.IndexFunc(ips, runs); i >= 0 {
		return ips[i]
	}
	return ""
}
