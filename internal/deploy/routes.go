package deploy

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// This file is the control plane's side of the app routes (plan 0004, "App
// routes in the embedded Caddy"): the minimal in-memory state map, the route
// overrides, and Routes.ApplyRoutes, the only code that sends proxy_apply.
//
// Where the later steps hook in:
//   - step 7 (services.set_public_port, services.create) and step 9
//     (services.delete): the DB write is the mutate function of ApplyRoutes;
//   - step 8b/9 (runner switch, commit, failure re-apply, stop-first
//     maintenance): SetOverride and ClearOverride, then the commit's own DB
//     transaction as a mutate function, always through ApplyRoutes;
//   - step 10 (watcher and resync): Sync after the events stream is open
//     (that opens the boot gate), then SetContainer and RemoveContainer per
//     event, and Refresh after a resync. The watcher takes only the route lock.
//
// The route lock is a channel semaphore, taken in a select against the caller's
// ctx (step 8b): a caller whose context ends while another apply is in flight
// gives up with an error that says its mutate did not run. A mutate function must
// commit anything it writes before returning, must not be called with a SQLite
// write transaction open, and never takes a service or allocation lock.
//
// Lock order (plan 0004): service lock, then allocation lock, then the route
// lock; the route lock is a leaf here (nothing else is taken inside it except
// the state map's own short mutex and the database). The deploy runner holds its
// service lock for the whole job and takes the allocation lock only at `check`,
// never inside a route call, so the order is never reversed.

// Container states that keep an upstream. A restarting container stays routed
// so that a crash loop does not flip the config on every restart; Caddy answers
// 502 while the app is down.
const (
	StateRunning    = "running"
	StateRestarting = "restarting"
)

// Container is one entry of the state map: what the control plane knows about a
// container of this install. The address is the one the container is bound to
// (its configured static address), never a guess.
type Container struct {
	ID      string
	Service int64
	Deploy  int64
	State   string // running, restarting, or Docker's word (exited, created, ...)
	IP      string // "" when it cannot be trusted
	ImageID string
	// StartedAt is when the container last started: a database is checked anew after
	// every start, Docker's own restarts included.
	StartedAt string
	// Process is set for a container of an extra process (plan 0043).
	Process bool
}

// ContainerFromInspect turns a container_inspect result into a state map entry.
// It reports false for a container that is not ours (not owned) or whose
// service and deploy labels are not ids: such a container is never an upstream.
// State comes from State.Restarting and State.Running, never from event order,
// and a paused container is not routable. The address is the configured static
// address (a restarting container has no live one); with no configured address,
// or a live one that differs, it is left empty and an upstream is never emitted.
func ContainerFromInspect(st agentops.ContainerState) (Container, bool) {
	if !st.Owned {
		return Container{}, false
	}
	svc, err1 := strconv.ParseInt(st.Labels[agentops.LabelService], 10, 64)
	dep, err2 := strconv.ParseInt(st.Labels[agentops.LabelDeploy], 10, 64)
	if err1 != nil || err2 != nil || svc < 1 || dep < 1 {
		return Container{}, false
	}
	c := Container{ID: st.ID, Service: svc, Deploy: dep, State: st.State, ImageID: st.ImageID, StartedAt: st.StartedAt, Process: st.Process != ""}
	switch {
	case st.Restarting:
		c.State = StateRestarting
	case st.Running && st.State != "paused": // a paused container reports Running too, and serves nothing
		c.State = StateRunning
	}
	// Only the configured static address is trusted, never the live one on its
	// own; if a live address exists and differs, nothing is trusted.
	if st.ConfiguredIP != "" && (st.IP == "" || st.IP == st.ConfiguredIP) {
		c.IP = st.ConfiguredIP
	}
	return c, true
}

// StateMap is the in-memory container id to Container map. It is not ready until
// the first list and inspect has filled it (Replace): until then no app route is
// applied. It has its own short mutex; routes are built from a snapshot.
type StateMap struct {
	mu    sync.Mutex
	by    map[string]Container
	ready bool
	// unknown holds the services whose last Docker operation ended in a docker or
	// timeout error: their state is not known until an operation (or, from step 10,
	// an event) for them succeeds. At most one entry per service (100); no timer.
	unknown map[int64]struct{}
	// deleteFailed holds the services whose delete failed in this process (the same
	// fact as needs_attention = delete_interrupted, kept in memory in case that write
	// failed too): the reconciler never starts their containers.
	deleteFailed map[int64]struct{}
	// filesGone holds the static sites whose live folder is not there (plan 0043 C). It
	// stands apart from needs_attention, which may hold another reason: the resync, a
	// delete, a publish again and the commit keep it.
	filesGone map[int64]struct{}
	// filesUnseen holds the static sites whose folders could not be listed: they are not
	// shown as published until a list has worked.
	filesUnseen map[int64]struct{}
}

// SetFilesGone records whether the live folder of a static site is missing.
func (s *StateMap) SetFilesGone(service int64, gone bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.filesUnseen, service) // whoever says this has seen
	if !gone {
		delete(s.filesGone, service)
		return
	}
	if s.filesGone == nil {
		s.filesGone = map[int64]struct{}{}
	}
	s.filesGone[service] = struct{}{}
}

// SetFilesUnseen records that the folders of a static site could not be listed.
func (s *StateMap) SetFilesUnseen(service int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.filesUnseen == nil {
		s.filesUnseen = map[int64]struct{}{}
	}
	s.filesUnseen[service] = struct{}{}
}

// FilesUnseen reports whether the folders of a static site could not be listed.
func (s *StateMap) FilesUnseen(service int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.filesUnseen[service]
	return ok
}

