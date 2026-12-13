// Package hub is the server side of agent connections: a WebSocket endpoint
// whose connection carries a yamux session in which the server opens streams.
package hub

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"regexp"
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

var agentIDRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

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
	// failed token checks.
	AuthFailuresPerMinute = 5
	AuthFailureBurst      = 10
)

// ErrTooManyStreams is returned when a session already has MaxServerStreams open.
var ErrTooManyStreams = errors.New("hub: too many open streams to this agent")

// Hub tracks connected agents.
type Hub struct {
	ctx       context.Context
	tokenHash [sha256.Size]byte
	hasToken  bool
	log       *slog.Logger

	maxSessions  int
	localVersion string
	specFor      func(string) (agent.OpSpec, bool)

	// compare checks a presented token; replaced by tests to count calls.
	compare  func(tok string) bool
	fails    *limits.Keyed // failed token checks per client IP
	failLogs *limits.Keyed // one auth-failure log line per IP per minute
	// protoLogs: one protocol-violation line per op name per minute.
	protoLogs *limits.Keyed

	// reg and ca enable enrolled servers (WithRegistry); nil keeps Phase 1 behaviour.
	reg Registry
	ca  *pki.Manager

	mu       sync.Mutex
	seq      uint64
	sessions map[string]*Session
	slots    map[string]int // remote session slots in use, per agent id
}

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
// shutdown cannot close. An empty token disables remote connections.
func New(ctx context.Context, token string, log *slog.Logger, opts ...Option) *Hub {
	h := &Hub{
		ctx: ctx, log: log, sessions: map[string]*Session{}, slots: map[string]int{},
		maxSessions: DefaultMaxSessions, specFor: agent.SpecFor,

		fails:     limits.NewKeyed(AuthFailuresPerMinute, AuthFailureBurst, limits.MaxKeys, nil),
		failLogs:  limits.NewKeyed(1, 1, limits.MaxKeys, nil),
		protoLogs: limits.NewKeyed(1, 1, limits.MaxKeys, nil),
	}
	if token != "" {
		h.tokenHash, h.hasToken = sha256.Sum256([]byte(token)), true
	}
	h.compare = func(tok string) bool {
		got := sha256.Sum256([]byte(tok))
		return subtle.ConstantTimeCompare(got[:], h.tokenHash[:]) == 1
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

	// cred is the certificate a session authenticated with (zero for the shared token
	// and the local agent); recheck, when set, asks the registry again before every op.
	cred    credential
	recheck func(context.Context) error
}

// Info describes a session for the debug listing.
type Info struct {
	ID    string    `json:"id"`
	Seq   uint64    `json:"seq"`
	Since time.Time `json:"since"`
	// Serial is the certificate serial of an enrolled server's session ("" for the
	// shared token), so a list can show "connected" only for the current certificate.
	Serial       string `json:"serial,omitempty"`
	AgentVersion string `json:"agent_version,omitempty"`
}

func (h *Hub) authorized(r *http.Request) bool {
	if !h.hasToken {
		return false
	}
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return false
	}
	return h.compare(tok)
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

// ServeHTTP handles GET /agent/connect. The handler blocks for the whole
// session; its context derives from the hub's lifetime context.
//
// Order of checks (each refuses before the next, more expensive, step):
//  1. the per-IP auth-failure limiter (429): a limited IP never reaches the compare;
//  2. the bearer-token compare, constant time (401, counted as a failure);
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
		// from ?id=, and the registry must hold exactly this certificate. This path does
		// not depend on the shared token.
		ident, err := h.authCert(r.Context(), r.TLS.PeerCertificates)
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
		id, cred = ident.Name, credential{serial: ident.Serial, sha: ident.SHA256}
	} else {
		if !h.hasToken {
			if h.reg == nil {
				http.Error(w, "agent connections are disabled", http.StatusServiceUnavailable)
			} else {
				http.Error(w, "this hub accepts only enrolled servers (connect with the server's certificate)", http.StatusUnauthorized)
			}
			return
		}
		if !h.authorized(r) {
			h.refuse(w, ip, http.StatusUnauthorized, "unauthorized")
			return
		}
		id = r.URL.Query().Get("id")
		if !agentIDRe.MatchString(id) || reservedID(id) {
			http.Error(w, "bad agent id", http.StatusBadRequest)
			return
		}
		// The shared token never speaks for a registered name, in any case or state
		// (security open item #3).
		if err := h.tokenNameFree(r.Context(), id); err != nil {
			if errors.Is(err, ErrRegistryUnavailable) {
				w.Header().Set("Retry-After", "30")
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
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

// attach is Attach plus the peer's limiting key (an IP, never a token), used
// only in log lines.
func (h *Hub) attach(ctx context.Context, id, remote string, conn net.Conn, keepAlive time.Duration) error {
	return h.attachAs(ctx, id, remote, conn, keepAlive, credential{})
}

// attachAs is attach for a session with a known credential (a certificate, or the
// shared token when cred is zero).
func (h *Hub) attachAs(ctx context.Context, id, remote string, conn net.Conn, keepAlive time.Duration, cred credential) error {
	ys, err := yamux.Client(agent.GuardPings(conn), agent.YamuxConfig(keepAlive))
	if err != nil {
		return fmt.Errorf("yamux client: %w", err)
	}
	h.mu.Lock()
	h.seq++
	s := &Session{ID: id, Seq: h.seq, Since: time.Now(), ys: ys, sem: make(chan struct{}, streamCap(id)), remote: remote, specFor: h.specFor,
		log: h.log, protoLogs: h.protoLogs, helloDone: make(chan struct{}), cred: cred}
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
	if old != nil {
		h.log.Warn("agent session replaced by a new connection", "agent", id, "old_remote", old.remote, "new_remote", remote)
		old.ys.Close()
	}
	// The registry is read again now that the session is visible: a revoke (or a
	// servers add for a token session's name) that ran between the check in ServeHTTP
	// and here found nothing to disconnect, so it is caught here instead.
	if s.recheck != nil {
		rctx, cancel := context.WithTimeout(ctx, recheckTimeout)
		err := s.recheck(rctx)
		cancel()
		if err != nil {
			// Closed either way (a session must not outlive a check it could not pass);
			// the log says which it was.
			msg := "agent session refused after connect"
			if errors.Is(err, ErrRegistryUnavailable) {
				msg = "agent session closed after connect: the server registry could not be read"
			}
			h.log.Warn(msg, "agent", id, "reason", err.Error())
			ys.Close()
		}
	}
	h.log.Info("agent connected", "agent", id, "remote", remote, "enrolled", cred.serial != "")
	// Agents never open streams to the hub, so the first one is a protocol
	// violation: end the session (and log once). Merely closing the stream is
	// not enough: yamux keeps an accepted-then-closed stream and its buffered
	// data until the close timeout, which an agent could use to pin memory.
	var drain sync.WaitGroup
	if id != LocalID {
		drain.Go(func() { s.hello(ctx) })
	}

	drain.Go(func() {
		if _, err := ys.AcceptStream(); err == nil {
			h.log.Warn("agent opened a stream; ending its session (protocol violation)", "agent", id, "remote", remote)
			ys.Close()
		}
	})
	defer func() {
		ys.Close()
		drain.Wait()
		h.mu.Lock()
		if h.sessions[key(id)] == s {
			delete(h.sessions, key(id))
		}
		h.mu.Unlock()
		h.log.Info("agent disconnected", "agent", id)
	}()
	select {
	case <-ys.CloseChan():
	case <-ctx.Done():
	}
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
		out = append(out, Info{ID: s.ID, Seq: s.Seq, Since: s.Since, Serial: s.cred.serial, AgentVersion: s.AgentVersion()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Logs opens a log stream that follows new output. Closing the returned stream
// half-closes (FIN) it; the agent cancels its Docker request when it sees that.
// Cancelling ctx closes it.
func (s *Session) Logs(ctx context.Context, container string, tail int) (io.ReadCloser, error) {
	return s.logs(ctx, container, tail, true)
}

// LogsOnce is Logs that ends after the tail (follow=false). It needs a v1
// session: the `follow` field is never sent to a v0 agent, which would refuse
// it, so on a v0 or not-yet-negotiated session it fails with ErrNeedsV1.
func (s *Session) LogsOnce(ctx context.Context, container string, tail int) (io.ReadCloser, error) {
	return s.logs(ctx, container, tail, false)
}

// ErrNeedsV1 is returned for an op or option that needs protocol v1 on a
// session that is v0 (an M1/M2 agent) or whose handshake has not finished.
var ErrNeedsV1 = errors.New("hub: this agent does not support this operation (protocol v0)")

func (s *Session) logs(ctx context.Context, container string, tail int, follow bool) (io.ReadCloser, error) {
	op := agent.Op{Op: agent.OpLogs, Container: container, Tail: tail}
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
	return st, nil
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
	raw, err := s.call(ctx, agent.OpHello, agent.HelloArgs{HubMaxV: agent.ProtocolVersion}, nil, true)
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
	// certificate (plan 0031 D2); a shared-token session never gets one. This follows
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
