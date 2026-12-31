// Package hub is the server side of agent connections: a WebSocket endpoint
// whose connection carries a yamux session in which the server opens streams.
package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/limits"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

// LocalID is the id of the in-process local agent. Remote agents may not use
// it (or any case variant), so they cannot replace or impersonate the local agent.
const LocalID = "local"

func reservedID(id string) bool { return strings.EqualFold(id, LocalID) }

// Limits (plan 0002 M1 step 6).
const (
	// DefaultMaxSessions is the default cap on remote agent sessions.
	DefaultMaxSessions = 16
	// MaxServerStreams bounds the streams the hub has open to the local
	// in-process session.
	MaxServerStreams = 32
	// MaxRemoteStreams bounds the streams the hub has open to one remote agent
	// session, plus the one transient `hello` stream per session that takes no slot:
	// 16 sessions x 9 x 256 KiB (yamux's minimum window) = 36 MiB worst case;
	// it holds because an agent-opened stream ends the session (see docs/security.md row 8).
	MaxRemoteStreams = 8
	// AuthFailuresPerMinute and AuthFailureBurst shape the per-IP limiter on
	// failed credential checks.
	AuthFailuresPerMinute = 5
	AuthFailureBurst      = 10
)

// ErrTooManyStreams is returned when a session already has MaxServerStreams open.
var ErrTooManyStreams = errors.New("hub: too many open streams to this agent")

// Hub tracks connected agents.
type Hub struct {
	ctx context.Context
	log *slog.Logger

	maxSessions  int
	localVersion string
	specFor      func(string) (agent.OpSpec, bool)

	fails    *limits.Keyed // failed credential checks per client IP
	failLogs *limits.Keyed // one auth-failure log line per IP per minute
	// protoLogs: one protocol-violation line per op name per minute.
	protoLogs *limits.Keyed

	// reg and ca enable enrolled servers (WithRegistry); nil keeps Phase 1 behaviour.
	reg Registry
	ca  *pki.Manager
	// signals receives the takeover signals (plan 0033 D4); nil sends none.
	signals   func(Signal)
	pingBound time.Duration

	// hooks are called for enrolled sessions that passed the post-attach re-check (plan 0031
	// D6 item 4); syncSem is the global cap on concurrent syncs (F8).
	hooks   Hooks
	syncSem chan struct{}

	mu       sync.Mutex
	seq      uint64
	sessions map[string]*Session
	slots    map[string]int // remote session slots in use, per agent id
}

// MaxConcurrentSyncs is the global cap on syncs running at once (plan 0031 footprint note
// F8): each holds a few MB transiently, so a reconnect burst of many servers syncs in waves.
const MaxConcurrentSyncs = 4

// Hooks are called for an enrolled session that passed the post-attach registry re-check;
// a session the re-check closed gets neither.
type Hooks struct {
	// OnAttach runs on the session's existing hello goroutine, right after `hello`. ctx
	// ends when the session closes (it is also bounded by the hub's lifetime), and a
	// slot of the global sync cap is held while it runs. It must return when ctx ends.
	OnAttach func(ctx context.Context, s *Session)
	// Ready, if set, is closed when OnAttach may run (no update trial is pending). The wait for
	// it comes BEFORE the wait for a slot, so a waiting session holds none.
	Ready <-chan struct{}
	// OnDetach runs once when the session has ended, after OnAttach has returned.
	OnDetach func(s *Session)
}

// WithHooks sets the session hooks (the deploy package's server sync).
func WithHooks(hk Hooks) Option { return func(h *Hub) { h.hooks = hk } }

func streamCap(id string) int {
	if id == LocalID {
		return MaxServerStreams
	}
	return MaxRemoteStreams
}

// Option configures New.
type Option func(*Hub)

// WithLocalVersion sets the build version reported for the in-process local
// agent, which is never sent a `hello` (it is this binary).
func WithLocalVersion(v string) Option { return func(h *Hub) { h.localVersion = v } }

// withSpecFor replaces the op table every session built by this hub looks ops
// up in; tests only, so a test can add ops or shorten the hello timeout without
// touching a live session.
func withSpecFor(f func(string) (agent.OpSpec, bool)) Option {
	return func(h *Hub) { h.specFor = f }
}

