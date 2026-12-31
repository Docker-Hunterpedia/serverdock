package deploy

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// This file is the sync of an enrolled server (plan 0031 D6 item 4). It runs on the session's
// existing hello goroutine (hub.Hooks.OnAttach), after hello and the post-attach re-check, under
// a slot of the hub's global cap of four syncs. It adds no job kind, goroutine or timer.

// SyncBound is the longest one sync runs (the bound starts after its slot is taken).
const SyncBound = 3 * time.Minute

// ErrSyncRunning: a sync of this session is running already (Check now answers 409).
var ErrSyncRunning = errors.New("a check of this server is already running")

// ClockWarnMS is the clock offset above which the Servers page warns (never used in a decision).
const ClockWarnMS = 120_000

// SyncRegistry is what the sync records into the registry: *servers.Registry.
type SyncRegistry interface {
	Get(ctx context.Context, name string) (servers.Server, error)
	RecordInfo(ctx context.Context, name, infoJSON string) error
	RecordInstance(ctx context.Context, name, instance string) (string, error)
	RecordSubnet(ctx context.Context, name, subnet string) (string, error)
	Seen(ctx context.Context, name string) error
}

// SyncConfig builds a ServerSync.
type SyncConfig struct {
	// Nets repairs a server's own networks after its sync (plan 0053); nil: none.
	Nets *Nets
	// OnStopped is ReconcilerConfig.OnStopped for the enrolled servers.
	OnStopped func(service int64)
	DNS       *DNS // the tunnel of a server is checked after its sync (plan 0041); nil: none
	DB        *store.Store
	Servers   SyncRegistry
	Resolver  *Resolver
	Locks     *ServiceLocks
	// Audit receives the sync's container removals and starts (system actor, the server in
	// the target). Nil writes none (tests).
	Audit audit.Appender
	// Instance and Hooks are the Reconciler's (plan 0042).
	Instance       string
	Hooks          *DataHooks
	ServiceSecrets ServiceSecretsFunc
	// Domains turns the domain part on in each server's routes (nil: a server serves none). ACME
	// is the install's certificate-authority settings (the contact e-mail is the only part sent).
	Domains *domainstore.Store
	// DNS01 makes the records enrolled servers ask for (plan 0041); nil: none.
	DNS01      *DNS
	ACME       func(ctx context.Context) (agentops.ACMESpec, error)
	PanelHosts func() []string
	// Logs keeps the deploy logs; a remote server's tails are read through its own session.
	Logs *DeployLogs
	// Registries is the install's registry resolver; a remote pull asks it through the
	// per-server credential gate.
	Registries *RegistryResolver
	// Slot takes a slot of the hub's global sync cap (hub.SyncSlot); CheckNow uses it.
	Slot func(ctx context.Context) (release func(), err error)
	// CutStopWait replaces the wait before the second look after a cut-off copy (tests).
	CutStopWait time.Duration
	// RetryDelays are the waits before the server is synced again while something there is
	// left undone; the last one repeats (nil: 10 s, 30 s, 1 min, 5 min). Life ends the waits.
	RetryDelays []time.Duration
	Life        context.Context
	// Raise and Resolve are the alert engine's (*alerts.Engine); nil sends none.
	Raise   func(alerts.Alert)
	Resolve func(key string)
	// QueueOffline queues the server_offline_check job (*jobs.Scheduler.EnqueueServerOfflineCheck).
	QueueOffline func(ctx context.Context, server string) error
	// OnSynced is told the name of a server that was synced (*Cron.SweepServer). It must not
	// block. Nil: nothing.
	OnSynced func(server string)
	// Renew is the registry's renewal side, CAPEM the hub CA's certificate (public) and Disconnect
	// closes a server's session with a reason (*hub.Hub.CloseSession); nil Renew: no renewal
	// (plan 0033).
	Renew      RenewRegistry
	CAPEM      func() []byte
	Disconnect func(s *hub.Session, reason string)
	// RenewBound bounds one server's renewal (zero: RenewBound, 60 s; tests shorten it).
	RenewBound time.Duration
	// Stopping reports that the hub is shutting down: its sessions end then, which is no
	// disconnect worth a check (nil: never).
	Stopping func() bool
	// QueueNetdata is called after a sync of a server that protects apps (plan 0040): track
	// 40-E queues netdata_refresh when the server lacks a file. It must not block. Nil: nothing.
	QueueNetdata func(ctx context.Context, server string)
	Now          func() time.Time
	Log          *slog.Logger
}

