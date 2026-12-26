package deploy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
)

// This file is the per-server ops resolver (plan 0031 D6 item 3). A job asks it for the
// ops of the server its project runs on, at job start and BEFORE any project, service,
// allocator or route lock, so a wait for a server never sits behind a lock (lock order:
// resolver, then project, service, allocator, route). For this server it is the in-process
// session; for an enrolled server it checks the registry row, waits for that session's sync,
// checks the capabilities and the instance id, and returns ops bound to that one session.

// Server is where a project runs: this server (Local) or an enrolled one by name. Code never
// compares a name to "local" (a name "local" can never be a servers row).
type Server struct {
	Local bool
	Name  string
}

// LocalServer is this server.
func LocalServer() Server { return Server{Local: true} }

// RemoteServer is the enrolled server of that name, as the registry spells it.
func RemoteServer(name string) Server { return Server{Name: name} }

// OfProject turns projects.server_name (NULL: this server) into a Server.
func OfProject(name string, valid bool) Server {
	if !valid || name == "" {
		return LocalServer()
	}
	return RemoteServer(name)
}

func (s Server) String() string {
	if s.Local {
		return "this server"
	}
	return s.Name
}

// The reasons a server's ops are refused. A *ServerError wraps one and names the server.
var (
	ErrServerOffline      = errors.New("is not connected")
	ErrServerRevoked      = errors.New("is revoked: ServerDock no longer manages it")
	ErrServerPending      = errors.New("is waiting for enrollment")
	ErrServerSyncing      = errors.New("is still being checked")
	ErrServerDisconnected = errors.New("disconnected during the operation")
	ErrServerBusy         = errors.New("is busy: an operation that needs it exclusively is running")
	ErrAgentTooOld        = errors.New("has an agent that needs an upgrade for this operation")
	ErrNoLease            = errors.New("has no ops lease for this change (a programming error)")
	ErrInstanceChanged    = errors.New("changed its Docker identity: re-enroll this server")
)

// ErrServerUpgrading is ErrServerBusy with its own words: the server's agent is upgrading itself
// (plan 0032 D5). It is transient, like any busy refusal, so a job retries.
var ErrServerUpgrading error = upgradingError{}

type upgradingError struct{}

func (upgradingError) Error() string        { return "is upgrading its agent; retried when it is back" }
func (upgradingError) Is(target error) bool { return target == ErrServerBusy }

// ErrNotSent is ErrServerDisconnected for a call whose session had already ended BEFORE anything
// was sent: errors.Is(err, ErrServerDisconnected) holds for it too, so every existing caller keeps
// working, and a caller that must tell "nothing went out" from "went out, no answer" (the agent
// upgrade) asks errors.Is(err, ErrNotSent).
var ErrNotSent error = notSentError{}

type notSentError struct{}

func (notSentError) Error() string { return ErrServerDisconnected.Error() }
func (notSentError) Is(target error) bool {
	return target == ErrServerDisconnected || target == ErrNotSent
}

// ServerError is a refusal from the resolver. Transient is true for the ones the job's
// retry path may try again (the server was syncing, busy or dropped the session).
type ServerError struct {
	Err    error
	Server string
}

func (e *ServerError) Error() string { return e.Server + " " + e.Err.Error() }
func (e *ServerError) Unwrap() error { return e.Err }

// Transient reports whether err is a resolver refusal worth one retry (the job's existing
// transient path): the server was still syncing, busy, or the session ended.
func Transient(err error) bool {
	return errors.Is(err, ErrServerSyncing) || errors.Is(err, ErrServerBusy) || errors.Is(err, ErrServerDisconnected)
}

// errRequestTooLarge is an agent too old to take a server's route list at its present size.
var errRequestTooLarge error = requestTooLargeError{}

// A type, not fmt.Errorf: this package does no work at load.
type requestTooLargeError struct{}

func (requestTooLargeError) Error() string {
	return ErrAgentTooOld.Error() + ": it cannot take this many domain names; update the agent of this server"
}

func (requestTooLargeError) Unwrap() error { return ErrAgentTooOld }

func serr(srv string, err error) error { return &ServerError{Err: err, Server: srv} }

// SessionHub is what the resolver asks of the hub: *hub.Hub.
type SessionHub interface {
	Get(id string) (*hub.Session, bool)
	Replaced(s *hub.Session) bool
}