// WithMaxSessions sets the remote session cap (default DefaultMaxSessions).
func WithMaxSessions(n int) Option { return func(h *Hub) { h.maxSessions = n } }

// New creates a hub. ctx is the server's lifetime context: cancelling it closes
// every session, including hijacked WebSocket connections that http.Server
// shutdown cannot close. Without WithRegistry remote connections are disabled.
func New(ctx context.Context, log *slog.Logger, opts ...Option) *Hub {
	h := &Hub{
		ctx: ctx, log: log, sessions: map[string]*Session{}, slots: map[string]int{},
		maxSessions: DefaultMaxSessions, specFor: agent.SpecFor, pingBound: defaultPingBound,

		syncSem:   make(chan struct{}, MaxConcurrentSyncs),
		fails:     limits.NewKeyed(AuthFailuresPerMinute, AuthFailureBurst, limits.MaxKeys, nil),
		failLogs:  limits.NewKeyed(1, 1, limits.MaxKeys, nil),
		protoLogs: limits.NewKeyed(1, 1, limits.MaxKeys, nil),
	}
	for _, o := range opts {
		o(h)
	}
	return h
}

// Session is one connected agent.
type Session struct {
	ID    string
	Seq   uint64
	Since time.Time
	ys    *yamux.Session
	sem   chan struct{} // stream slots: MaxServerStreams (local) or MaxRemoteStreams
	// remote is the peer's address for log lines ("in-process" for the local agent).
	remote string
	// specFor looks up an op's spec; agent.SpecFor, replaced only by tests.
	specFor func(string) (agent.OpSpec, bool)

	log       *slog.Logger
	protoLogs *limits.Keyed // one protocol-violation log line per op name per minute
	// version is the negotiated protocol version: 0 until `hello` succeeds, and
	// 0 for an M1/M2 agent (logs only). It only ever enables v1 ops the op table
	// already allows this session; it never widens the remote op set.
	version   atomic.Int32
	agentMu   sync.Mutex
	agentVer  string
	helloDone chan struct{} // closed when the handshake has finished (either way)
	helloOnce sync.Once

	// cred is the certificate a session authenticated with (zero for the local agent
	// and in-process test sessions); recheck, when set, asks the registry again before every op.
	cred    credential
	recheck func(context.Context) error

	// The sync's state (plan 0031 D6): synced is closed when the session's sync has
	// finished; syncing stops a second concurrent sync; facts is what the sync learned.
	synced     chan struct{}
	syncedOnce sync.Once
	syncing    atomic.Bool
	// failed is closed by the first failed sync attempt of this session (syncErr says why), so a
	// job that waits for the sync fails at once with that reason instead of waiting out the wait.
	failed     chan struct{}
	failedOnce sync.Once
	syncErrMu  sync.Mutex
	syncErr    string
	factsMu    sync.Mutex
	facts      Facts
}

// Facts is what a session's sync learned about its agent: whether `server_info` answered
// (an agent older than M10b does not), the instance id and capabilities it reported, and
// whether the instance differs from the one the registry recorded.
type Facts struct {
	HasInfo         bool
	Instance        string
	Caps            []string
	InstanceChanged bool
}

// HasCap reports whether the agent listed capability c.
func (f Facts) HasCap(c string) bool {
	for _, x := range f.Caps {
		if x == c {
			return true
		}
	}
	return false
}

// Facts returns what the sync learned (the zero value before it did).
func (s *Session) Facts() Facts {
	s.factsMu.Lock()
	defer s.factsMu.Unlock()
	f := s.facts
	f.Caps = append([]string(nil), f.Caps...)
	return f
}

// SetFacts records what the sync learned.
func (s *Session) SetFacts(f Facts) {
	f.Caps = append([]string(nil), f.Caps...)
	s.factsMu.Lock()
	s.facts = f
	s.factsMu.Unlock()
}

// Synced is closed when this session's sync has finished. A session replaced by a new
// connection has its own channel, so a wait is bound to one Seq.
func (s *Session) Synced() <-chan struct{} { return s.synced }