// FilesGone reports whether the live folder of a static site is missing.
func (s *StateMap) FilesGone(service int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.filesGone[service]
	return ok
}

// MarkDeleteFailed records that a delete of the service failed.
func (s *StateMap) MarkDeleteFailed(service int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deleteFailed == nil {
		s.deleteFailed = map[int64]struct{}{}
	}
	s.deleteFailed[service] = struct{}{}
}

// ClearDeleteFailed forgets MarkDeleteFailed (a delete of the service finished).
func (s *StateMap) ClearDeleteFailed(service int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.deleteFailed, service)
}

// DeleteFailed reports whether a delete of the service failed in this process.
func (s *StateMap) DeleteFailed(service int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.deleteFailed[service]
	return ok
}

// MarkUnknown records that an operation for the service ended in a docker or
// timeout error: its state is unknown until ClearUnknown.
func (s *StateMap) MarkUnknown(service int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unknown == nil {
		s.unknown = map[int64]struct{}{}
	}
	s.unknown[service] = struct{}{}
}

// ClearUnknown forgets MarkUnknown after an operation for the service succeeded.
func (s *StateMap) ClearUnknown(service int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.unknown, service)
}

// Unknown reports whether the service's state is unknown (see MarkUnknown).
func (s *StateMap) Unknown(service int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.unknown[service]
	return ok
}

// Ready reports whether the first list and inspect has been loaded.
func (s *StateMap) Ready() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ready
}

// Get returns the entry for id.
func (s *StateMap) Get(id string) (Container, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.by[id]
	return c, ok
}

func (s *StateMap) replace(all []Container) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.by = make(map[string]Container, len(all))
	for _, c := range all {
		s.by[c.ID] = c
	}
	s.ready = true
}

// replaceKeeping replaces the map with all, but keeps what the map already holds for
// the services in keep: a job holds their lock and tracks its candidate itself, and the
// list that all came from was taken before that. A listed container of such a service
// is added only if the map does not know it. opens says whether the boot gate opens
// (it does not when the embedded proxy is off).
func (s *StateMap) replaceKeeping(all []Container, keep map[int64]bool, opens bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.by
	s.by = make(map[string]Container, len(all))
	for id, c := range old {
		if keep[c.Service] {
			s.by[id] = c
		}
	}
	for _, c := range all {
		if _, ok := s.by[c.ID]; ok && keep[c.Service] {
			continue
		}
		s.by[c.ID] = c
	}
	if opens {
		s.ready = true
	}
}

// replaceService replaces the entries of one service (a per-service resync).
func (s *StateMap) replaceService(service int64, cs []Container) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.by == nil {
		s.by = map[string]Container{}
	}
	for id, c := range s.by {
		if c.Service == service {
			delete(s.by, id)
		}
	}
	for _, c := range cs {
		if c.Service == service {
			s.by[c.ID] = c
		}
	}
}

func (s *StateMap) set(c Container) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.by == nil {
		s.by = map[string]Container{}
	}
	s.by[c.ID] = c
}

func (s *StateMap) remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.by, id)
}

func (s *StateMap) snapshot() []Container {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Container, 0, len(s.by))
	for _, c := range s.by {
		out = append(out, c)
	}
	return out
}

// OverrideKind says how a service's route is overridden.
type OverrideKind int

const (
	// OverrideUpstream points the route at a container other than the active
	// deploy's: the candidate during a switch (before the commit), or the old
	// container when a failed switch is re-applied.
	OverrideUpstream OverrideKind = iota + 1
	// OverrideMaintenance serves the "Deploying, back in a moment" page: the
	// stop-first gap.
	OverrideMaintenance
	// OverrideNotRunning serves the "not running" page whatever the database and the
	// state map say: a service delete takes the route away first (step 9), so a stale
	// proxy can only ever show a static page, never an upstream.
	OverrideNotRunning
)

// Override replaces what the database says for one service until it is cleared.
// An upstream override still needs its container in the state map, at Address,
// in state running or restarting: otherwise the route serves the "not running"
// page like any other.
type Override struct {
	Kind   OverrideKind
	Deploy int64  // OverrideUpstream: the deploy whose container is the target
	IP     string // OverrideUpstream: its static address
	Port   int    // OverrideUpstream: its container port (from the deploy's snapshot)
}

// RouteApplier sends the route list to the agent: *agentops.Client.
type RouteApplier interface {
	ProxyApply(ctx context.Context, routes []agentops.Route, retryFailed bool) (agentops.ApplyResult, error)
}

// BootSource is what Sync reads from Docker: *agentops.Client.
type BootSource interface {
	ContainerList(ctx context.Context) (agentops.ListResult, error)
	ContainerInspect(ctx context.Context, id string) (agentops.ContainerState, error)
}

// BindMessage is what a service whose port the proxy could not open shows. The
// agent reports the port, not the reason (a bind failure is the usual one), so
// the wording does not claim to know it.
func BindMessage(port int) string {
	return fmt.Sprintf("port %d could not be opened, most likely because another program on this server uses it", port)
}

// StaleMessage is what services.get shows while a committed change has not been
// applied by the proxy (Routes.Stale).
const StaleMessage = "the proxy has not applied the latest change; Try again"

// ErrRoutesNotReady is returned by ApplyRoutes (after running its mutation)
// while the state map has not been filled by the first list and inspect: nothing
// was sent, so a caller must not report the routes as applied.
var ErrRoutesNotReady = errors.New("deploy: the app routes are not applied yet (the first container list has not finished)")

