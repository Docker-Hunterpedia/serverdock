package deploy

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// This file is the reconciler's watcher (plan 0004 step 10, "Reconciler, events
// and interrupts"): one `events` op on the local session, kept open; the state map
// it keeps current; and the reconnect loop. The rules that touch containers (the
// resync) are in resync.go; the two system-only actions they run are in
// reconcileactions.go.
//
// One goroutine runs the whole reconciler (Run), plus the goroutine that holds the
// events call open while a connection lasts. Everything that handles events or
// resyncs runs on the first one, one thing at a time, so event handling is
// serialised behind a resync by construction. The events callback (which runs on
// the hub session's reader) only records the container id: it never calls Docker,
// never takes a lock that anything else holds across a call.
//
// Lock order: the watcher takes only the route lock (through Routes). The resync
// takes service locks with TryLock, one at a time, and releases each before it
// applies routes.

// ReconcileOps is what the reconciler asks of the agent: *agentops.Client.
type ReconcileOps interface {
	ContainerList(ctx context.Context) (agentops.ListResult, error)
	ContainerInspect(ctx context.Context, id string) (agentops.ContainerState, error)
	ContainerStart(ctx context.Context, id string) error
	ContainerStop(ctx context.Context, id string, grace int) error
	ContainerRemove(ctx context.Context, id string) error
	// VolumeRemove removes the volume of a restore or an upgrade that failed (plan 0042).
	VolumeRemove(ctx context.Context, name string, service int64) error
	HealthCheck(ctx context.Context, a agentops.HealthArgs) (agentops.HealthResult, error)
	Events(ctx context.Context, onReady func(), fn func(agentops.Event) error) error
}

// ActionRunner runs a reconciler action as the system actor: *actions.SystemInvoker.
// Each run is audited (intent, then outcome); a pass that changes nothing runs none.
type ActionRunner interface {
	Invoke(ctx context.Context, name string, raw json.RawMessage, opts actions.Options) (actions.Result, error)
}