// MarkSynced closes Synced (once).
func (s *Session) MarkSynced() { s.syncedOnce.Do(func() { close(s.synced) }) }

// SyncFailed records that a sync attempt of this session ended without finishing, with the
// (cleaned) reason; it wakes everyone waiting for Synced. A later successful attempt still
// closes Synced.
func (s *Session) SyncFailed(reason string) {
	s.syncErrMu.Lock()
	s.syncErr = reason
	s.syncErrMu.Unlock()
	s.failedOnce.Do(func() { close(s.failed) })
}

// SyncFailures is closed once an attempt of this session's sync has failed.
func (s *Session) SyncFailures() <-chan struct{} { return s.failed }

// SyncError is the reason of the last failed attempt ("" for none).
func (s *Session) SyncError() string {
	s.syncErrMu.Lock()
	defer s.syncErrMu.Unlock()
	return s.syncErr
}

// BeginSync claims the session's one sync slot; false when a sync is running already.
func (s *Session) BeginSync() bool { return s.syncing.CompareAndSwap(false, true) }

// Syncing reports whether a sync of this session is running.
func (s *Session) Syncing() bool { return s.syncing.Load() }

// EndSync releases it.
func (s *Session) EndSync() { s.syncing.Store(false) }

// Closed is closed when the session's connection has ended.
func (s *Session) Closed() <-chan struct{} { return s.ys.CloseChan() }

// Serial is the certificate serial the session authenticated with ("" for the local
// agent).
func (s *Session) Serial() string { return s.cred.serial }

// CertKeyIs reports whether spki (DER) is the public key of the certificate the session
// authenticated with.
func (s *Session) CertKeyIs(spki []byte) bool {
	return len(s.cred.spki) != 0 && bytes.Equal(s.cred.spki, spki)
}

// Replaced reports whether s is no longer the hub's current session for its name.
func (h *Hub) Replaced(s *Session) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[key(s.ID)] != s
}