// Routes owns the app routes. All of its state is guarded by the one global
// route lock.
type Routes struct {
	db  *store.Store
	px  RouteApplier
	log *slog.Logger

	ports portsState // plan 0043, D (ports.go)

	// SessionsEnded is told when the panel leaving a name signed everybody out but keep
	// (plan 0047). Set once, before BootPart.
	SessionsEnded func(keep string)
	// CancelJobs cancels the jobs of those sessions, in the same transaction (ADR 0052).
	CancelJobs auth.JobCanceller

	state StateMap

	lock      chan struct{} // the global route lock: a token in it means held (capacity 1)
	ovMu      sync.Mutex    // guards overrides; never held across anything else, so clearing needs no route lock
	overrides map[int64]Override
	lastHash  string
	dom       *domainRoutes // the domain part (plan 0006), nil until SetDomains
	failed    map[int]bool  // ports of the last apply that could not be bound
	stale     bool          // a committed change was not applied (guarded by statusMu)

	statusMu sync.Mutex // guards failed and stale for readers that do not hold the route lock
	// restarts is where each running restart is (statusMu), in memory only.
	restarts map[int64]restartAt
	// stops is each stop Docker was asked for (statusMu), in memory only.
	stops map[int64]stopAt

	// server is the enrolled server these routes belong to ("" is this server). Public ports
	// are refused for remote services, so a remote server has no port routes; its domains
	// are the domain part's (plan 0031 D9).
	server string

	// rules are the site rules of the list being built, read at the start of a send (guarded by
	// the route lock).
	rules ruleSet
	// Plan 0043, under the route lock: the addresses of the main process of each deploy with
	// several copies, and the pools of the list being built.
	replicas map[int64][]string
	pools    poolList
	// resting is, per service, the address of a copy a restart has taken out of the pool. It has
	// a lock of its own, so that putting one back never waits for the route lock. In memory only:
	// after a crash nothing rests.
	restMu  sync.Mutex
	resting map[int64]string
	// Plan 0040, under the route lock: the protection of the list being built, what the agent
	// is known to hold, whether that has to be read again and whether it can protect at all.
	// guardState is read under statusMu.
	guards     guardSet
	sent       map[int64]sentPolicy
	reread     bool
	noGuard    bool
	guardState map[int64]GuardState
	// The agent took the last list but not its configuration (route lock), and whether the
	// routes it serves may not be the saved ones (statusMu): nothing is confirmed then.
	configRefused bool
	routeRefused  bool
	// ProjectPool is --project-pool, on this server's routes: no trusted proxy of an app may
	// be in it. Set before the first apply.
	ProjectPool netip.Prefix
	appPorts    []int // the public HTTP ports of the last apply
	// PortsSent, when set, is told after the public ports were sent to the server and
	// confirmed: the first time, and whenever they changed (plan 0050). It is called under
	// the route lock and must not wait. Set before the first apply.
	PortsSent func()
	// PortAlerts, when set, is told about public ports that need a person.
	PortAlerts PortAlerts
	// DatabaseCheck asks a running database whether it may be opened to the outside (plan
	// 0043, D). nil: none can be checked, so no database port opens.
	DatabaseCheck func(ctx context.Context, service int64, addr string) error
	// PrepareDatabaseCA makes or reads the certificate authority of database ports,
	// before the first one is saved.
	PrepareDatabaseCA func() error
}

// NewRoutes returns a Routes. Nothing is applied until Sync (or Replace-style
// loading by step 10) has filled the state map: the panel runs alone until then.
func NewRoutes(db *store.Store, px RouteApplier, log *slog.Logger) *Routes {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	r := &Routes{db: db, px: px, log: log, lock: make(chan struct{}, 1), overrides: map[int64]Override{}, lastHash: hashRoutes(nil), failed: map[int]bool{}}
	// Only this server's own client can open ports; an enrolled server's applier cannot.
	if a, ok := px.(PortsAgent); ok {
		r.enablePorts(a)
	}
	return r
}

// NewServerRoutes is NewRoutes for an enrolled server: its own route lock, state map and
// applier (that server's proxy_apply). It never reads this server's services.
func NewServerRoutes(db *store.Store, px RouteApplier, log *slog.Logger, server string) *Routes {
	r := NewRoutes(db, px, log)
	r.server = server
	return r
}

// ForgetApplied forgets what the proxy was last sent, so the next apply always sends: a new
// session's agent may hold nothing, or something older than the database.
func (r *Routes) ForgetApplied(ctx context.Context) {
	if err := r.acquire(ctx); err != nil {
		return
	}
	r.lastHash = ""
	r.ports.unknown = len(r.ports.sent)+len(r.ports.unsure) > 0
	r.forgetGuards()
	r.release()
}

// State returns the state map (read access for service state and tests).
func (r *Routes) State() *StateMap { return &r.state }

// Ready reports whether the boot gate is open.
func (r *Routes) Ready() bool { return r.state.Ready() }

// BindStatus returns "" or, when the last apply could not bind port, the
// message services.get shows ("port 8080 is in use by another program on this
// server"). It never blocks on an apply in progress.
func (r *Routes) BindStatus(port int) string {
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	if r.failed[port] {
		return BindMessage(port)
	}
	return ""
}

// ApplyBound bounds the build and send that follow a committed mutation. They
// run on a context that the caller's cancellation cannot reach (the change is
// already saved: abandoning the apply would leave it saved but unapplied), so
// they need a bound of their own.
const ApplyBound = 30 * time.Second