// ServerRows reads one server's registry row: *servers.Registry.
type ServerRows interface {
	Get(ctx context.Context, name string) (servers.Server, error)
}

// DefaultSyncWait is how long For waits for a session's sync to finish.
const DefaultSyncWait = 60 * time.Second

// ResolverConfig builds a Resolver.
type ResolverConfig struct {
	Hub     SessionHub
	Servers ServerRows
	// SyncWait and LocalWait are tunables (zero: 60 s and 500 ms; tests shorten them).
	SyncWait  time.Duration
	LocalWait time.Duration
	// Now is the clock of the upgrade window (tests); zero is time.Now.
	Now func() time.Time
	// Log receives the warning of a registry read that failed while telling a revoke from a
	// disconnect (server name only). Zero: discard.
	Log *slog.Logger
}

// Resolver hands out ops per server. It keeps one small gate entry per server that has
// been used since the process started (bounded by the 16-session cap).
type Resolver struct {
	cfg ResolverConfig

	mu    sync.Mutex
	gates map[string]*gate // lower-cased server name
	// upgrading holds the servers whose agent is upgrading (plan 0032 D5). In memory only: a hub
	// restart drops it, which is honest, since the hub no longer knows.
	upgrading map[string]upgradeMark
}

// upgradeMark: until when the server counts as upgrading, and the session it was on.
type upgradeMark struct {
	until time.Time
	seq   uint64
}

// gate is one server's ops-in-use counter (plan 0031 D-H): inUse jobs (and the sync) hold
// it; an exclusive holder (an upgrade, a renewal) needs zero and then refuses new jobs.
type gate struct {
	inUse     int
	exclusive bool
}