// SyncStatus is what the last sync of a server learned, kept in memory only: the Servers page
// reads it with the registry row. A server that has not synced since this process started has none.
type SyncStatus struct {
	Seq uint64
	At  time.Time
	// ReadAt is when the server's containers were last read in full (zero: never since the start).
	// A failed attempt keeps the earlier value; At is only the start of the last attempt.
	ReadAt   time.Time
	Synced   bool   // the sync reached its end
	Err      string // why it did not (cleaned)
	Reason   string // the attention reason of the server, "" for none
	TooOld   bool   // the agent has no server_info
	Changed  bool   // the instance id differs from the recorded one
	OffsetMS int64  // the agent's clock minus ours, with ErrMS as its bound
	Measured bool   // OffsetMS was measured
	ErrMS    int64
	Applied  bool // the server's routes were applied and confirmed
	Saved    bool // the agent's routes are saved on that server
	SaveWhy  string
	// MemBytes and CPUs are the host's totals from server_info (0: not known).
	MemBytes int64
	CPUs     int
	// undone: the sync reached its end, but something it should have done failed. The first such.
	undone string
}

// ServerSync runs and remembers the syncs. It keeps one small bundle and one status per server
// that has synced since the start (at most the 16-session cap).
type ServerSync struct {
	cfg SyncConfig

	mu       sync.Mutex
	bundles  map[string]*serverBundle
	status   map[string]*SyncStatus
	renewal  map[string]RenewState // the last renewal attempt of each server (plan 0033)
	renewing map[string]bool       // servers whose renewal exchange is running (plan 0033)
	dns01    dns01Asks             // the questions to servers with DNS-01 names (plan 0041)
	retries  map[string]*serverRetry
	asks     uint64 // counts the requests for another sync
	closed   bool   // Wait was called
	running  sync.WaitGroup
}

// serverBundle is what a server keeps between syncs and jobs: its routes (route lock, state
// map and applier through its own proxy_apply).
type serverBundle struct {
	name    string
	routes  *Routes
	allocMu sync.Mutex // the server's allocation lock, shared by its jobs

	endedMu sync.Mutex
	ended   map[int64]bool // services a job was settled for while a sync ran
}

// startNoting forgets what was noted: the sync that starts now reads after it.
func (b *serverBundle) startNoting() {
	b.endedMu.Lock()
	defer b.endedMu.Unlock()
	b.ended = nil
}

func (b *serverBundle) noteEnded(service int64) {
	b.endedMu.Lock()
	defer b.endedMu.Unlock()
	if b.ended == nil {
		b.ended = map[int64]bool{}
	}
	b.ended[service] = true
}

func (b *serverBundle) endedNow() map[int64]bool {
	b.endedMu.Lock()
	defer b.endedMu.Unlock()
	return maps.Clone(b.ended)
}

// NewServerSync returns a ServerSync; it panics on a missing dependency (a wiring bug).
func NewServerSync(cfg SyncConfig) *ServerSync {
	if cfg.DB == nil || cfg.Servers == nil || cfg.Resolver == nil || cfg.Locks == nil {
		panic("deploy: NewServerSync needs DB, Servers, Resolver and Locks")
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Life == nil {
		cfg.Life = context.Background()
	}
	return &ServerSync{cfg: cfg, bundles: map[string]*serverBundle{}, status: map[string]*SyncStatus{}, retries: map[string]*serverRetry{}}
}

// Hooks are the hub's session hooks.
func (ss *ServerSync) Hooks() hub.Hooks {
	return hub.Hooks{OnAttach: ss.OnAttach, OnDetach: ss.OnDetach}
}

// Bundle returns the server's routes bundle, creating it on first use.
func (ss *ServerSync) Bundle(name string) *serverBundle {
	k := strings.ToLower(name)
	ss.mu.Lock()
	defer ss.mu.Unlock()
	b := ss.bundles[k]
	if b == nil {
		b = &serverBundle{name: name}
		b.routes = NewServerRoutes(ss.cfg.DB, serverApplier{res: ss.cfg.Resolver, srv: RemoteServer(name)}, ss.cfg.Log, name)
		if ss.cfg.Domains != nil {
			ss.enableDomains(b)
		}
		ss.bundles[k] = b
	}
	return b
}

// Routes is the server's routes (its route lock, state map and applier).
func (ss *ServerSync) Routes(name string) *Routes { return ss.Bundle(name).routes }

// Status returns what the last sync of the server learned (ok false: none since the start).
func (ss *ServerSync) Status(name string) (SyncStatus, bool) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	st := ss.status[strings.ToLower(name)]
	if st == nil {
		return SyncStatus{}, false
	}
	return *st, true
}