// ReconcilerConfig is what the reconciler needs.
type ReconcilerConfig struct {
	// Server, when set, makes this the reconciler of one enrolled server's sync (plan 0031
	// D6): it reads that server's services only and never watches events. Empty is this server.
	Server string
	DB     *store.Store
	Ops    ReconcileOps
	Routes *Routes
	Locks  *ServiceLocks
	// Act runs reconciler.remove_container and reconciler.finish_deploy.
	Act ActionRunner
	// Proxy is false when the embedded proxy is off: the state map is kept, no route
	// is ever applied and the boot gate of Routes stays closed.
	Proxy bool
	// OpenGate is the scheduler's start gate (jobs.Scheduler.OpenGate): called once,
	// after the first resync has finished.
	OpenGate func()
	// PanelUp, if set, is closed once the local agent has loaded the panel; the first
	// connect waits for it (a proxy_apply before the proxy starts would fail).
	PanelUp <-chan struct{}
	// KeepLog is the deploy-log hook (*DeployLogs.Keep): it is called with the deploy
	// and the container id after an orphan has stopped and before it is removed.
	KeepLog func(ctx context.Context, deploy int64, container string) error
	// SweepLogs, if set, runs once in the first resync: it removes the deploy-log
	// directories of services that no longer exist (*DeployLogs.Sweep).
	SweepLogs func(ctx context.Context)
	// ServiceSecrets hides a service's secrets in the text of the container actions'
	// errors (*Secrets.ForService); nil keeps the M3a behaviour. The log an action keeps
	// is redacted by KeepLog (*DeployLogs.Keep) with its own hook.
	ServiceSecrets ServiceSecretsFunc
	// Projects, if set, turns on the orphan-network rule of the full resync: a project
	// network of this install whose project has no row is removed (never forced) by
	// reconciler.remove_network. ProjectLocks must be the Runner's; the resync takes
	// a project's lock with TryLock only and skips a busy project.
	Projects     *ProjectNets
	ProjectLocks *ProjectLocks
	// Box is the master key; with it set ServiceSecrets is required (NewReconciler
	// panics otherwise), so a wiring that forgets the redactor cannot start.
	Box *secretbox.Box
	// OOM, if set, turns the events stream's `oom` events into services.last_oom_at (at
	// most one write per service per minute) and answers the health gate's "did this
	// container run out of memory" (plan 0005 step 10). It must be the Runner's.
	OOM *OOMTracker
	// Engine, if set, reads the engine's version and the host's totals on every
	// successful events (re)connect (plan 0005 step 11). A failed read never fails the
	// resync.
	Engine *Engine
	// OnContainer, if set, is told each container the event handler put in the state
	// map: its service, deploy and Docker state (plan 0011, M8: the "service stopped
	// outside a deploy" alert). It runs on the reconciler's goroutine and must not block.
	OnContainer func(service, deploy int64, state string, live ...alerts.Live)
	// OnStopped, if set, is told a service that is wanted stopped and of which no container
	// was seen running (plan 0052): a "failed to stop" alert has nothing left to say. It must
	// not block.
	OnStopped func(service int64)
	// OnConnected, if set, is called once per successful events connection, right after
	// Engine.Observe, on the reconciler's goroutine under a 5 s context (plan 0023 D6). first
	// is true on the first connection of this process. dockerEnded is true when, since the
	// last connection, a session ended because the events call returned (Docker went away),
	// not because of ServerDock's own routes, queue or drain errors. The agent's own restart
	// (the agent is what ServerDock asks Docker through) can end the call too, so an agent
	// restart alone can set dockerEnded: the watch then records "Docker connection lost and
	// restored", which does not claim that Docker restarted. It never fails the
	// connection and adds no goroutine or timer.
	OnConnected func(ctx context.Context, first, dockerEnded bool)
	Log         *slog.Logger
	// Instance is the install id: the names of the volumes (plan 0042).
	Instance string
	// Hooks are plan 0042's (the Runner's too).
	Hooks *DataHooks
	// Late is the services looked at once more that long after the first resync
	// (InterruptedStops); LateRetry is for a look that found the lock held (3 s).
	Late      map[int64]time.Duration
	LateRetry time.Duration

	// Tunables (zero means the default; tests shorten them).
	BackoffMin time.Duration // 1 s
	BackoffMax time.Duration // 30 s
	Rand       func() float64
	// Since is when this process started: raiseAppSafe only raises deploys that ended
	// after it. Zero means no limit (tests).
	Since time.Time
	// Audit, if set, receives the corrected outcome of a deploy whose commit turned out
	// to have happened (nil: no audit row).
	Audit    audit.Appender
	NewTimer func(d time.Duration) (c <-chan time.Time, stop func() bool)
	// MaxQueued bounds the distinct container ids buffered between two passes (the
	// ones beyond it make the next pass a full resync).
	MaxQueued int
}

// Reconciler is the watcher, the state map's keeper and the resync.
type Reconciler struct {
	cfg ReconcilerConfig

	// Read and written only by the session, which runs on Run's goroutine (plan 0023 D6).
	connected   bool                  // a connection has reached the end of its resync before (OnConnected's first)
	dockerEnded bool                  // sticky: a session ended on the events call returning, until the next OnConnected
	applyErr    error                 // why serverSync could not apply an enrolled server's routes
	ended       func() map[int64]bool // an enrolled server's sync: services settled by a job since it began
	undone      string                // the first change on an enrolled server that was not made (its reconciler is used once)

	retryMu sync.Mutex
	retries map[int64]*helperRetry // services whose helper is stuck (retryLater)

	up      atomic.Bool // the events stream is open and the resync after it has finished
	synced  atomic.Bool // the first resync has finished (never goes back)
	loaded  atomic.Bool // a Load of the state map and the routes has worked since the start (until then the resync retries failed ports)
	first   chan struct{}
	firstMu sync.Once

	q    *eventQueue
	kick chan struct{} // capacity 1: reconnect now (a service action found the routes not ready)

	svcMu   sync.Mutex
	svcWant map[int64]struct{} // services whose per-service resync is requested
	svcWake chan struct{}      // capacity 1
	late    lateLooks
	sites   sitePublisher // missing folders of static sites (static.go)
}