// NewResolver returns a Resolver; it panics on a missing dependency (a wiring bug).
func NewResolver(cfg ResolverConfig) *Resolver {
	if cfg.Hub == nil || cfg.Servers == nil {
		panic("deploy: NewResolver needs Hub and Servers")
	}
	if cfg.SyncWait == 0 {
		cfg.SyncWait = DefaultSyncWait
	}
	if cfg.LocalWait == 0 {
		cfg.LocalWait = 500 * time.Millisecond
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return &Resolver{cfg: cfg, gates: map[string]*gate{}, upgrading: map[string]upgradeMark{}}
}

// Lease is one job's use of a server's ops. Release must be called once, when the job ends.
type Lease struct {
	// Ops is the typed client. For a remote server its calls are bound to one session.
	Ops *agentops.Client
	// Seq is the session the ops are bound to (0 for this server).
	Seq     uint64
	caller  *boundCaller
	release func()
	once    sync.Once
}

// HasCap reports whether the session the lease is bound to lists capability c.
func (l *Lease) HasCap(c string) bool {
	return l != nil && l.caller != nil && l.caller.s.Facts().HasCap(c)
}

// Release ends the lease (the ops-in-use gate). It is safe to call twice.
func (l *Lease) Release() {
	if l != nil && l.release != nil {
		l.once.Do(l.release)
	}
}

// LogsOnce reads a container's log without following, over the same bound session.
func (l *Lease) LogsOnce(ctx context.Context, container string, tail int) (io.ReadCloser, error) {
	if l.caller == nil {
		return nil, errors.New("deploy: logs of this server go through the local session")
	}
	return l.caller.logsOnce(ctx, container, tail)
}

// PastLogs is a log source that can also read about a past time (plan 0047): a Lease and
// this server's own. See hub.Session.LogsWindow.
type PastLogs interface {
	LogsWindow(ctx context.Context, container string, tail int, win agent.LogWindow) (io.ReadCloser, error)
}

var _ PastLogs = (*Lease)(nil)

// LogsWindow is LogsOnce about a past time.
func (l *Lease) LogsWindow(ctx context.Context, container string, tail int, win agent.LogWindow) (io.ReadCloser, error) {
	if l == nil || l.caller == nil {
		return nil, errors.New("deploy: logs of this server go through the local session")
	}
	return l.caller.logsWindow(ctx, container, tail, win)
}

// Logs follows a container's log over the same bound session.
func (l *Lease) Logs(ctx context.Context, container string, tail int) (io.ReadCloser, error) {
	if l.caller == nil {
		return nil, errors.New("deploy: logs of this server go through the local session")
	}
	return l.caller.logs(ctx, container, tail)
}

// LocalCaller is the Caller of this server's in-process agent. The session is registered a
// moment after the server starts, so a call that finds none waits a short, bounded time
// (500 ms in 10 ms steps, only while there is no session) before it fails with ErrAgentDown;
// nothing polls otherwise.
func (r *Resolver) LocalCaller() agentops.Caller {
	return localCaller{h: r.cfg.Hub, wait: r.cfg.LocalWait}
}

type localCaller struct {
	h    SessionHub
	wait time.Duration
}

func (l localCaller) Call(ctx context.Context, op string, args any, onLine func(agent.Line)) (json.RawMessage, error) {
	s, err := l.session(ctx)
	if err != nil {
		return nil, err
	}
	return s.Call(ctx, op, args, onLine)
}

// CallData runs a data op on the local agent (agentops.DataCaller).
func (l localCaller) CallData(ctx context.Context, op string, args any, read func(data *bufio.Reader, result func() (json.RawMessage, error)) error) error {
	s, err := l.session(ctx)
	if err != nil {
		return err
	}
	return s.CallData(ctx, op, args, read)
}

// CallInput runs an input op on the local agent (agentops.InputCaller).
func (l localCaller) CallInput(ctx context.Context, op string, args any, write func(w io.Writer) error) (json.RawMessage, error) {
	s, err := l.session(ctx)
	if err != nil {
		return nil, err
	}
	return s.CallInput(ctx, op, args, write)
}

// session is the local agent's, waiting up to l.wait for it to attach.
func (l localCaller) session(ctx context.Context) (*hub.Session, error) {
	steps := int(l.wait / (10 * time.Millisecond))
	for i := 0; ; i++ {
		if s, ok := l.h.Get(hub.LocalID); ok {
			return s, nil
		}
		if i >= steps {
			return nil, ErrAgentDown
		}
		t := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
}

// For returns the ops of srv for a job that changes things there. caps are the capabilities
// the job needs (agent.CapDeploy, agent.CapProxy); the server's last server_info must list
// them. It waits for the session's sync for at most SyncWait.
func (r *Resolver) For(ctx context.Context, srv Server, caps ...string) (*Lease, error) {
	return r.resolve(ctx, srv, true, true, caps)
}

// ForRead is For for a read: an instance id that changed does not refuse it.
func (r *Resolver) ForRead(ctx context.Context, srv Server, caps ...string) (*Lease, error) {
	return r.resolve(ctx, srv, false, true, caps)
}

// ForStream is ForRead for a live log stream: the lease is bound to the session like any other
// but never enters the ops-in-use gate, so a page left open does not hold off an upgrade or a
// renewal (an exclusive holder ends the streams by closing the session; plan 0031 R-5).
func (r *Resolver) ForStream(ctx context.Context, srv Server) (*Lease, error) {
	return r.resolve(ctx, srv, false, false, nil)
}

// ForQuestion is the lease of the hub's parked dns01_next (plan 0041): not an op in use,
// since a parked call would hold off upgrades and certificate renewal for good, and refused
// when the server's Docker identity changed.
func (r *Resolver) ForQuestion(ctx context.Context, srv Server) (*Lease, error) {
	return r.resolve(ctx, srv, true, false, []string{agent.CapDNS01})
}

func (r *Resolver) resolve(ctx context.Context, srv Server, mutating, gated bool, caps []string) (*Lease, error) {
	if srv.Local {
		return &Lease{Ops: agentops.NewClient(r.LocalCaller()), release: func() {}}, nil
	}
	if r.stillUpgrading(srv.Name) {
		return nil, serr(srv.Name, ErrServerUpgrading)
	}
	row, s, err := r.session(ctx, srv)
	if err != nil {
		return nil, err
	}
	// Wait for this session's sync, bound to this one session: a sync that has not finished
	// is the reason jobs wait; a session that closes meanwhile ends the wait.
	select {
	case <-s.Synced():
	default:
		if msg := s.SyncError(); msg != "" {
			return nil, serr(row.Name, syncFailure(msg)) // the last attempt failed: no wait
		}
		t := time.NewTimer(r.cfg.SyncWait)
		select {
		case <-s.Synced():
			t.Stop()
		case <-s.Closed():
			t.Stop()
			return nil, serr(row.Name, ErrServerDisconnected)
		case <-s.SyncFailures():
			t.Stop()
			select {
			case <-s.Synced(): // a retry finished meanwhile
			default:
				return nil, serr(row.Name, syncFailure(s.SyncError()))
			}
		case <-t.C:
			return nil, serr(row.Name, ErrServerSyncing)
		case <-ctx.Done():
			t.Stop()
			return nil, context.Cause(ctx)
		}
	}
	if err := r.facts(row, s, mutating, caps); err != nil {
		return nil, err
	}
	if !gated {
		return r.lease(s, row.Name, func() {}), nil
	}
	release, ok := r.enter(row.Name)
	if !ok {
		return nil, serr(row.Name, ErrServerBusy)
	}
	return r.lease(s, row.Name, release), nil
}

// session reads the registry row and finds the live session of its current certificate.
func (r *Resolver) session(ctx context.Context, srv Server) (servers.Server, *hub.Session, error) {
	row, err := r.cfg.Servers.Get(ctx, srv.Name)
	switch {
	case errors.Is(err, servers.ErrNotFound):
		return row, nil, serr(srv.Name, ErrServerRevoked)
	case err != nil:
		return row, nil, fmt.Errorf("reading the server registry: %w", err)
	}
	switch row.State {
	case servers.StatePending:
		return row, nil, serr(row.Name, ErrServerPending)
	case servers.StateEnrolled:
	default:
		return row, nil, serr(row.Name, ErrServerRevoked)
	}
	s, ok := r.cfg.Hub.Get(row.Name)
	if !ok || !row.OwnsSerial(s.Serial()) {
		return row, nil, serr(row.Name, ErrServerOffline)
	}
	return row, s, nil
}

// facts checks the session's capabilities, instance id and that it is still the current one.
func (r *Resolver) facts(row servers.Server, s *hub.Session, mutating bool, caps []string) error {
	f := s.Facts()
	if !f.HasInfo {
		return serr(row.Name, ErrAgentTooOld)
	}
	for _, c := range caps {
		if !f.HasCap(c) {
			return serr(row.Name, ErrAgentTooOld)
		}
	}
	if mutating && (f.InstanceChanged || (row.InstanceID != "" && f.Instance != row.InstanceID)) {
		return serr(row.Name, ErrInstanceChanged)
	}
	if r.cfg.Hub.Replaced(s) {
		return serr(row.Name, ErrServerDisconnected)
	}
	return nil
}

// Check is the queue-time look at a server (plan 0031 D8): the same refusals as For, with no
// wait and no lease. A session whose sync has not finished is ErrServerSyncing at once. It is
// advice for the request; the job asks For again when it runs.
func (r *Resolver) Check(ctx context.Context, srv Server, caps ...string) error {
	if srv.Local {
		return nil
	}
	if r.stillUpgrading(srv.Name) {
		return serr(srv.Name, ErrServerUpgrading)
	}
	row, s, err := r.session(ctx, srv)
	if err != nil {
		return err
	}
	select {
	case <-s.Synced():
	default:
		if msg := s.SyncError(); msg != "" {
			return serr(row.Name, syncFailure(msg))
		}
		return serr(row.Name, ErrServerSyncing)
	}
	return r.facts(row, s, true, caps)
}

// CurrentSynced returns the server's current session when it is synced (ok false otherwise).
func (r *Resolver) CurrentSynced(ctx context.Context, srv Server) (*hub.Session, bool) {
	_, s, err := r.session(ctx, srv)
	if err != nil {
		return nil, false
	}
	select {
	case <-s.Synced():
		return s, true
	default:
		return nil, false
	}
}

// ForSync is the lease the session's own sync uses: it needs no finished sync (it is the
// sync), no capabilities and no unchanged instance id (the sync reads before it decides).
// It holds the gate like a job does.
func (r *Resolver) ForSync(s *hub.Session) (*Lease, error) {
	release, ok := r.enter(s.ID)
	if !ok {
		return nil, serr(s.ID, ErrServerBusy)
	}
	return r.lease(s, s.ID, release), nil
}

func (r *Resolver) lease(s *hub.Session, name string, release func()) *Lease {
	bc := &boundCaller{r: r, s: s, name: name}
	return &Lease{Ops: agentops.NewClient(bc), Seq: s.Seq, caller: bc, release: release}
}

// enter takes the gate for one holder: refused while an exclusive holder has it.
func (r *Resolver) enter(name string) (release func(), ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := strings.ToLower(name)
	g := r.gates[k]
	if g == nil {
		g = &gate{}
		r.gates[k] = g
	}
	if g.exclusive {
		return nil, false
	}
	g.inUse++
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		g.inUse--
	}, true
}

// TryExclusive takes the server's gate when nothing uses it (an upgrade, a renewal: plans
// 0032 and 0033). While it is held For fails ErrServerBusy. It never waits.
func (r *Resolver) TryExclusive(name string) (release func(), ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := strings.ToLower(name)
	g := r.gates[k]
	if g == nil {
		g = &gate{}
		r.gates[k] = g
	}
	if g.exclusive || g.inUse > 0 {
		return nil, false
	}
	g.exclusive = true
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		g.exclusive = false
	}, true
}

