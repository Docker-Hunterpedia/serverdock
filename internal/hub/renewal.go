package hub

import (
	"context"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
)

// Certificate renewal on the hub side (plan 0033, ADR 0032): a session that presents an issued
// next certificate is promoted after the post-attach re-check, before `hello`; a replaced session
// from another address is pinged before it is closed, so that two live connections for one name
// can be told from a connection that died.

// RenewalRegistry is the part of *servers.Registry that renewal needs. A Registry that does not
// implement it (a test double) gets no promotion, no takeover signals and no next certificate.
type RenewalRegistry interface {
	AuthenticateCert(ctx context.Context, name, serial, sha string) (servers.CertAuth, error)
	PromoteCAS(ctx context.Context, name, curSerial, nextSerial string) (bool, error)
	NoteOldCert(ctx context.Context, name, serial string) (bool, error)
	NoteAddr(ctx context.Context, name, addr string) (prev string, changed bool, err error)
	NoteTakeover(ctx context.Context, name string) error
}

// SignalKind names what the hub saw.
type SignalKind string

const (
	// SignalTakeover: two live connections held one server's name at once (the old one answered a
	// ping). It pauses renewal.
	SignalTakeover SignalKind = "takeover"
	// SignalOldCert: a replaced certificate was presented more than 15 minutes after its promotion.
	// It pauses renewal.
	SignalOldCert SignalKind = "old_cert"
	// SignalAddrChanged: the server reconnected from a new address while its old session was
	// dead. Information only.
	SignalAddrChanged SignalKind = "addr_changed"
)

// Signal is a takeover signal for the panel and the alert engine. It carries addresses and a
// name, never a credential.
type Signal struct {
	Kind   SignalKind
	Server string
	// From and To are the old and new peer addresses (To only for the two connection signals; for
	// SignalOldCert From is the address that presented the old certificate).
	From, To string
}

// WithSignals sets the function that receives the signals (nil: none are sent). It must not block.
func WithSignals(f func(Signal)) Option { return func(h *Hub) { h.signals = f } }

func (h *Hub) signal(s Signal) {
	if h.signals != nil {
		h.signals(s)
	}
}

// defaultPingBound is how long a replaced session from another address has to answer a ping (D4).
const defaultPingBound = 5 * time.Second

// withPingBound shortens the bound; tests only.
func withPingBound(d time.Duration) Option { return func(h *Hub) { h.pingBound = d } }

// pingAnswered sends one yamux ping to old and reports whether it was answered. The wait is bounded
// by closing the session when the bound passes, which ends the ping. It never runs under h.mu.
func pingAnswered(old *Session, bound time.Duration) bool {
	t := time.AfterFunc(bound, func() { old.ys.Close() })
	defer t.Stop()
	_, err := old.ys.Ping()
	return err == nil
}

// promote makes the next certificate of s the current one (compare-and-set), and closes any other
// session of that name that holds an older serial. It reports whether the session may go on.
func (h *Hub) promote(ctx context.Context, s *Session) bool {
	rr, ok := h.reg.(RenewalRegistry)
	if !ok || !s.cred.next {
		return true
	}
	pctx, cancel := context.WithTimeout(ctx, recheckTimeout)
	done, err := rr.PromoteCAS(pctx, s.ID, s.cred.current, s.cred.serial)
	cancel()
	if err != nil {
		// A failed write is not a refusal: close before `hello`, promote nothing; the agent keeps
		// its next certificate and dials again with normal back-off.
		h.log.Warn("agent session closed after connect: the renewal could not be recorded", "agent", s.ID, "err", err.Error())
		return false
	}
	if !done {
		h.log.Warn("agent session refused after connect: its registration changed during the renewal", "agent", s.ID)
		return false
	}
	h.log.Info("agent certificate renewed", "agent", s.ID)
	h.mu.Lock()
	var other *Session
	if cur := h.sessions[key(s.ID)]; cur != nil && cur != s && cur.cred.serial != s.cred.serial {
		other = cur
	}
	h.mu.Unlock()
	if other != nil {
		other.ys.Close()
	}
	return true
}

// noteConnect records what a session that passed its re-check tells about the connection: a
// confirmed concurrent session (takeover) and the address it came from (information only). A
// failed write is logged and never closes the session.
func (h *Hub) noteConnect(ctx context.Context, s, old *Session, concurrent bool) {
	rr, ok := h.reg.(RenewalRegistry)
	if !ok || s.ID == LocalID || s.cred.serial == "" {
		return
	}
	wctx, cancel := context.WithTimeout(ctx, recheckTimeout)
	defer cancel()
	if concurrent {
		if err := rr.NoteTakeover(wctx, s.ID); err != nil {
			h.log.Warn("a takeover signal could not be recorded", "agent", s.ID, "err", err.Error())
		}
		h.signal(Signal{Kind: SignalTakeover, Server: s.ID, From: old.remote, To: s.remote})
	}
	if prev, changed, err := rr.NoteAddr(wctx, s.ID, s.remote); err != nil {
		h.log.Warn("a server's address could not be recorded", "agent", s.ID, "err", err.Error())
	} else if changed && !concurrent {
		h.signal(Signal{Kind: SignalAddrChanged, Server: s.ID, From: prev, To: s.remote})
	}
}