// SyncSlot takes one slot of the global sync cap, or returns when ctx ends. The release
// function must be called once.
func (h *Hub) SyncSlot(ctx context.Context) (release func(), err error) {
	select {
	case h.syncSem <- struct{}{}:
		return func() { <-h.syncSem }, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// Info describes a session for the debug listing.
type Info struct {
	ID    string    `json:"id"`
	Seq   uint64    `json:"seq"`
	Since time.Time `json:"since"`
	// Serial is the certificate serial of an enrolled server's session ("" for the
	// local agent), so a list can show "connected" only for the current certificate.
	Serial       string `json:"serial,omitempty"`
	AgentVersion string `json:"agent_version,omitempty"`
	// Synced: this session's sync has finished.
	Synced bool `json:"synced,omitempty"`
}

// reserve claims a session slot for id. Reconnecting under an id that already
// holds a slot does not need a new one, so an agent re-dialing before the hub
// notices its dead session is not refused at the cap.
func (h *Hub) reserve(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	k := key(id)
	if h.slots[k] == 0 && len(h.slots) >= h.maxSessions {
		return false
	}
	h.slots[k]++
	return true
}

func (h *Hub) release(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	k := key(id)
	if h.slots[k]--; h.slots[k] <= 0 {
		delete(h.slots, k)
	}
}

// tokenRemovedText is the answer to a connection with no client certificate.
func tokenRemovedText(version string) string {
	if version == "" {
		version = "this release"
	}
	return "the shared agent token was removed in ServerDock " + version + ": enroll this server (docs/guides/add-a-server.md)"
}

// ServeHTTP handles GET /agent/connect. The handler blocks for the whole
// session; its context derives from the hub's lifetime context.
//
// Order of checks (each refuses before the next, more expensive, step):
//  1. the per-IP auth-failure limiter (429): a limited IP never reaches the compare;
//  2. the client certificate and the registry (401, counted as a failure); a connection with
//     no client certificate is answered 401 with the removal text of the shared agent token,
//     and counted too;
//  3. the session cap (503);
//  4. websocket.Accept, the only step that upgrades the connection.
//
// (Concurrent handshakes per client IP are bounded one layer down, by the
// listener's per-IP connection cap, so there is no separate handshake counter.)
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ip := limits.ClientIP(r) // direct TLS listener, no proxy mark: X-Forwarded-For is ignored
	if blocked, retry := h.fails.Blocked(ip); blocked {
		w.Header().Set("Retry-After", strconv.Itoa(int(retry/time.Second)+1))
		http.Error(w, "too many failed attempts", http.StatusTooManyRequests)
		return
	}
	var id string
	var cred credential
	if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
		// An enrolled server (plan 0028 D5): its name comes from the certificate, never
		// from the request, and the registry must hold exactly this certificate.
		ident, cr, err := h.authCert(r.Context(), r.TLS.PeerCertificates, ip)
		switch {
		case errors.Is(err, ErrRegistryUnavailable):
			// Not the agent's fault: no count on the limiter, and not a refusal.
			h.log.Warn("agent connection: the server registry could not be read", "client", ip)
			w.Header().Set("Retry-After", "30")
			http.Error(w, "the server registry could not be read; try again", http.StatusServiceUnavailable)
			return
		case errors.Is(err, errNotRegistered):
			// The key is signed by our CA, so this is not guessing: answer honestly but do
			// not count it, or a stale agent behind a shared address locks others out.
			if h.failLogs.Take(ip) {
				h.log.Warn("agent certificate no longer registered", "client", ip)
			}
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		case err != nil:
			h.refuse(w, ip, http.StatusUnauthorized, err.Error())
			return
		}
		id, cred = ident.Name, cr
	} else {
		if h.reg == nil {
			http.Error(w, "agent connections are disabled", http.StatusServiceUnavailable)
			return
		}
		// The shared agent token was removed (plan 0031 D13): say so, and count it, so a
		// stale agent behind this address does not retry in a tight loop.
		h.refuse(w, ip, http.StatusUnauthorized, tokenRemovedText(h.localVersion))
		return
	}
	if !h.reserve(id) {
		w.Header().Set("Retry-After", "30")
		http.Error(w, "too many agent sessions", http.StatusServiceUnavailable)
		return
	}
	defer h.release(id)
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept already replied
	}
	defer c.CloseNow()
	sctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	nc := websocket.NetConn(sctx, c, websocket.MessageBinary)
	if err := h.attachAs(sctx, id, ip, nc, agent.DefaultKeepAlive, cred); err != nil {
		h.log.Warn("agent session ended", "agent", id, "err", err)
	}
}

// Attach runs a yamux client session over conn and blocks until it ends or ctx
// is cancelled. A new session with the same id replaces the old one.
func (h *Hub) Attach(ctx context.Context, id string, conn net.Conn, keepAlive time.Duration) error {
	return h.attach(ctx, id, "in-process", conn, keepAlive)
}

// attach is Attach plus the peer's limiting key (an IP, never a credential), used
// only in log lines.
func (h *Hub) attach(ctx context.Context, id, remote string, conn net.Conn, keepAlive time.Duration) error {
	return h.attachAs(ctx, id, remote, conn, keepAlive, credential{})
}