func (r *Resolver) now() time.Time {
	if r.cfg.Now != nil {
		return r.cfg.Now()
	}
	return time.Now()
}

// UpgradeWindow is how long a server stays "upgrading" after its agent accepted the upgrade
// (plan 0032 D5, Y3): about 8 minutes: three start attempts of TimeoutStartSec 120 s and RestartSec
// 2 s, and two minutes for the slowest rollback and its sync.
const UpgradeWindow = 8 * time.Minute

// MarkUpgrading records that the agent of name, on session seq, accepted an upgrade. Until a NEW
// session of the server has finished its sync, or UpgradeWindow has passed, For, ForRead, ForStream
// and Check fail ErrServerUpgrading.
func (r *Resolver) MarkUpgrading(name string, seq uint64) time.Time {
	until := r.now().Add(UpgradeWindow)
	r.mu.Lock()
	r.upgrading[strings.ToLower(name)] = upgradeMark{until: until, seq: seq}
	r.mu.Unlock()
	return until
}

// Upgrading reports whether name is marked and until when. It drops an ended mark.
func (r *Resolver) Upgrading(name string) (time.Time, bool) {
	k := strings.ToLower(name)
	r.mu.Lock()
	m, ok := r.upgrading[k]
	r.mu.Unlock()
	if !ok {
		return time.Time{}, false
	}
	done := !r.now().Before(m.until)
	if !done {
		if s, ok := r.cfg.Hub.Get(name); ok && s.Seq != m.seq {
			select {
			case <-s.Synced():
				done = true // a new session has finished its sync
			default:
			}
		}
	}
	if done {
		r.mu.Lock()
		if cur, ok := r.upgrading[k]; ok && cur == m {
			delete(r.upgrading, k)
		}
		r.mu.Unlock()
		return time.Time{}, false
	}
	return m.until, true
}