func (ss *ServerSync) setStatus(name string, st *SyncStatus) {
	ss.mu.Lock()
	ss.status[strings.ToLower(name)] = st
	ss.mu.Unlock()
}

// Forget drops the in-memory state of a server (it was revoked).
func (ss *ServerSync) Forget(name string) {
	k := strings.ToLower(name)
	ss.mu.Lock()
	delete(ss.bundles, k)
	delete(ss.status, k)
	delete(ss.renewal, k)
	ss.mu.Unlock()
	ss.dropRetry(k)
	ss.dns01.stop(k)
}

type leaseKey struct{}

// WithLease makes ops calls made with ctx (by the server's routes applier) use lease, so a job or
// a sync that holds a lease never asks the resolver again (a sync is not yet "synced").
func WithLease(ctx context.Context, l *Lease) context.Context {
	return context.WithValue(ctx, leaseKey{}, l)
}

// serverApplier sends a server's route list through its proxy_apply.
type serverApplier struct {
	res *Resolver
	srv Server
}

// ProxyApplyArgs sends the full state with the domain part, under the caller's lease only.
func (a serverApplier) ProxyApplyArgs(ctx context.Context, args agentops.ApplyArgs) (agentops.ApplyResult, error) {
	l, ok := ctx.Value(leaseKey{}).(*Lease)
	if !ok || l == nil {
		return agentops.ApplyResult{}, serr(a.srv.Name, ErrNoLease)
	}
	if !l.HasCap(agent.CapProxy) {
		if len(args.Routes) == 0 && len(args.Domains) == 0 {
			return agentops.ApplyResult{}, nil // nothing to serve: counts as applied
		}
		return agentops.ApplyResult{}, serr(a.srv.Name, ErrAgentTooOld)
	}
	if !l.HasCap(agent.CapRules) {
		args = withoutRules(args)
	}
	if !l.HasCap(agent.CapGuard) {
		args = withoutGuard(args)
	}
	args = dropStrayPools(withoutNewNames(args, l.HasCap))
	if !l.HasCap(agent.CapInstances) {
		args = withoutPools(args)
	}
	res, err := l.Ops.ProxyApplyArgs(ctx, args)
	if agent.IsRequestTooLong(err) {
		err = serr(a.srv.Name, errRequestTooLarge)
	}
	return res, err
}

// dropStrayPools takes the pool off a route or a domain that was closed after it was built
// (a page instead of an upstream): a pool needs an upstream.
func dropStrayPools(a agentops.ApplyArgs) agentops.ApplyArgs {
	a.Routes = slices.Clone(a.Routes)
	for i := range a.Routes {
		if a.Routes[i].Upstream == "" {
			a.Routes[i].Pool = nil
		}
	}
	a.Domains = slices.Clone(a.Domains)
	for i := range a.Domains {
		if a.Domains[i].Upstream == "" {
			a.Domains[i].Pool = nil
		}
	}
	return a
}

// withoutPools is a for an agent that does not share requests between containers: it decodes
// strictly, so it gets no pool field. The upstream stays the first container.
func withoutPools(a agentops.ApplyArgs) agentops.ApplyArgs {
	a.Pools = nil
	a.Routes = slices.Clone(a.Routes)
	for i := range a.Routes {
		a.Routes[i].Pool = nil
	}
	a.Domains = slices.Clone(a.Domains)
	for i := range a.Domains {
		a.Domains[i].Pool = nil
	}
	return a
}

func (a serverApplier) ProxyApply(ctx context.Context, routes []agentops.Route, retry bool) (agentops.ApplyResult, error) {
	if l, ok := ctx.Value(leaseKey{}).(*Lease); ok && l != nil {
		if len(routes) == 0 && !l.HasCap(agent.CapProxy) {
			return agentops.ApplyResult{}, nil // without proxy/1 an empty list counts as applied
		}
		return l.Ops.ProxyApply(ctx, routes, retry)
	}
	// A route list is sent only under a lease the caller already holds (a job, a sync or a domain
	// action): with none, a second lease taken here could wait behind that caller's own gate or
	// sync, and an unleased apply could reach a session the caller never checked (Y-5).
	return agentops.ApplyResult{}, serr(a.srv.Name, ErrNoLease)
}