// attachAs is attach for a session with a known credential (a certificate; zero for the
// local agent and in-process test sessions).
func (h *Hub) attachAs(ctx context.Context, id, remote string, conn net.Conn, keepAlive time.Duration, cred credential) error {
	ys, err := yamux.Client(agent.GuardPings(conn), agent.YamuxConfig(keepAlive))
	if err != nil {
		return fmt.Errorf("yamux client: %w", err)
	}
	h.mu.Lock()
	h.seq++
	s := &Session{ID: id, Seq: h.seq, Since: time.Now(), ys: ys, sem: make(chan struct{}, streamCap(id)), remote: remote, specFor: h.specFor,
		log: h.log, protoLogs: h.protoLogs, helloDone: make(chan struct{}), synced: make(chan struct{}), failed: make(chan struct{}), cred: cred}
	if id != LocalID && h.reg != nil {
		s.recheck = func(ctx context.Context) error { return h.stillValid(ctx, s) }
	}
	if id == LocalID {
		// The local agent is this binary: it is never at v0 and is not asked.
		s.version.Store(agent.ProtocolVersion)
		s.agentVer = agent.CleanText(h.localVersion, agent.MaxAgentVersion)
		s.helloOnce.Do(func() { close(s.helloDone) })
	}
	old := h.sessions[key(id)]
	h.sessions[key(id)] = s
	h.mu.Unlock()
	// A second live connection for one name (plan 0033 D4). The ping goes to the old session only
	// when its address differs, and only now that h.mu is released: Get, List, Disconnect and every
	// other attach go on meanwhile. An answer means two agents hold the name at once; no answer
	// means the old connection was dead (a NAT rebinding, a reboot), which is information only.
	concurrent := false
	if old != nil {
		_, renewable := h.reg.(RenewalRegistry)
		if renewable && id != LocalID && cred.serial != "" && old.cred.serial != "" && old.remote != remote {
			concurrent = pingAnswered(old, h.pingBound)
		}
		switch {
		case concurrent:
			h.log.Warn("two live connections for one server; the old one is closed", "agent", id, "old_remote", old.remote, "new_remote", remote)
		case old.remote != remote:
			h.log.Info("agent session replaced by a new connection from a new address (the old one did not answer)", "agent", id, "old_remote", old.remote, "new_remote", remote)
		default:
			h.log.Warn("agent session replaced by a new connection", "agent", id, "old_remote", old.remote, "new_remote", remote)
		}
		old.ys.Close()
	}
	// The registry is read again now that the session is visible: a revoke (or a
	// re-enrollment) that ran between the check in ServeHTTP
	// and here found nothing to disconnect, so it is caught here instead.
	passed := true
	if s.recheck != nil {
		rctx, cancel := context.WithTimeout(ctx, recheckTimeout)
		err := s.recheck(rctx)
		cancel()
		if err != nil {
			// Closed either way (a session must not outlive a check it could not pass);
			// the log says which it was.
			passed = false
			msg := "agent session refused after connect"
			if errors.Is(err, ErrRegistryUnavailable) {
				msg = "agent session closed after connect: the server registry could not be read"
			}
			h.log.Warn(msg, "agent", id, "reason", err.Error())
			ys.Close()
		}
	}
	// A session that authenticated with the next certificate is promoted only now, after the
	// re-check, and before `hello` starts: an agent that has received `hello` and only then moves
	// its files knows the hub has already committed the same promotion (plan 0033 D3).
	if passed && !h.promote(ctx, s) {
		passed = false
		ys.Close()
	}
	if passed {
		h.noteConnect(ctx, s, old, concurrent)
		h.log.Info("agent connected", "agent", id, "remote", remote, "enrolled", cred.serial != "")
	}
	// The session context ends when the connection closes (plan 0031 R0031-2, Y2): the
	// request context does not, so it is cancelled from the AcceptStream goroutine below
	// and right after the select at the end. No context.AfterFunc and no extra goroutine.
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	hooked := passed && id != LocalID && cred.serial != ""
	// Agents never open streams to the hub, so the first one is a protocol
	// violation: end the session (and log once). Merely closing the stream is
	// not enough: yamux keeps an accepted-then-closed stream and its buffered
	// data until the close timeout, which an agent could use to pin memory.
	var drain sync.WaitGroup
	if id != LocalID {
		drain.Go(func() {
			s.hello(sctx)
			if hooked && h.hooks.OnAttach != nil && sctx.Err() == nil {
				h.runAttach(sctx, s)
			}
		})
	}

	drain.Go(func() {
		if _, err := ys.AcceptStream(); err == nil {
			h.log.Warn("agent opened a stream; ending its session (protocol violation)", "agent", id, "remote", remote)
			ys.Close()
		}
		cancel() // the session is over: stop anything running on sctx
	})
	defer func() {
		ys.Close()
		cancel()
		drain.Wait()
		h.mu.Lock()
		if h.sessions[key(id)] == s {
			delete(h.sessions, key(id))
		}
		h.mu.Unlock()
		if hooked && h.hooks.OnDetach != nil {
			h.hooks.OnDetach(s)
		}
		if passed {
			h.log.Info("agent disconnected", "agent", id)
		}
	}()
	select {
	case <-ys.CloseChan():
	case <-ctx.Done():
	}
	cancel() // before drain.Wait() in the defer
	return nil
}