func (r *Resolver) stillUpgrading(name string) bool {
	_, ok := r.Upgrading(name)
	return ok
}

// Forget drops a revoked server's gate entry (it holds nothing once its jobs ended).
func (r *Resolver) Forget(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := strings.ToLower(name)
	if g := r.gates[k]; g != nil && g.inUse == 0 && !g.exclusive {
		delete(r.gates, k)
	}
	delete(r.upgrading, k)
}

// InUse reports how many jobs and syncs hold a server's gate (for the Servers page and tests).
func (r *Resolver) InUse(name string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if g := r.gates[strings.ToLower(name)]; g != nil {
		return g.inUse
	}
	return 0
}

// boundCaller runs ops on one session and never on another: once the session is replaced or
// closed every later op fails ErrServerDisconnected, also after the server reconnected (the
// job's candidate and state belong to the old session's view; the new session's sync settles
// them). A session replaced by a renewal or an upgrade is a disconnect, never a revocation.
type boundCaller struct {
	r    *Resolver
	s    *hub.Session
	name string
}

func (b *boundCaller) gone() bool {
	select {
	case <-b.s.Closed():
		return true
	default:
	}
	return b.r.cfg.Hub.Replaced(b.s)
}

// revokedReadTimeout bounds the registry read of revokedByRegistry, the same bound as the hub's
// recheckTimeout (internal/hub/identity.go).
var revokedReadTimeout = 2 * time.Second