// MutateError is the error of an ApplyRoutes whose mutate function failed, or
// that gave up waiting for the route lock (its context ended first), so the
// mutate function never ran. Either way nothing was written through it and the
// routes were not built or sent: a refused request never reloads the proxy.
// (ClearOverride is the exception in one respect: it deletes the override before
// it waits for the lock, so when its wait gives up the override is already gone.)
type MutateError struct{ Err error }

func (e *MutateError) Error() string { return e.Err.Error() }
func (e *MutateError) Unwrap() error { return e.Err }

// ApplyRoutes is the only way routes change. Under the one global route lock it
//  1. runs mutate (write the database, or nil for a plain refresh). If mutate
//     fails, nothing else happens and the error comes back as a *MutateError
//     (the DB error stays apart from apply errors, and a refused request never
//     reloads Caddy);
//  2. when the boot gate is open: reads the services and active deploys from the
//     database, the override map and the state map, and builds the sorted route
//     list;
//  3. compares its hash with the last applied one and calls proxy_apply only if
//     it changed;
//  4. records the hash and the per-port bind results.
//
// After a mutate that returned nil the change is committed, so steps 2 to 4 run
// on a context detached from ctx's cancellation, bounded by ApplyBound; if they
// fail, the routes are marked stale (Stale) until an apply succeeds (any failed
// send marks them, committed change or not). mutate must
// commit anything it writes before returning, must not be called with a SQLite
// write transaction open, and never takes a service or allocation lock.
//
// Because the whole sequence is under the lock, two concurrent changes cannot
// each apply a list that lacks the other's. A failed proxy_apply leaves the
// recorded hash cleared, so the next call retries. Before the boot gate opens,
// mutate still runs but nothing is sent (ErrRoutesNotReady).
func (r *Routes) ApplyRoutes(ctx context.Context, mutate func() error) error {
	// An explicit caller (a DB mutation such as saving the same public port)
	// must not be short-circuited by the hash while a port is failed.
	return r.apply(ctx, mutate, mutate != nil, mutate != nil)
}

// ApplyRoutesNoRetry is ApplyRoutes that never asks the agent to retry failed
// ports: a mutation that leaves the route list unchanged sends nothing, and a
// switch (same set of public ports) never reloads because of another service's
// taken port. A mutation that changes the port set still loads (including the
// still-wanted failed ports: one failed load plus one load). The deploy commit
// (step 8b) uses it, so a deploy never retries someone else's failed port.
func (r *Routes) ApplyRoutesNoRetry(ctx context.Context, mutate func() error) error {
	return r.apply(ctx, mutate, false, mutate != nil)
}

// CommitRoutes is ApplyRoutesNoRetry for a deploy's commit (step 8b): commit, the
// database transaction that makes the new deploy the service's active one, is the
// mutate function, and when it has succeeded the service's override is cleared in
// the same step, under the same hold of the route lock (the database now says what
// the override said, so the routes normally do not change and nothing is sent).
// Like every ApplyRoutesNoRetry it never retries another service's failed port.
// Its errors: *MutateError (commit failed, or the lock wait ended first: nothing
// was committed), ErrRoutesNotReady (committed, nothing sent), any other error
// (committed, the send failed and the routes are marked stale).
func (r *Routes) CommitRoutes(ctx context.Context, service int64, commit func() error) error {
	return r.ApplyRoutesNoRetry(ctx, func() error {
		if err := commit(); err != nil {
			return err
		}
		r.delOverride(service)
		return nil
	})
}

// DeleteRoutes is ApplyRoutesNoRetry for a service delete (step 9): the database
// delete is the mutate, so the service's route goes with its rows under one hold of
// the route lock. Deleting an exposed service changes the set of public ports, so
// the apply reloads Caddy (a documented reload case); another service's failed port
// is not retried.
func (r *Routes) DeleteRoutes(ctx context.Context, service int64, mutate func() error) error {
	return r.ApplyRoutesNoRetry(ctx, func() error {
		if err := mutate(); err != nil {
			return err
		}
		r.delOverride(service) // the service is gone: so is its override
		return nil
	})
}

// hasFailed reports whether the last successful apply left ports unopened.
func (r *Routes) hasFailed() bool {
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	return len(r.failed) > 0
}

// Stale reports that the proxy may not match the desired route list: the last
// send after the gate opened failed or timed out (after a committed change, the
// boot Sync, an override re-apply). A successful send clears it. Not set for
// ErrRoutesNotReady: that is "not yet", not "failed".
func (r *Routes) Stale() bool {
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	return r.stale
}

func (r *Routes) setStale(v bool) {
	r.statusMu.Lock()
	r.stale = v
	r.statusMu.Unlock()
}

// apply is ApplyRoutes. retry is true for an explicit caller: with failed
// ports it sends even when the route list is unchanged. State-map and override
// paths pass false, so a crash loop never reloads, failed port or not. detach
// is true when mutate wrote the database: the send then outlives ctx.
func (r *Routes) apply(ctx context.Context, mutate func() error, retry, detach bool) error {
	if err := r.acquire(ctx); err != nil {
		return &MutateError{Err: fmt.Errorf("waiting for the route lock: %w", err)}
	}
	defer r.release()
	// A panic past this point (in mutate, the build or the send) leaves the outcome
	// unknown: forget the hash so the next apply always sends, then let it go on.
	defer func() {
		if p := recover(); p != nil {
			r.lastHash = ""
			r.setStale(true)
			panic(p)
		}
	}()
	committed := false
	if mutate != nil {
		if err := mutate(); err != nil {
			return &MutateError{Err: err}
		}
		committed = detach
	}
	if !r.state.Ready() {
		return ErrRoutesNotReady
	}
	if committed {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), ApplyBound)
		defer cancel()
	}
	err := r.send(ctx, retry)
	// Stale means "the proxy may not match the desired list": any send that fails
	// once the gate is open (a committed change, the boot Sync, an override
	// re-apply) sets it, and a successful send clears it.
	r.setStale(err != nil)
	return err
}