// NewReconciler returns a Reconciler; it panics on a missing dependency (a wiring bug).
func NewReconciler(cfg ReconcilerConfig) *Reconciler {
	if cfg.DB == nil || cfg.Ops == nil || cfg.Routes == nil || cfg.Locks == nil || cfg.Act == nil {
		panic("deploy: NewReconciler needs DB, Ops, Routes, Locks and Act")
	}
	if cfg.Box != nil && cfg.ServiceSecrets == nil {
		panic("deploy: NewReconciler with a Box needs ServiceSecrets")
	}
	if cfg.Projects != nil && cfg.ProjectLocks == nil {
		panic("deploy: NewReconciler with Projects needs the Runner's ProjectLocks")
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.LateRetry == 0 {
		cfg.LateRetry = lateRetry
	}
	if cfg.BackoffMin == 0 {
		cfg.BackoffMin = time.Second
	}
	if cfg.BackoffMax == 0 {
		cfg.BackoffMax = 30 * time.Second
	}
	if cfg.Rand == nil {
		cfg.Rand = rand.Float64
	}
	if cfg.MaxQueued == 0 {
		cfg.MaxQueued = 4096
	}
	if cfg.NewTimer == nil {
		cfg.NewTimer = func(d time.Duration) (<-chan time.Time, func() bool) {
			t := time.NewTimer(d)
			return t.C, t.Stop
		}
	}
	return &Reconciler{cfg: cfg, first: make(chan struct{}), q: newEventQueue(cfg.MaxQueued), kick: make(chan struct{}, 1),
		svcWant: map[int64]struct{}{}, svcWake: make(chan struct{}, 1)}
}

// Synced is closed once the first resync has finished.
func (rc *Reconciler) Synced() <-chan struct{} { return rc.first }

// Up reports whether the events stream is open and its resync has finished.
func (rc *Reconciler) Up() bool { return rc.up.Load() }

// EnsureSynced asks for a reconnect now (when the first resync has not finished,
// for instance because Docker was down at start) and waits for it, or for ctx. It
// is the Booter's Sync: the Booter no longer lists containers itself.
func (rc *Reconciler) EnsureSynced(ctx context.Context) error {
	if rc.synced.Load() {
		return nil
	}
	rc.Kick()
	select {
	case <-rc.first:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("the container list has not finished: %w", context.Cause(ctx))
	}
}

// ResyncService asks for the per-service resync of service (a job for it finished).
// It never blocks and never waits for anything; the reconciler's own goroutine runs
// it, after whatever it is doing, and a request made during a resync or while the
// stream is down is kept (the set is bounded) and runs once the connection is up
// again: the full resync does not make it redundant, because the job may have ended
// after that resync listed the containers.
func (rc *Reconciler) ResyncService(service int64) {
	if service < 1 {
		return
	}
	rc.svcMu.Lock()
	if len(rc.svcWant) < 4096 {
		rc.svcWant[service] = struct{}{}
	}
	rc.svcMu.Unlock()
	select {
	case rc.svcWake <- struct{}{}:
	default:
	}
}

func (rc *Reconciler) takeServices() []int64 {
	rc.svcMu.Lock()
	defer rc.svcMu.Unlock()
	out := make([]int64, 0, len(rc.svcWant))
	for s := range rc.svcWant {
		out = append(out, s)
	}
	clear(rc.svcWant)
	return out
}

// The states a service shows (derived on read; plan 0004 "In-memory state").
const (
	ServiceRunning    = "running"    // ●
	ServiceRestarting = "restarting" // the warning icon in the web panel
	ServiceExited     = "exited"     // the error icon in the web panel
	ServiceMissing    = "missing"    // ◆ the active container is gone
	ServiceUnknown    = "unknown"    // ◌
	ServiceNone       = ""           // no live version
)

// ServiceState is the state of a service whose active deploy is activeDeploy,
// derived from the state map. It is used by the reconciler's tests only: the API
// derives the same words in svcDeps.state (services.go), which also checks the
// deploy's address, so keep the two in step. It is unknown (◌) while the events stream is down,
// until the first resync has finished, and while an operation for the service ended
// in a docker or timeout error (until the next successful operation or event for
// it; no timer).
func (rc *Reconciler) ServiceState(service, activeDeploy int64) string {
	if !rc.up.Load() || !rc.synced.Load() || rc.cfg.Routes.State().Unknown(service) {
		return ServiceUnknown
	}
	if activeDeploy < 1 {
		return ServiceNone
	}
	state := ServiceMissing
	for _, c := range rc.cfg.Routes.State().snapshot() {
		if c.Service != service || c.Deploy != activeDeploy {
			continue
		}
		switch c.State {
		case StateRunning:
			return ServiceRunning
		case StateRestarting:
			state = ServiceRestarting
		default:
			if state == ServiceMissing {
				state = ServiceExited
			}
		}
	}
	return state
}

// ServiceOfJob is the service a job works on (its lock key is "service:<id>"), 0 if
// it has none.
func ServiceOfJob(j jobs.Job) int64 {
	var id int64
	if _, err := fmt.Sscanf(j.LockKey, "service:%d", &id); err != nil || id < 1 {
		return 0
	}
	return id
}

var (
	errRoutesNotApplied = errors.New("the app routes were not applied after the resync")
	errTooManyEvents    = errors.New("too many events during the resync")
)

// Kick asks for a reconnect now instead of waiting out the back-off (a service action
// found the routes not ready, for instance because Docker was down at start). It never
// blocks and does nothing while the stream is up.
func (rc *Reconciler) Kick() {
	if rc.up.Load() {
		return
	}
	select {
	case rc.kick <- struct{}{}:
	default:
	}
}

// ---- the event queue ----

// eventQueue holds the container ids that had an event since the last pass. It is
// the only thing the events callback touches: a short mutex and a non-blocking
// wake-up, so the hub session's reader is never held up by Docker.
type eventQueue struct {
	mu       sync.Mutex
	ids      map[string]int64 // container id -> service from the event's label (0 if unknown)
	order    []string
	overflow bool // more distinct ids than the bound: the next pass is a full resync
	max      int
	wake     chan struct{}
}

func newEventQueue(max int) *eventQueue {
	return &eventQueue{ids: map[string]int64{}, max: max, wake: make(chan struct{}, 1)}
}

// onEvent is the events callback: the oom bookkeeping (a mutex and two maps, nothing
// that waits), then the queue.
func (rc *Reconciler) onEvent(e agentops.Event) error {
	rc.cfg.OOM.Note(e)
	return rc.q.add(e)
}

func (q *eventQueue) add(e agentops.Event) error {
	svc, _ := strconv.ParseInt(e.Service, 10, 64)
	q.mu.Lock()
	if _, ok := q.ids[e.ID]; ok {
		if svc > 0 {
			q.ids[e.ID] = svc
		}
	} else if len(q.ids) >= q.max {
		q.overflow = true
	} else {
		q.ids[e.ID] = svc
		q.order = append(q.order, e.ID)
	}
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return nil
}

type queued struct {
	id  string
	svc int64
}

// take returns the buffered ids in arrival order and empties the queue.
func (q *eventQueue) take() (ids []queued, overflow bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, id := range q.order {
		ids = append(ids, queued{id, q.ids[id]})
	}
	overflow = q.overflow
	q.order, q.overflow = nil, false
	if len(q.ids) > 256 {
		q.ids = map[string]int64{} // a map that grew keeps its buckets: start small again
	} else {
		clear(q.ids)
	}
	return ids, overflow
}

func (q *eventQueue) reset() { q.take() }

// ---- the loop ----

// Run is the watcher: connect, resync, handle events, and when the stream ends
// reconnect after a jittered back-off (1 s up to 30 s). The back-off timer exists
// only while the stream is down. It returns when ctx ends, after the events call
// has been joined.
func (rc *Reconciler) Run(ctx context.Context) {
	defer rc.stopLate()
	if rc.cfg.PanelUp != nil {
		select {
		case <-rc.cfg.PanelUp:
		case <-ctx.Done():
			return
		}
	}
	delay := rc.cfg.BackoffMin
	for ctx.Err() == nil {
		reached, err := rc.session(ctx)
		rc.up.Store(false)
		if ctx.Err() != nil {
			return
		}
		if reached {
			delay = rc.cfg.BackoffMin // the stream was up and resynced: the climb starts again
		}
		if err != nil {
			rc.cfg.Log.Warn("the Docker event stream ended; reconnecting", "err", err.Error(), "in", delay.String())
		}
		wait := time.Duration(float64(delay) * (0.5 + 0.5*rc.cfg.Rand())) // jitter: half to all of the step
		delay = min(delay*2, rc.cfg.BackoffMax)
		c, stop := rc.cfg.NewTimer(wait)
		select {
		case <-c:
		case <-rc.kick:
			delay = rc.cfg.BackoffMin
			stop()
		case <-ctx.Done():
			stop()
			return
		}
	}
}

// session is one connection: open the events stream, resync, then handle events and
// per-service requests until the stream ends or ctx does.
func (rc *Reconciler) session(ctx context.Context) (reached bool, err error) {
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	rc.q.reset()
	opened := make(chan struct{})
	done := make(chan error, 1)
	var once sync.Once
	go func() {
		done <- rc.cfg.Ops.Events(cctx, func() { once.Do(func() { close(opened) }) }, rc.onEvent)
	}()
	join := func() { cancel(); <-done }

	// Events first, then the list: whatever happens during the list is buffered by
	// container id and looked at again afterwards.
	select {
	case <-opened:
	case err := <-done:
		rc.dockerEnded = true
		if err == nil {
			err = errors.New("the event stream closed before it opened")
		}
		return false, err
	case <-ctx.Done():
		join()
		return false, ctx.Err()
	}
	first := !rc.loaded.Load()
	markSynced := func() {
		rc.synced.Store(true)
		rc.firstMu.Do(func() {
			close(rc.first)
			if rc.cfg.OpenGate != nil {
				rc.cfg.OpenGate()
			}
		})
	}
	// The start gate opens as soon as the state is loaded and the routes are applied;
	// the slow half of the resync (removals, starts) follows and delays nothing.
	applied, err := rc.fullResync(cctx, first, markSynced)
	if err != nil {
		join()
		return false, err
	}
	if !applied {
		// The routes were not applied (or the buffered events overflowed): end the
		// connection so that the back-off retries (it climbs: never a hot loop).
		join()
		return false, errRoutesNotApplied
	}
	rc.armLate()
	// Events buffered during the list and the rules: re-inspect them one by one.
	if err := rc.drain(cctx); err != nil {
		join()
		return false, err
	}
	rc.up.Store(true)
	// The engine's version and the host's totals, read once per connection, AFTER the first
	// resync: the start gate and the routes never wait for it. A failure is logged by
	// Observe and never fails this connection (Facts and Status read again on demand).
	rc.cfg.Engine.Observe(cctx)
	first, ended := !rc.connected, rc.dockerEnded
	rc.connected, rc.dockerEnded = true, false
	if rc.cfg.OnConnected != nil {
		hctx, stop := context.WithTimeout(cctx, 5*time.Second)
		rc.cfg.OnConnected(hctx, first, ended)
		stop()
	}
	for {
		select {
		case <-rc.q.wake:
			if err := rc.drain(cctx); err != nil {
				join()
				return true, err
			}
		case <-rc.svcWake:
			for _, s := range rc.takeServices() {
				if err := rc.serviceResync(cctx, s); err != nil {
					join()
					return true, err
				}
			}
		case err := <-done:
			rc.dockerEnded = true
			if err == nil {
				err = errors.New("the event stream ended")
			}
			return true, err
		case <-ctx.Done():
			join()
			return true, ctx.Err()
		}
	}
}

// drain handles every buffered id, serially. More than the queue's bound means a
// full resync instead. An error other than a container that is gone ends the
// connection (the state is then unknown until the reconnect's resync).
func (rc *Reconciler) drain(ctx context.Context) error {
	// An oom event decided its write in the callback; it is written here, on the one
	// goroutine that handles events.
	rc.cfg.OOM.Flush(ctx, rc.cfg.DB, rc.cfg.Log)
	for ctx.Err() == nil {
		ids, overflow := rc.q.take()
		if overflow {
			applied, err := rc.fullResync(ctx, false, nil)
			if err != nil {
				return err
			}
			if !applied {
				return errRoutesNotApplied // the back-off retries
			}
			continue
		}
		if len(ids) == 0 {
			return nil
		}
		for _, e := range ids {
			if err := rc.handle(ctx, e); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

// drainIDs handles the buffered ids (not a full resync): the part of drain that a
// resync runs between its apply and its removals. It reports an overflow instead of
// acting on it.
func (rc *Reconciler) drainIDs(ctx context.Context) (overflow bool, err error) {
	ids, overflow := rc.q.take()
	if overflow {
		return true, nil
	}
	for _, e := range ids {
		if err := rc.handle(ctx, e); err != nil {
			return false, err
		}
	}
	return false, nil
}

// handle is the event handler: inspect the container (never trust event order) and
// update the state map and the routes. It takes no service lock, only the route
// lock (inside Routes); TestWatcherTakesOnlyTheRouteLock keeps it that way.
func (rc *Reconciler) handle(ctx context.Context, e queued) error {
	st, err := rc.cfg.Ops.ContainerInspect(ctx, e.id)
	switch {
	case agentops.IsCode(err, agent.CodeNotFound):
		rc.routeErr(rc.cfg.Routes.RemoveContainer(ctx, e.id))
		if e.svc > 0 {
			rc.cfg.Routes.State().ClearUnknown(e.svc)
		}
		return nil
	case err != nil:
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e.svc > 0 {
			rc.cfg.Routes.State().MarkUnknown(e.svc)
		}
		return fmt.Errorf("inspecting a container after an event: %w", err)
	}
	c, ok := ContainerFromInspect(st)
	if !ok { // not ours to route to
		rc.routeErr(rc.cfg.Routes.RemoveContainer(ctx, e.id))
		return nil
	}
	rc.routeErr(rc.cfg.Routes.SetContainer(ctx, c))
	rc.cfg.Routes.State().ClearUnknown(c.Service)
	rc.tellContainer(ctx, c)
	return nil
}

// tellContainer hands a container event to OnContainer; for a version with several containers
// also how all of them are, from the state map. Nothing is told when that cannot be read: one
// container's word must not stand for all.
func (rc *Reconciler) tellContainer(ctx context.Context, c Container) {
	if rc.cfg.OnContainer == nil {
		return
	}
	wanted, err := versionInstances(ctx, rc.cfg.DB.R, c.Deploy)
	if err != nil {
		rc.cfg.Log.Warn("the containers of a version could not be read; no alert is decided for this event", "deploy", c.Deploy, "err", err.Error())
		return
	}
	if len(wanted) < 2 {
		rc.cfg.OnContainer(c.Service, c.Deploy, c.State)
		return
	}
	live := alerts.Live{Wanted: len(wanted)}
	for _, i := range instanceStatuses(rc.cfg.Routes.State().snapshot(), c.Service, c.Deploy, wanted) {
		switch i.State {
		case ServiceRunning:
			if i.Process == mainProcess {
				live.MainRunning++
			}
			continue
		case ServiceRestarting:
			live.Restarting++
		}
		live.Down = append(live.Down, i.Name)
	}
	rc.cfg.OnContainer(c.Service, c.Deploy, c.State, live)
}

// leftOpen notes a change that was not made.
func (rc *Reconciler) leftOpen(what string) {
	rc.retryMu.Lock() // containers are removed several at a time
	defer rc.retryMu.Unlock()
	rc.undone = cmp.Or(rc.undone, what)
}

// routeErr logs a route apply error that is not "not yet": Routes marks itself stale
// and the next apply sends again, so an event never needs to retry by itself.
func (rc *Reconciler) routeErr(err error) {
	if err != nil && !errors.Is(err, ErrRoutesNotReady) {
		rc.cfg.Log.Warn("the app routes could not be applied after a container event", "err", err.Error())
	}
}