// runAttach runs OnAttach under a slot of the global sync cap. The wait for a slot ends
// with the session context, so a session that closes while it waits returns at once.
func (h *Hub) runAttach(ctx context.Context, s *Session) {
	if h.hooks.Ready != nil { // an update trial: nothing acts on a server until it has passed
		select {
		case <-h.hooks.Ready:
		case <-ctx.Done():
			return
		}
	}
	release, err := h.SyncSlot(ctx)
	if err != nil {
		return
	}
	slot := &Slot{h: h, release: release, held: true}
	defer slot.Release()
	h.hooks.OnAttach(context.WithValue(ctx, slotKey{}, slot), s)
}

type slotKey struct{}

// Slot is the hook's hold on the global sync cap. A hook that waits a long time before it tries
// again releases it meanwhile and takes one again before it goes on.
type Slot struct {
	h       *Hub
	release func()
	held    bool
}

// SlotOf returns the slot of the hook whose context ctx is (nil outside a hook).
func SlotOf(ctx context.Context) *Slot {
	s, _ := ctx.Value(slotKey{}).(*Slot)
	return s
}

// Release gives the slot back (a second call does nothing).
func (sl *Slot) Release() {
	if sl != nil && sl.held {
		sl.held = false
		sl.release()
	}
}

// Acquire takes a slot again; it waits until one is free or ctx ends.
func (sl *Slot) Acquire(ctx context.Context) error {
	if sl == nil || sl.held {
		return nil
	}
	r, err := sl.h.SyncSlot(ctx)
	if err != nil {
		return err
	}
	sl.release, sl.held = r, true
	return nil
}

// Get returns the current session for id.
func (h *Hub) Get(id string) (*Session, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.sessions[key(id)]
	return s, ok
}