// GuardCall sends a guard op under the caller's lease (plan 0040).
func (a serverApplier) GuardCall(ctx context.Context, op string, args, dst any) error {
	l, ok := ctx.Value(leaseKey{}).(*Lease)
	if !ok || l == nil {
		return serr(a.srv.Name, ErrNoLease)
	}
	if !l.HasCap(agent.CapGuard) || !l.HasCap(agent.CapProxy) {
		return errNoGuard
	}
	return l.Ops.GuardCall(ctx, op, args, dst)
}

// OnAttach is the hub's hook: the sync, on the session's hello goroutine.
func (ss *ServerSync) OnAttach(ctx context.Context, s *hub.Session) {
	ss.dropRetry(s.ID) // this sync is the reconnect's: the waits start over
	err := ss.Run(ctx, s)
	switch {
	case err == nil:
		ss.syncAfterCutStop(ctx, s)
	case !errors.Is(err, ErrSyncRunning) && ctx.Err() == nil:
		ss.cfg.Log.Warn("a server's sync did not finish; it is tried again", "server", s.ID, "err", agent.CleanText(err.Error(), 200))
	}
}

// OnDetach is the hub's hook when a session ended: last_seen_at, and one offline check five
// minutes later.
func (ss *ServerSync) OnDetach(s *hub.Session) {
	// The next connect syncs. A newer session may be here already: its wait is its own.
	if cur, ok := ss.cfg.Resolver.cfg.Hub.Get(s.ID); !ok || cur == s {
		ss.dropRetry(s.ID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := ss.cfg.Servers.Seen(ctx, s.ID); err != nil && !errors.Is(err, servers.ErrNotFound) {
		ss.cfg.Log.Warn("a server's last-seen time could not be written", "server", s.ID, "err", agent.CleanText(err.Error(), 120))
	}
	if ss.cfg.QueueOffline != nil && (ss.cfg.Stopping == nil || !ss.cfg.Stopping()) {
		if err := ss.cfg.QueueOffline(ctx, s.ID); err != nil {
			ss.cfg.Log.Warn("the offline check of a server could not be queued", "server", s.ID, "err", agent.CleanText(err.Error(), 120))
		}
	}
}

// CheckNow is "Check now": the same sync, in the request, under a slot of the same cap. It
// fails ErrServerOffline without a session for the current certificate and ErrSyncRunning while
// one is running.
func (ss *ServerSync) CheckNow(ctx context.Context, name string) (SyncStatus, error) {
	row, err := ss.cfg.Servers.Get(ctx, name)
	if err != nil {
		return SyncStatus{}, err
	}
	s, ok := ss.cfg.Resolver.cfg.Hub.Get(row.Name)
	if row.State != servers.StateEnrolled || !ok || !row.OwnsSerial(s.Serial()) {
		return SyncStatus{}, serr(row.Name, ErrServerOffline)
	}
	if ss.cfg.Slot != nil {
		release, err := ss.cfg.Slot(ctx)
		if err != nil {
			return SyncStatus{}, err
		}
		defer release()
	}
	if err := ss.Run(ctx, s); err != nil {
		return SyncStatus{}, err
	}
	st, _ := ss.Status(row.Name)
	return st, nil
}

// Run is the one sync entry (the hub hook and Check now). It returns ErrSyncRunning when this
// session is being synced already. A sync that fails before it has the agent's facts leaves the
// session not synced: its jobs wait, then fail ErrServerSyncing, until the next sync.
func (ss *ServerSync) Run(ctx context.Context, s *hub.Session) error {
	if !s.BeginSync() {
		return ErrSyncRunning
	}
	defer s.EndSync()
	ctx, cancel := context.WithTimeout(ctx, SyncBound)
	defer cancel()
	lease, err := ss.cfg.Resolver.ForSync(s)
	if err != nil {
		if !isClosedSession(s) { // the gate is held (a renewal, an upgrade): no sync has begun
			ss.Unsettled(s.ID)
		}
		return err
	}
	defer lease.Release()
	ctx = WithLease(ctx, lease)
	st := &SyncStatus{Seq: s.Seq, At: ss.cfg.Now()}
	if prev, ok := ss.Status(s.ID); ok {
		st.ReadAt = prev.ReadAt
		if prev.Seq == s.Seq {
			// Same session: what it already learnt stays true until this attempt reads it again.
			st.TooOld, st.Changed = prev.TooOld, prev.Changed
		}
	}
	seen := ss.requests()
	err = ss.sync(ctx, s, lease, st)
	st.Synced = err == nil
	if err != nil {
		st.Err = agent.CleanText(err.Error(), 200)
		s.SyncFailed(st.Err) // jobs waiting for this session's sync fail now, with the reason
	}
	if st.undone != "" && st.Reason == "" {
		st.Reason = "still to be done, and tried again: " + st.undone
	}
	ss.setStatus(s.ID, st)
	select {
	case <-s.Closed(): // the next connect syncs
	default:
		switch {
		case err != nil:
			ss.Unsettled(s.ID) // the server cannot be asked: nothing is written, so it stays quick
		case st.undone != "":
			ss.stuck(s.ID)
		default:
			ss.inOrder(s.ID, seen)
		}
	}
	if err == nil && ss.cfg.OnSynced != nil {
		ss.cfg.OnSynced(s.ID)
	}
	// Plan 0041. Never for a server that is too old or whose Docker identity changed (sync
	// succeeds for both): nothing of ours, least of all a tunnel secret, goes to a machine we
	// do not know. Neither may block: they hold this sync's slot and its lease, which is
	// released on return, so work that outlasts the call takes its own.
	if err == nil && !st.TooOld && !st.Changed {
		if ss.cfg.Nets != nil {
			ss.cfg.Nets.RepairSoon(s.ID) // with its own lease and bound
		}
		ss.syncDNS01(s.ID, lease)
		ss.ensureTunnel(ctx, s.ID, lease)
		if ss.cfg.QueueNetdata != nil && lease.HasCap(agent.CapGuard) { // plan 0040, 40-E
			ss.cfg.QueueNetdata(ctx, s.ID)
		}
	}
	return err
}

func (ss *ServerSync) sync(ctx context.Context, s *hub.Session, lease *Lease, st *SyncStatus) error {
	name, ops := s.ID, lease.Ops
	// 1. server_info: the facts, the instance id, the clock.
	t0 := ss.cfg.Now()
	info, raw, err := ops.ServerInfo(ctx)
	t1 := ss.cfg.Now()
	switch {
	case agentops.IsTooOld(err) || errors.Is(err, hub.ErrNeedsV1):
		// An agent older than M10b: the panel says it needs an upgrade; logs keep working.
		s.SetFacts(hub.Facts{})
		st.TooOld = true
		st.Reason = "the agent needs an upgrade (it can only send logs)"
		ss.seen(ctx, name)
		s.MarkSynced()
		return nil
	case err != nil:
		return fmt.Errorf("asking the server for its facts: %w", err)
	}
	st.TooOld = false
	st.OffsetMS = info.NowMS - (t0.UnixMilli()+t1.UnixMilli())/2
	st.Measured = info.NowMS > 0
	st.ErrMS = t1.Sub(t0).Milliseconds() / 2
	st.Saved, st.SaveWhy = info.ProxyState.Saved, info.ProxyState.Reason
	st.MemBytes, st.CPUs = info.MemBytes, info.CPUs
	if err := ss.cfg.Servers.RecordInfo(ctx, name, string(raw)); err != nil {
		return fmt.Errorf("recording the server's facts: %w", err)
	}
	recorded, err := ss.cfg.Servers.RecordInstance(ctx, name, info.Instance)
	if err != nil {
		return fmt.Errorf("recording the server's instance: %w", err)
	}
	changed := recorded != info.Instance
	s.SetFacts(hub.Facts{HasInfo: true, Instance: info.Instance, Caps: info.Caps, InstanceChanged: changed})
	st.Changed = changed
	bundle := ss.Bundle(name)
	rc := ss.reconciler(name, info.Instance, ops, bundle, info.HasCap(agent.CapProxy), lease.HasCap(agent.CapNetworks))
	if changed {
		// A new machine under an old name: read, change nothing, send nothing (not the routes,
		// the upstream addresses or the domains of the recorded one) until re-enrollment.
		st.Reason = name + "'s Docker identity changed. If you did not reinstall or move it, revoke it; otherwise re-enroll it"
		ss.raise(alerts.Alert{Key: "server_instance_changed:" + strings.ToLower(name), Kind: alerts.KindServerInstanceChanged,
			Title: name + "'s Docker identity changed", Detail: st.Reason})
		if _, err := rc.serverSync(ctx, true); err != nil {
			return fmt.Errorf("reading the containers: %w", err)
		}
		st.ReadAt = ss.cfg.Now()
		ss.seen(ctx, name)
		s.MarkSynced()
		return nil
	}
	ss.resolve("server_instance_changed:" + strings.ToLower(name))
	ss.resolve("server_offline:" + strings.ToLower(name))
	// 2. The app network, with the recorded subnet, or with none the first time: the agent picks
	// and the hub records its choice.
	row, err := ss.cfg.Servers.Get(ctx, name)
	if err != nil {
		return fmt.Errorf("reading the server: %w", err)
	}
	want := row.AppSubnet
	if want == "" && info.AppSubnet != "" {
		if want, err = ss.cfg.Servers.RecordSubnet(ctx, name, info.AppSubnet); err != nil {
			return fmt.Errorf("recording the app subnet: %w", err)
		}
	}
	res, nerr := ops.NetworkEnsure(ctx, policy.AppNetworkName(info.Instance), want)
	switch {
	case nerr != nil && ctx.Err() == nil && lease.caller.gone():
		return serr(name, ErrServerDisconnected)
	case nerr != nil:
		// A refusal stays one; anything else may pass when Docker answers again.
		var oe *agent.OpError
		if !errors.As(nerr, &oe) || oe.Code != agent.CodeConflict && oe.Code != agent.CodePolicy && oe.Code != agent.CodeRefusedUnowned && oe.Code != agent.CodeInvalid {
			st.undone = "the app network"
		}
		st.Reason = "the app network cannot be used: " + agent.CleanText(nerr.Error(), 200)
	case want == "":
		rec, err := ss.cfg.Servers.RecordSubnet(ctx, name, res.Subnet)
		if err != nil {
			return fmt.Errorf("recording the app subnet: %w", err)
		}
		if rec != res.Subnet {
			st.Reason = "the app network's subnet " + agent.CleanText(res.Subnet, 40) + " differs from the recorded " + agent.CleanText(rec, 40)
		}
	}
	// 3 to 5. Settle, apply that server's routes and confirm, finish.
	bundle.startNoting()
	rc.ended = bundle.endedNow
	bundle.routes.ForgetApplied(ctx)
	applied, err := rc.serverSync(ctx, false)
	if err != nil {
		return fmt.Errorf("settling the containers: %w", err)
	}
	st.ReadAt = ss.cfg.Now()
	st.Applied = applied
	st.undone = cmp.Or(st.undone, rc.undone)
	if !applied && !errors.Is(rc.applyErr, errRequestTooLarge) {
		st.undone = cmp.Or(st.undone, "applying the app routes")
	}
	if !applied && st.Reason == "" {
		why := "the routes could not be applied"
		if errors.Is(rc.applyErr, errRequestTooLarge) {
			why += ": update the agent of this server, which is too old for this many domain names"
		}
		st.Reason = why + "; nothing was removed or started"
	}
	// A domain changed on another server while this ran would else wait for a later apply
	// (plan 0041): once synced, such a change sends the list itself.
	if applied && info.HasCap(agent.CapProxy) {
		if err := bundle.routes.RefreshNoRetry(ctx); err != nil {
			st.Reason = "the latest routes could not be applied: " + agent.CleanText(err.Error(), 200)
			if !errors.Is(err, errRequestTooLarge) {
				st.undone = cmp.Or(st.undone, "applying the latest routes")
			}
		}
	}
	// 6. The session is synced.
	ss.seen(ctx, name)
	s.MarkSynced()
	return nil
}

// startOps is a server's client for the reconciler: every start applies the service's
// networks first, and an agent that cannot do that starts nothing that is to be separated.
func (ss *ServerSync) startOps(name, instance string, ops *agentops.Client, networks bool) ReconcileOps {
	if ss.cfg.Nets == nil || len(instance) < 8 {
		return ops
	}
	projects := NewProjectNets(ProjectNetsConfig{DB: ss.cfg.DB, Instance: instance, Ops: ops, Remote: true, Avoid: networks, Log: ss.cfg.Log})
	o := ss.cfg.Nets.Ops(ops, projects, instance, name)
	o.Capable = networks
	return o
}

func (ss *ServerSync) reconciler(name, instance string, ops *agentops.Client, b *serverBundle, proxy, networks bool) *Reconciler {
	acts := &serverActs{server: name, audit: ss.cfg.Audit, log: ss.cfg.Log}
	rcc := ReconcilerConfig{Server: name, DB: ss.cfg.DB, Ops: ss.startOps(name, instance, ops, networks), Routes: b.routes, Locks: ss.cfg.Locks, Act: acts,
		Proxy: proxy, ServiceSecrets: ss.cfg.ServiceSecrets, Log: ss.cfg.Log, MaxQueued: 1,
		// The server's own install id: its volumes are named with it.
		Instance: instance, Hooks: ss.cfg.Hooks, OnStopped: ss.cfg.OnStopped}
	if ss.cfg.Logs != nil {
		rcc.KeepLog = ss.cfg.Logs.Keep // the sync's context carries its lease: the tail is read from that server
	}
	rc := NewReconciler(rcc)
	acts.rc = rc
	return rc
}

func (ss *ServerSync) seen(ctx context.Context, name string) {
	if err := ss.cfg.Servers.Seen(ctx, name); err != nil && ctx.Err() == nil {
		ss.cfg.Log.Warn("a server's last-seen time could not be written", "server", name, "err", agent.CleanText(err.Error(), 120))
	}
}

func (ss *ServerSync) raise(a alerts.Alert) {
	if ss.cfg.Raise != nil {
		ss.cfg.Raise(a)
	}
}

func (ss *ServerSync) resolve(key string) {
	if ss.cfg.Resolve != nil {
		ss.cfg.Resolve(key)
	}
}

// RunOfflineCheck is the server_offline_check job: five minutes after a disconnect, a server
// that is still not connected (and still enrolled) raises server_offline; the next sync closes it.
func (ss *ServerSync) RunOfflineCheck(ctx context.Context, j jobs.Job) error {
	p, err := jobs.DecodeServerOffline(j)
	if err != nil {
		return err
	}
	row, err := ss.cfg.Servers.Get(ctx, p.Server)
	if errors.Is(err, servers.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if row.State != servers.StateEnrolled {
		return nil
	}
	if s, ok := ss.cfg.Resolver.cfg.Hub.Get(row.Name); ok && row.OwnsSerial(s.Serial()) {
		return nil // it came back
	}
	// An agent that flapped: the row that fired was queued by an earlier disconnect. Within the
	// delay of the latest one, it is not offline yet: queue the next check instead (Y-7).
	if t, perr := time.Parse(time.RFC3339, row.LastSeenAt); perr == nil && ss.cfg.Now().Sub(t) < jobs.ServerOfflineDelay && ss.cfg.QueueOffline != nil {
		return ss.cfg.QueueOffline(ctx, row.Name)
	}
	since := row.LastSeenAt
	if since == "" {
		since = "ServerDock started"
	}
	ss.raise(alerts.Alert{Key: "server_offline:" + strings.ToLower(row.Name), Kind: alerts.KindServerOffline,
		Title: row.Name + " is offline", Detail: row.Name + " has not been connected since " + since + ". Its apps keep running if the server is up; ServerDock cannot manage them until it reconnects."})
	return nil
}

// serverActs runs the reconciler's two container actions for a remote server's sync. The local
// ones go through the action registry (one reconciler); here the server is part of the target
// ("web1/container:abc123") and the rows are the same system-actor intent and outcome pair.
type serverActs struct {
	rc     *Reconciler
	server string
	audit  audit.Appender
	log    *slog.Logger
}

func (a *serverActs) Invoke(ctx context.Context, name string, raw json.RawMessage, _ actions.Options) (actions.Result, error) {
	var target, risk string
	var run func() (any, error)
	switch name {
	case ActionRemoveContainer:
		var in RemoveContainerIn
		if err := json.Unmarshal(raw, &in); err != nil {
			return actions.Result{}, err
		}
		if err := in.Validate(); err != nil {
			return actions.Result{}, err
		}
		target, risk = a.server+"/container:"+in.Container[:12], "destructive"
		run = func() (any, error) { return a.rc.removeContainer(ctx, in) }
	case ActionFinishDeploy:
		var in FinishDeployIn
		if err := json.Unmarshal(raw, &in); err != nil {
			return actions.Result{}, err
		}
		if err := in.Validate(); err != nil {
			return actions.Result{}, err
		}
		target, risk = fmt.Sprintf("%s/service:%d", a.server, in.Service), "mutate"
		run = func() (any, error) { return a.rc.finishDeploy(ctx, in) }
	case ActionStartOutside:
		var in StartOutsideIn
		if err := json.Unmarshal(raw, &in); err != nil {
			return actions.Result{}, err
		}
		if err := in.Validate(); err != nil {
			return actions.Result{}, err
		}
		target, risk = fmt.Sprintf("%s/service:%d", a.server, in.Service), "mutate"
		run = func() (any, error) { return a.rc.startOutside(ctx, in) }
	case ActionStopStopped:
		var in StopStoppedIn
		if err := json.Unmarshal(raw, &in); err != nil {
			return actions.Result{}, err
		}
		if err := in.Validate(); err != nil {
			return actions.Result{}, err
		}
		target, risk = fmt.Sprintf("%s/service:%d", a.server, in.Service), "mutate"
		run = func() (any, error) { return a.rc.stopStopped(ctx, in) }
	default:
		return actions.Result{}, fmt.Errorf("deploy: %s does not run on a server's sync", name)
	}
	var res actions.Result
	e := audit.Entry{ActorKind: "system", ActorID: "system", Action: name, Target: target, Risk: risk, Phase: audit.PhaseIntent, Result: audit.ResultPending, ArgsJSON: string(raw)}
	if a.audit != nil {
		id, err := a.audit.Append(ctx, e)
		if err != nil {
			return res, fmt.Errorf("the audit log could not be written: %w", err)
		}
		res.Audited, res.AuditIntentID = true, id
		e.IntentID = id
	}
	out, rerr := run()
	res.Out = out
	if a.audit != nil {
		e.Phase, e.ArgsJSON, e.Result = audit.PhaseOutcome, "", audit.ResultOK
		if rerr != nil {
			e.Result, e.Error = audit.ResultError, agent.CleanText(rerr.Error(), 300)
		}
		if _, err := a.audit.Append(context.WithoutCancel(ctx), e); err != nil {
			a.log.Warn("the audit outcome of a server's sync could not be written", "server", a.server, "err", agent.CleanText(err.Error(), 120))
		} else {
			res.AuditOutcomeRecorded = true
		}
	}
	return res, rerr
}

// enableDomains gives a server's routes the domain part: ACME names only, no panel, no uploads,
// cert_status read from that server (an error when it is offline: the reads say "unknown").
func (ss *ServerSync) enableDomains(b *serverBundle) {
	name := b.name
	acme := ss.cfg.ACME
	_ = b.routes.SetDomains(DomainConfig{
		Store: ss.cfg.Domains, PanelHosts: ss.cfg.PanelHosts,
		ACME: func(ctx context.Context) (agentops.ACMESpec, error) {
			if acme == nil {
				return agentops.ACMESpec{}, nil
			}
			a, err := acme(ctx)
			// Only the contact e-mail and the directory are sent to another server: never a CA
			// root file or an issuer of this install.
			return agentops.ACMESpec{Directory: a.Directory, Email: a.Email}, err
		},
		KeepIP: func(context.Context) bool { return false },
		Status: func(ctx context.Context, names []string) ([]agentops.HostCertStatus, error) {
			// Only under the lease the send runs under, as the apply itself: a sync is not
			// "synced" yet, so asking the resolver here would make it wait for itself.
			l, ok := ctx.Value(leaseKey{}).(*Lease)
			if !ok || l == nil || l.caller == nil || !strings.EqualFold(l.caller.name, name) {
				return nil, serr(name, ErrNoLease)
			}
			if l.HasCap(agent.CapDNS01) {
				return certStatusOn(ctx, l, name, names)
			}
			// An agent without dns01/1 is sent no wildcard and no name with a DNS check (and
			// refuses the whole question for one wildcard). What is never sent cannot make it
			// restart an order: not asked for, and answered as present so it is not counted.
			var ask []string
			var unsent []agentops.HostCertStatus
			for _, n := range names {
				d, err := ss.cfg.Domains.Get(ctx, n)
				if err != nil {
					return nil, fmt.Errorf("reading the domain %s: %w", n, err)
				}
				if strings.HasPrefix(n, "*.") || d.Challenge == "dns" {
					unsent = append(unsent, agentops.HostCertStatus{Host: n, Present: true})
				} else {
					ask = append(ask, n)
				}
			}
			if len(ask) == 0 {
				return unsent, nil
			}
			sts, err := certStatusOn(ctx, l, name, ask)
			if err != nil {
				return nil, err
			}
			return append(sts, unsent...), nil
		},
		// No certificate event of another server reaches the database (plan 0031): only the
		// server's own answer says which names have a certificate.
		AgentStatusOnly: true,
		NoRoots:         func() bool { return false },
	})
}