// acquire takes the route lock or gives up when ctx ends first. A free lock is
// always taken, even by a caller whose context has already ended (the old mutex
// did too); only a wait is bounded by ctx.
func (r *Routes) acquire(ctx context.Context) error {
	select {
	case r.lock <- struct{}{}:
		lockTaken(lockRoute, r, 0)
		return nil
	default:
	}
	select {
	case r.lock <- struct{}{}:
		lockTaken(lockRoute, r, 0)
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (r *Routes) release() {
	lockReleased(lockRoute, r, 0)
	<-r.lock
}

// send builds the list and sends it if it changed. The caller holds the route lock.
func (r *Routes) send(ctx context.Context, retry bool) error {
	rules, err := loadRules(ctx, r.db.R, r.server)
	if err != nil {
		return fmt.Errorf("reading the site rules: %w", err)
	}
	r.rules = rules
	if r.replicas, err = replicaAddrs(ctx, r.db.R); err != nil {
		return fmt.Errorf("reading the copies of the apps: %w", err)
	}
	r.pools = poolList{}
	// Plan 0043: forwards that are gone close before a route may take their port.
	// Neither call fails the apply: a service without a forward cannot fail by one. Whoever
	// is about to move or stop a container asks portsConfirm for its own service.
	closeErr := r.portsBefore(ctx)
	if closeErr != nil {
		r.log.Warn("public ports could not be closed", "err", closeErr.Error())
	}
	// Plan 0040: the policies, then the routes, then what the routes no longer need.
	after, err := r.pushGuards(ctx)
	if err != nil {
		return err
	}
	if r.dom != nil {
		err = r.sendDomains(ctx, retry)
	} else {
		err = r.sendPorts(ctx, retry)
	}
	if err == nil {
		after(ctx)
	}
	// After a send that failed, a second would only cost its bound again: the retry has it.
	if err == nil && closeErr == nil {
		// A retry of the routes also tries the ports that could not be opened.
		r.ports.retry = retry
		perr := r.portsAfter(ctx)
		r.ports.retry = false
		if perr != nil {
			r.log.Warn("the public ports could not be sent", "err", perr.Error())
		}
	}
	r.statusMu.Lock()
	r.routeRefused = err != nil || r.configRefused
	r.statusMu.Unlock()
	return err
}

// notePorts tells PortsSent when an app's public HTTP port opened or closed. Both ways of
// sending, with domains and without, come here.
func (r *Routes) notePorts(routes []agentops.Route, failedPorts []int) {
	ports := make([]int, 0, len(routes))
	for _, x := range routes {
		if !slices.Contains(failedPorts, x.Port) {
			ports = append(ports, x.Port)
		}
	}
	slices.Sort(ports)
	if !slices.Equal(ports, r.appPorts) {
		r.appPorts = ports
		if r.PortsSent != nil && r.ports.told {
			r.PortsSent()
		}
	}
}

// sendPorts is send without the domain part.
func (r *Routes) sendPorts(ctx context.Context, retry bool) error {
	routes, err := r.build(ctx)
	if err != nil {
		return err
	}
	h := hashRoutes(routes) + r.rules.hash() + r.pools.hash()
	if h == r.lastHash && !(retry && r.hasFailed()) {
		return nil
	}
	res, err := r.applyRoutesOnly(ctx, routes, retry && r.hasFailed())
	if err != nil {
		// The outcome is unknown (the agent may have applied the list before the
		// call timed out or the reply was lost): forget the hash so the next call
		// always sends, even a revert to the previous list.
		r.lastHash = ""
		return fmt.Errorf("applying the app routes: %w", err)
	}
	r.lastHash, r.configRefused = h, res.ConfigError != ""
	r.notePorts(routes, res.FailedPorts)
	if res.LeftOut > 0 {
		// A copy was down when the agent looked. Its stop and start may look like no change
		// here, so the next apply sends again.
		r.lastHash = ""
	}
	failed := make(map[int]bool, len(res.FailedPorts))
	for _, p := range res.FailedPorts {
		failed[p] = true
	}
	r.statusMu.Lock()
	r.failed = failed
	r.statusMu.Unlock()
	if len(failed) > 0 {
		r.log.Warn("some app ports could not be opened", "ports", res.FailedPorts)
	}
	if res.ConfigError != "" {
		// Step 6 shows this in "Needs attention"; until then it is only logged.
		r.log.Warn("the proxy configuration could not be applied; the previous one keeps serving", "reason", res.ConfigError)
	}
	return nil
}

// applyRoutesOnly sends a list with no domain part. Site rules need the full request: a proxy
// client that cannot carry them must not be sent a protected app without its logins.
func (r *Routes) applyRoutesOnly(ctx context.Context, routes []agentops.Route, retry bool) (agentops.ApplyResult, error) {
	guarded := slices.ContainsFunc(routes, func(x agentops.Route) bool { return x.Guard != 0 })
	if len(r.rules.list) == 0 && !guarded && len(r.pools.list) == 0 {
		return r.px.ProxyApply(ctx, routes, retry)
	}
	px, ok := r.px.(ArgsApplier)
	if !ok {
		return agentops.ApplyResult{}, errors.New("this proxy client cannot carry site rules or app protection")
	}
	return px.ProxyApplyArgs(ctx, agentops.ApplyArgs{Routes: routes, RetryFailed: retry, Rules: r.rules.list, Pools: r.pools.list})
}

// Load replaces the whole state map with all (a resync's list and inspect) and
// applies the routes. retry is true only for the first resync after a start: a
// later resync (a reconnect, a Docker restart) never asks the agent to retry failed
// ports, so a taken port cannot make every resync reload Caddy (plan 0004 step 10,
// the decision recorded in Revision 16: only "Try again" and the first boot Sync
// retry). The error is an apply error: the map is loaded either way, so the boot
// gate is open when Load returns (ErrRoutesNotReady cannot happen after it).
func (r *Routes) Load(ctx context.Context, all []Container, retry bool, keep map[int64]bool) error {
	return r.apply(ctx, func() error { r.state.replaceKeeping(all, keep, true); r.forgetGuards(); return nil }, retry, false)
}

// LoadStateOnly replaces the state map and applies nothing, leaving the boot gate
// closed: the embedded proxy is off, there are no routes, and a route call must keep
// answering ErrRoutesNotReady.
func (r *Routes) LoadStateOnly(all []Container, keep map[int64]bool) {
	r.state.replaceKeeping(all, keep, false)
}

// ReplaceService replaces one service's entries (a per-service resync after a job)
// and applies, never asking for a retry of failed ports.
func (r *Routes) ReplaceService(ctx context.Context, service int64, cs []Container) error {
	return r.apply(ctx, func() error { r.state.replaceService(service, cs); return nil }, false, false)
}

// ReplaceServiceStateOnly is ReplaceService with no apply (the proxy is off).
func (r *Routes) ReplaceServiceStateOnly(service int64, cs []Container) {
	r.state.replaceService(service, cs)
}

// RefreshNoRetry applies the routes the database and the state map say, never
// asking for a retry of failed ports: the resync's own Refresh. A nil result means
// the proxy holds exactly the desired list (a list that does not reference any
// container of a deploy that is not the service's active one), so an orphan removal
// that follows it cannot leave a route to a gone container.
func (r *Routes) RefreshNoRetry(ctx context.Context) error { return r.apply(ctx, nil, false, false) }

// DropOverride forgets a service's override without applying (the reconciler holds
// the service's lock, so no job is using it: whatever an override still says is
// stale).
func (r *Routes) DropOverride(service int64) { r.delOverride(service) }

// Refresh re-reads everything and applies if the routes changed. With failed
// ports it sends again (the other program let go, or the user pressed "Try
// again"); after an apply that failed with an unknown outcome it sends again
// too (the recorded hash was cleared); otherwise it does nothing. Before the
// boot gate opens it returns ErrRoutesNotReady, so a caller never reports
// "applied" for routes that were not. Step 7's "Try again" action and a public
// port saved again call it; step 10's resync calls it after each (re)connect.
func (r *Routes) Refresh(ctx context.Context) error { return r.apply(ctx, nil, true, false) }

// SetOverride sets the service's override and applies.
func (r *Routes) SetOverride(ctx context.Context, service int64, o Override) error {
	return r.apply(ctx, func() error { r.setOverride(service, o); return nil }, false, false)
}

// ReplaceOverride sets the service's override and applies, like SetOverride, but the
// override is replaced BEFORE the route lock is waited for (as ClearOverride's
// removal is), so a repair that loses the lock wait still leaves the desired state
// as the repair wanted it: the map never keeps an entry that names a candidate the
// switch is being undone from.
func (r *Routes) ReplaceOverride(ctx context.Context, service int64, o Override) error {
	r.setOverride(service, o)
	return r.apply(ctx, nil, false, false)
}

// ClearOverride removes the service's override and applies. The removal does not
// wait for the route lock: it happens first, under its own short mutex, so a
// repair whose bound runs out while another apply holds the lock still leaves no
// override behind (an override that outlived its deploy would keep routing the
// port to a container that is about to be removed). Only the apply that follows
// waits for the lock, within ctx.
func (r *Routes) ClearOverride(ctx context.Context, service int64) error {
	r.delOverride(service)
	return r.apply(ctx, nil, false, false)
}

func (r *Routes) setOverride(service int64, o Override) {
	r.ovMu.Lock()
	r.overrides[service] = o
	r.ovMu.Unlock()
}

func (r *Routes) delOverride(service int64) {
	r.ovMu.Lock()
	delete(r.overrides, service)
	r.ovMu.Unlock()
}

func (r *Routes) overrideOf(service int64) (Override, bool) {
	r.ovMu.Lock()
	defer r.ovMu.Unlock()
	o, ok := r.overrides[service]
	return o, ok
}

// SetContainer records a container (from an inspect) and applies. A change that
// leaves the routes as they were (a crash-looping container flipping between
// running and restarting) sends nothing.
func (r *Routes) SetContainer(ctx context.Context, c Container) error {
	return r.apply(ctx, func() error { r.state.set(c); return nil }, false, false)
}

// Track records a container in the state map WITHOUT applying routes, and
// Untrack forgets one the same way. The deploy runner uses them for its candidate
// (plan 0004 step 8a: it does not wait for the watcher to learn the address). No
// route refers to a candidate until the switch (step 8b: an override), so nothing
// changes in the config and nothing may be sent: step 8a never calls proxy_apply.
func (r *Routes) Track(c Container) { r.state.set(c) }

// Untrack is Track's inverse.
func (r *Routes) Untrack(id string) { r.state.remove(id) }

// RemoveContainer forgets a container (a destroy event) and applies.
func (r *Routes) RemoveContainer(ctx context.Context, id string) error {
	return r.apply(ctx, func() error { r.state.remove(id); return nil }, false, false)
}

// Sync lists the containers and inspects each of ours (outside the route lock:
// these are Docker calls), then, under the route lock, loads the result into the
// state map, which opens the boot gate, and applies the routes (retrying failed
// ports, like the first resync). It has NO production caller: the server's boot
// is Reconciler.fullResync (resync.go), which collects the same list and inspects
// under its own rules and calls Routes.Load. Sync is the small equivalent the
// Routes tests drive with a BootSource, and the semantics they pin are the ones
// Load has: an apply failure after the load leaves the gate open; a container
// that disappears between the list and its inspect is skipped; any other error
// leaves the gate closed and the panel alone.
func (r *Routes) Sync(ctx context.Context, src BootSource) error {
	list, err := src.ContainerList(ctx)
	if err != nil {
		return fmt.Errorf("listing containers: %w", err)
	}
	var all []Container
	for _, e := range list.Containers {
		if e.Unowned {
			continue // not ours to route to; the allocator still counts its address
		}
		st, err := src.ContainerInspect(ctx, e.ID)
		if agentops.IsCode(err, agent.CodeNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspecting a container: %w", err)
		}
		if c, ok := ContainerFromInspect(st); ok {
			all = append(all, c)
		}
	}
	return r.apply(ctx, func() error { r.state.replace(all); return nil }, true, false)
}

// routeRow is a service with a public port and its active deploy.
type routeRow struct {
	service       int64
	port          int
	containerPort int
	deploy        int64 // the active deploy, 0 if none
	ip            string
	static        bool // a static site (plan 0043 C)
}

// rows reads this server's routes only: a service of a project on a remote server (plan 0031
// D6) is served by that server's own proxy and never reaches this server's route list.
func (r *Routes) rows(ctx context.Context) ([]routeRow, error) {
	if r.server != "" {
		return nil, nil // no public ports on an enrolled server (plan 0031 D8)
	}
	// The container port comes from the active deploy's snapshot (what that
	// container was built to listen on), falling back to the service's setting.
	rs, err := r.db.R.QueryContext(ctx, `
		SELECT s.id, s.public_port, COALESCE(CASE WHEN json_valid(d.snapshot_json) THEN json_extract(d.snapshot_json, '$.container_port') END, s.container_port, 0),
		       COALESCE(s.active_deploy_id, 0), COALESCE(d.ip, ''), s.static_json IS NOT NULL
		FROM services s JOIN projects p ON p.id = s.project_id LEFT JOIN deploys d ON d.id = s.active_deploy_id
		WHERE s.public_port IS NOT NULL AND p.server_name IS NULL ORDER BY s.public_port`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []routeRow
	for rs.Next() {
		var x routeRow
		if err := rs.Scan(&x.service, &x.port, &x.containerPort, &x.deploy, &x.ip, &x.static); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rs.Err()
}

// build makes the sorted route list. The caller holds the route lock.
func (r *Routes) build(ctx context.Context) ([]agentops.Route, error) {
	rows, err := r.rows(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the services: %w", err)
	}
	if len(rows) > agentops.MaxRoutes {
		return nil, errors.New("more exposed services than the route limit")
	}
	containers := r.state.snapshot()
	out := make([]agentops.Route, 0, len(rows))
	for _, x := range rows {
		rules := r.rules.at[x.service]
		guard, closed := r.guards.of(x.service)
		deploy, ip, port := x.deploy, x.ip, x.containerPort
		var site *proxyspec.SiteRef
		if x.static {
			if site, err = r.staticRef(ctx, x.service); err != nil {
				return nil, err
			}
		}
		if site != nil {
			out = append(out, agentops.Route{Port: x.port, Rules: rules, Guard: guard, Closed: closed, Site: site})
			continue
		}
		if o, ok := r.overrideOf(x.service); ok {
			switch o.Kind {
			case OverrideMaintenance:
				out = append(out, agentops.Route{Port: x.port, Rules: rules, Guard: guard, Closed: closed, Page: agentops.PageMaintenance})
				continue
			case OverrideNotRunning:
				out = append(out, agentops.Route{Port: x.port, Rules: rules, Guard: guard, Closed: closed, Page: agentops.PageNotRunning})
				continue
			case OverrideUpstream:
				deploy, ip = o.Deploy, o.IP
				if o.Port > 0 {
					port = o.Port
				}
			}
		}
		if upstream, pool := r.upstreamOf(containers, x.service, deploy, ip, port); upstream != "" {
			out = append(out, agentops.Route{Port: x.port, Rules: rules, Guard: guard, Closed: closed, Upstream: upstream, Pool: pool})
		} else {
			out = append(out, agentops.Route{Port: x.port, Rules: rules, Guard: guard, Closed: closed, Page: agentops.PageNotRunning})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Port < out[j].Port })
	if r.noGuard {
		return dropStrayPools(withoutGuard(agentops.ApplyArgs{Routes: out})).Routes, nil
	}
	return out, nil
}

// Rest takes the copy at ip out of its service's pool and sends the new list; the copy rested
// before is back in the same apply. ip "" puts it back. As with ClearOverride, the mark is
// changed first: when the send fails, the next apply still leaves out the right copy.
func (r *Routes) Rest(ctx context.Context, service int64, ip string) error {
	r.restMu.Lock()
	if ip == "" {
		delete(r.resting, service)
	} else {
		if r.resting == nil {
			r.resting = map[int64]string{}
		}
		r.resting[service] = ip
	}
	r.restMu.Unlock()
	return r.apply(ctx, nil, false, false)
}

func (r *Routes) restingOf(service int64) string {
	r.restMu.Lock()
	defer r.restMu.Unlock()
	return r.resting[service]
}

type restartAt struct {
	container, of int
	resting       string // the address taken out of the pool, "" for none
}

// RestartProgress records that a restart is at the container'th of of containers; 0 ends it.
func (r *Routes) RestartProgress(service int64, container, of int, resting string) {
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	if container == 0 {
		delete(r.restarts, service)
		return
	}
	if r.restarts == nil {
		r.restarts = map[int64]restartAt{}
	}
	r.restarts[service] = restartAt{container, of, resting}
}

func (r *Routes) restartOf(service int64) (restartAt, bool) {
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	at, ok := r.restarts[service]
	return at, ok
}

type stopAt struct {
	start   time.Time
	longest time.Duration
}

// StopProgress records that Docker was asked to stop a service's containers and how long that
// may take; 0 ends it (plan 0069, D8).
func (r *Routes) StopProgress(service int64, longest time.Duration) {
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	if longest <= 0 {
		delete(r.stops, service)
		return
	}
	if r.stops == nil {
		r.stops = map[int64]stopAt{}
	}
	r.stops[service] = stopAt{time.Now(), longest}
}

func (r *Routes) stopOf(service int64) (stopAt, bool) {
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	at, ok := r.stops[service]
	return at, ok
}

// upstreamOf is where a service's visitors go when deploy is the version served: "" for
// nothing running. With several copies of the main process the upstream is the first that
// runs and the pool holds all that run; extra processes receive no visitors. A copy that is
// restarting is only routed to when no other runs.
func (r *Routes) upstreamOf(containers []Container, service, deploy int64, ip string, port int) (string, *int) {
	if deploy <= 0 || port <= 0 {
		return "", nil
	}
	ips := r.replicas[deploy]
	if len(ips) < 2 {
		if !ownRunningContainer(containers, service, deploy, ip) {
			return "", nil
		}
		return ip + ":" + strconv.Itoa(port), nil
	}
	var up []string
	fallback, resting := "", ""
	for _, a := range ips {
		switch {
		case a == r.restingOf(service):
			// Only when nothing else can take a visitor.
			if ownRunningContainer(containers, service, deploy, a) {
				resting = a + ":" + strconv.Itoa(port)
			}
		case ownContainerIn(containers, service, deploy, a, StateRunning):
			up = append(up, a+":"+strconv.Itoa(port))
		case fallback == "" && ownRunningContainer(containers, service, deploy, a):
			fallback = a + ":" + strconv.Itoa(port)
		}
	}
	switch len(up) {
	case 0:
		return cmp.Or(fallback, resting), nil
	case 1:
		return up[0], nil
	}
	return up[0], r.pools.add(up)
}

// replicaAddrs is the addresses of the main process's copies, in their order, of every deploy
// that serves or may be switched to and has more than one.
func replicaAddrs(ctx context.Context, q queryer) (map[int64][]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT i.deploy_id, i.ip FROM deploy_instances i WHERE i.process = ''
		AND EXISTS (SELECT 1 FROM deploy_instances j WHERE j.deploy_id = i.deploy_id AND j.process = '' AND j.replica = 2)
		AND (i.live = 1 OR i.deploy_id IN (SELECT active_deploy_id FROM services WHERE active_deploy_id IS NOT NULL))
		ORDER BY i.deploy_id, i.k`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]string{}
	for rows.Next() {
		var deploy int64
		var ip string
		if err := rows.Scan(&deploy, &ip); err != nil {
			return nil, err
		}
		out[deploy] = append(out[deploy], ip)
	}
	return out, rows.Err()
}

// poolList is the pools of one list being sent: each set of addresses once, however many
// routes and domains name it.
type poolList struct {
	list [][]string
	at   map[string]int
}

func (p *poolList) add(addrs []string) *int {
	key := strings.Join(addrs, " ")
	i, ok := p.at[key]
	if !ok {
		if p.at == nil {
			p.at = map[string]int{}
		}
		i = len(p.list)
		p.at[key] = i
		p.list = append(p.list, addrs)
	}
	return &i
}

// hash is "" with no pool, so a list without one hashes as before.
func (p poolList) hash() string {
	var b strings.Builder
	for _, a := range p.list {
		b.WriteString("pool " + strings.Join(a, " ") + "\n")
	}
	return b.String()
}

// ownRunningContainer is the upstream rule: the state map must hold a container
// with this service's id and the target deploy's id, bound to exactly this
// address, in state running or restarting. Another service's container at the
// address, a stopped one, a missing one, or a different address all fail it, so
// an address collision can never route one service's traffic to another's
// container.
func ownRunningContainer(containers []Container, service, deploy int64, ip string) bool {
	return ownContainerIn(containers, service, deploy, ip, StateRunning) || ownContainerIn(containers, service, deploy, ip, StateRestarting)
}

func ownContainerIn(containers []Container, service, deploy int64, ip, state string) bool {
	if ip == "" {
		return false
	}
	for _, c := range containers {
		if c.Service == service && c.Deploy == deploy && c.IP == ip && c.State == state {
			return true
		}
	}
	return false
}

func hashRoutes(routes []agentops.Route) string {
	var b strings.Builder
	for _, r := range routes {
		fmt.Fprintf(&b, "%d|%s|%s|%d\n", r.Port, r.Upstream, r.Page, r.Rules)
		if r.Site != nil {
			fmt.Fprintf(&b, "site %+v\n", *r.Site)
		}
		if r.Guard != 0 {
			fmt.Fprintf(&b, "guard %d %t\n", r.Guard, r.Closed)
		}
		if r.Pool != nil {
			fmt.Fprintf(&b, "in pool %d\n", *r.Pool)
		}
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}