// List returns connected agents sorted by id.
func (h *Hub) List() []Info {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]Info, 0, len(h.sessions))
	for _, s := range h.sessions {
		out = append(out, Info{ID: s.ID, Seq: s.Seq, Since: s.Since, Serial: s.cred.serial, AgentVersion: s.AgentVersion(), Synced: isClosed(s.synced)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Logs opens a log stream that follows new output. Closing the returned stream
// half-closes (FIN) it; the agent cancels its Docker request when it sees that.
// Cancelling ctx closes it.
func (s *Session) Logs(ctx context.Context, container string, tail int) (io.ReadCloser, error) {
	return s.logs(ctx, container, tail, true, agent.LogWindow{})
}

// LogsOnce is Logs that ends after the tail (follow=false). It needs a v1
// session: the `follow` field is never sent to a v0 agent, which would refuse
// it, so on a v0 or not-yet-negotiated session it fails with ErrNeedsV1.
func (s *Session) LogsOnce(ctx context.Context, container string, tail int) (io.ReadCloser, error) {
	return s.logs(ctx, container, tail, false, agent.LogWindow{})
}

// ErrNoPastLogs: the server's agent cannot read a log about a past time (no logs/1).
var ErrNoPastLogs = errors.New("hub: this server's agent cannot look at a past time yet")

// ErrAgentConnecting: the agent has just connected and has not said yet what it can do.
var ErrAgentConnecting = errors.New("hub: this server's agent has just connected; try again in a moment")

// LogsWindow is LogsOnce about a past time (plan 0047). An enrolled agent without logs/1 is
// never sent the fields. A stream that holds only agent.LogWindowFullLine says that there
// was too much output before win.Until.
func (s *Session) LogsWindow(ctx context.Context, container string, tail int, win agent.LogWindow) (io.ReadCloser, error) {
	if win == (agent.LogWindow{}) {
		return s.LogsOnce(ctx, container, tail)
	}
	if s.ID != LocalID && !s.Facts().HasCap(agent.CapLogs) {
		if !isClosed(s.synced) {
			return nil, ErrAgentConnecting
		}
		return nil, ErrNoPastLogs
	}
	return s.logs(ctx, container, tail, false, win)
}

// ErrNeedsV1 is returned for an op or option that needs protocol v1 on a
// session that is v0 (an M1/M2 agent) or whose handshake has not finished.
var ErrNeedsV1 = errors.New("hub: this agent does not support this operation (protocol v0)")

func (s *Session) logs(ctx context.Context, container string, tail int, follow bool, win agent.LogWindow) (io.ReadCloser, error) {
	op := agent.Op{Op: agent.OpLogs, Container: container, Tail: tail, Since: win.Since, Until: win.Until, Timestamps: win.Timestamps}
	if !follow {
		if err := s.waitHello(ctx); err != nil {
			return nil, err
		}
		if s.Version() < 1 {
			return nil, ErrNeedsV1
		}
		f := false
		op.Follow = &f // sent only to a v1 session; absent means follow
	}
	if err := op.Validate(); err != nil {
		return nil, err
	}
	st, err := s.open(agent.OpLogs)
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(op)
	_ = st.SetWriteDeadline(time.Now().Add(agent.WriteTimeout))
	if _, err := st.Write(append(b, '\n')); err != nil {
		st.Close()
		return nil, err
	}
	st.setStop(context.AfterFunc(ctx, st.shut))
	return logStream{st, s}, nil
}

// logStream is a log stream that does not end cleanly when the connection to the agent
// was lost: the multiplexer ends its streams then with a plain io.EOF, and what came is
// not all there was.
type logStream struct {
	*stream
	s *Session
}

func (l logStream) Read(p []byte) (int, error) {
	n, err := l.stream.Read(p)
	// The session is marked closed before it ends its streams.
	if errors.Is(err, io.EOF) && l.s.ys.IsClosed() {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// waitHello blocks until the handshake has finished or ctx ends, so a call
// made right after attach does not see a not-yet-negotiated v0.
func (s *Session) waitHello(ctx context.Context) error {
	select {
	case <-s.helloDone:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// Version is the negotiated protocol version (0 until `hello` succeeds; 0 for
// an M1/M2 agent).
func (s *Session) Version() int { return int(s.version.Load()) }

// AgentVersion is the agent's cleaned version string ("" for v0).
func (s *Session) AgentVersion() string {
	s.agentMu.Lock()
	defer s.agentMu.Unlock()
	return s.agentVer
}

// HelloDone is closed when the handshake has finished, successfully or not.
func (s *Session) HelloDone() <-chan struct{} { return s.helloDone }

// hello runs the handshake once per session. Any failure leaves the session at
// v0, the safe direction (no v1 op is sent): an M1/M2 agent answers with the
// error line its handleStream writes for a request it cannot parse, and that
// is not a protocol violation.
func (s *Session) hello(ctx context.Context) {
	defer s.helloOnce.Do(func() { close(s.helloDone) })
	raw, err := s.call(ctx, agent.OpHello, agent.HelloArgs{HubMaxV: agent.ProtocolVersion}, nil, true, nil, nil, nil)
	if err != nil {
		s.log.Debug("agent speaks protocol v0 (logs only)", "agent", s.ID, "err", err)
		return
	}
	var r agent.HelloResult
	if err := agent.DecodeArgs(raw, &r); err != nil || r.V < 1 {
		return
	}
	s.agentMu.Lock()
	s.agentVer = agent.CleanText(r.Agent, agent.MaxAgentVersion)
	s.agentMu.Unlock()
	s.version.Store(int32(min(r.V, agent.ProtocolVersion)))
}

// ErrLocalOnly is returned when an op is requested on a session whose scope does not
// allow it: an op that is neither RemoteOK nor (EnrolledOK on an enrolled session).
var ErrLocalOnly = errors.New("hub: this operation needs this server or an enrolled server")

// ErrUnknownOp is returned for an op name that is not in the agent's op table.
var ErrUnknownOp = errors.New("hub: unknown operation")

// open starts a stream for the named op. Every op goes through here, so the rule
// "remote agents are read-only until Phase 2" is enforced in one place: an op
// that is unknown is refused, and one that is not RemoteOK is refused unless the
// session is enrolled (EnrolledOK ops) or the in-process local agent (LocalID is reserved, and only
// runServer attaches it, over the in-memory pipe).
//
// A slot is released when the hub closes its end of the stream. yamux then
// tears the stream down within StreamCloseTimeout (10 s) even if the agent never
// closes its side, so streams that are closed-but-lingering are bounded by the
// hub's own open rate, which an agent cannot influence: opens happen only for an
// operator's request (the debug route today, the panel later).
func (s *Session) open(name string) (*stream, error) {
	return s.openStream(name, true)
}

// openStream is open; useSlot false is for `hello` only: one stream per
// session, bounded by its 5 s timeout, that must not take one of the
// operator-facing slots (a silent agent would otherwise hold one for 5 s).
func (s *Session) openStream(name string, useSlot bool) (*stream, error) {
	spec, ok := s.specFor(name)
	if !ok {
		return nil, ErrUnknownOp
	}
	if !spec.RemoteOK && !spec.EnrolledOK && s.ID != LocalID {
		return nil, ErrLocalOnly
	}
	if s.recheck != nil {
		ctx, cancel := context.WithTimeout(context.Background(), recheckTimeout)
		err := s.recheck(ctx)
		cancel()
		if errors.Is(err, ErrRegistryUnavailable) {
			// A database hiccup is not a revocation: fail this op, keep the session.
			s.log.Warn("agent op refused: the server registry could not be read", "agent", s.ID, "op", name)
			return nil, ErrRegistryUnavailable
		}
		if err != nil {
			s.log.Warn("agent session closed: its registration changed", "agent", s.ID, "reason", err.Error())
			s.ys.Close()
			return nil, ErrRevoked
		}
	}
	// An EnrolledOK op needs a session that authenticated with a registry-held
	// certificate (plan 0031 D2); a session with no certificate never gets one. This follows
	// the re-check above, so the registry has just confirmed that certificate.
	if !spec.RemoteOK && s.ID != LocalID && s.cred.serial == "" {
		return nil, ErrLocalOnly
	}
	if !useSlot {
		ys, err := s.ys.OpenStream()
		if err != nil {
			return nil, err
		}
		return &stream{Stream: ys, release: func() {}}, nil
	}
	select {
	case s.sem <- struct{}{}:
	default:
		return nil, ErrTooManyStreams
	}
	ys, err := s.ys.OpenStream()
	if err != nil {
		<-s.sem
		return nil, err
	}
	return &stream{Stream: ys, release: func() { <-s.sem }}, nil
}

type stream struct {
	*yamux.Stream
	release func()
	once    sync.Once

	mu   sync.Mutex
	stop func() bool // cancels the context watcher; set once, after open
}

func (s *stream) setStop(f func() bool) {
	s.mu.Lock()
	s.stop = f
	s.mu.Unlock()
}

// shut closes the stream and frees its slot. It never touches s.stop, so the
// context watcher can run it even while setStop is still being called.
func (s *stream) shut() {
	_ = s.Stream.Close()
	s.once.Do(s.release)
}

func (s *stream) Close() error {
	s.mu.Lock()
	stop := s.stop
	s.mu.Unlock()
	if stop != nil {
		stop()
	}
	s.shut()
	return nil
}

// DebugRoutes registers /debug/agents and /debug/agents/{id}/logs/{container}.
// Mount these only on the debug listener.
func (h *Hub) DebugRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /debug/agents", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(h.List())
	})
	mux.HandleFunc("GET /debug/agents/{id}/logs/{container}", func(w http.ResponseWriter, r *http.Request) {
		s, ok := h.Get(r.PathValue("id"))
		if !ok {
			http.Error(w, "no such agent", http.StatusNotFound)
			return
		}
		tail := 100
		if v := r.URL.Query().Get("tail"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				http.Error(w, "bad tail", http.StatusBadRequest)
				return
			}
			tail = n
		}
		rc, err := s.Logs(r.Context(), r.PathValue("container"), tail)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		defer rc.Close()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fl, _ := w.(http.Flusher)
		buf := make([]byte, 4096)
		for {
			n, err := rc.Read(buf)
			if n > 0 {
				if _, werr := w.Write(buf[:n]); werr != nil {
					return
				}
				if fl != nil {
					fl.Flush()
				}
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					h.log.Debug("log proxy ended", "err", err)
				}
				return
			}
		}
	})
}