// revokedByRegistry reports whether the registry says this server is no longer enrolled. It is
// true only when the row was read and its state is not enrolled; a read error of any kind
// (including not-found and a timeout) is "no", so it never claims a revoke nobody read. The error
// is logged with the server's name only; its text reaches no message, reason or audit row. A
// replaced certificate (a renewal, an upgrade) leaves the row enrolled, so it is never a revoke.
func (b *boundCaller) revokedByRegistry(ctx context.Context) bool {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokedReadTimeout)
	defer cancel()
	row, gerr := b.r.cfg.Servers.Get(rctx, b.name)
	if gerr != nil {
		b.r.cfg.Log.Warn("could not read the server's registry row to tell a revoke from a disconnect", "server", b.name)
		return false
	}
	return row.State != servers.StateEnrolled
}

// goneErr is the error for a call or log read whose session has already ended before anything was
// sent: revoked when the registry says so, else notSent (ErrNotSent for a call, or a plain
// disconnect for logsOnce).
func (b *boundCaller) goneErr(ctx context.Context, notSent error) error {
	if b.revokedByRegistry(ctx) {
		return serr(b.name, ErrServerRevoked)
	}
	return serr(b.name, notSent)
}

func (b *boundCaller) Call(ctx context.Context, op string, args any, onLine func(agent.Line)) (json.RawMessage, error) {
	if b.gone() {
		return nil, b.goneErr(ctx, ErrNotSent)
	}
	raw, err := b.s.Call(ctx, op, args, onLine)
	if err != nil {
		return nil, b.mapErr(ctx, err)
	}
	return raw, nil
}

func (b *boundCaller) logs(ctx context.Context, container string, tail int) (io.ReadCloser, error) {
	if b.gone() {
		return nil, b.goneErr(ctx, ErrNotSent)
	}
	rc, err := b.s.Logs(ctx, container, tail)
	if err != nil {
		return nil, b.mapErr(ctx, err)
	}
	return rc, nil
}

func (b *boundCaller) logsOnce(ctx context.Context, container string, tail int) (io.ReadCloser, error) {
	if b.gone() {
		return nil, b.goneErr(ctx, ErrServerDisconnected)
	}
	rc, err := b.s.LogsOnce(ctx, container, tail)
	if err != nil {
		return nil, b.mapErr(ctx, err)
	}
	return rc, nil
}

func (b *boundCaller) logsWindow(ctx context.Context, container string, tail int, win agent.LogWindow) (io.ReadCloser, error) {
	if b.gone() {
		return nil, b.goneErr(ctx, ErrServerDisconnected)
	}
	rc, err := b.s.LogsWindow(ctx, container, tail, win)
	if errors.Is(err, hub.ErrNoPastLogs) || errors.Is(err, hub.ErrAgentConnecting) {
		return nil, err // the agent's age, or not known yet: not the connection
	}
	if err != nil {
		return nil, b.mapErr(ctx, err)
	}
	return rc, nil
}

// mapErr turns the hub's errors into the resolver's: ErrRevoked and a closed session become
// "revoked" only when the registry says so (revokedByRegistry), and "disconnected" otherwise
// (a replaced certificate, a registry read error); a closed session is a disconnect whatever the
// transport said (an agent's own refusal stays itself).
func (b *boundCaller) mapErr(ctx context.Context, err error) error {
	var oe *agent.OpError
	if errors.As(err, &oe) || ctx.Err() != nil {
		return err
	}
	if errors.Is(err, hub.ErrRevoked) {
		if b.revokedByRegistry(ctx) {
			return serr(b.name, ErrServerRevoked)
		}
		// The hub refused before sending anything (hub.go): nothing went out.
		return serr(b.name, ErrNotSent)
	}
	if b.gone() && !errors.Is(err, hub.ErrOpTimeout) && !errors.Is(err, hub.ErrAgentProtocol) {
		if b.revokedByRegistry(ctx) {
			return serr(b.name, ErrServerRevoked)
		}
		return serr(b.name, ErrServerDisconnected)
	}
	return err
}

// syncFailure is ErrServerSyncing carrying the sync's own reason (still transient: a retry of
// the sync, or the next connect, may finish it).
func syncFailure(msg string) error {
	return fmt.Errorf("%w (its last check failed: %s)", ErrServerSyncing, msg)
}
