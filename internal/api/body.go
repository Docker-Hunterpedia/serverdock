package api

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/limits"
)

// bodyTime is how long a client may take to send a request's body. The server itself has no
// read timeout, because its listeners also carry WebSocket sessions and log streams.
const bodyTime = 30 * time.Second

// smallBody is the most that is kept of a body before its route runs: a little more than any
// such route takes, so that each still refuses a larger one in its own words.
const smallBody = 64<<10 + 1024

// uploadPattern is the one route whose body is a file; it paces its own reads.
const uploadPattern = "/api/v1/uploads/{id}"

// loadPattern takes the file of "Load data" (plan 0057), and paces its own reads too.
const loadPattern = "/api/v1/loads/{id}"

// statePattern is another: a state backup.
const statePattern = "/api/v1/state-archive/{id}"

// How many bodies are received at once from clients that showed no credential: anybody can open
// such a request, and the control listener takes 256 connections. A sign-in or a delivery takes
// its place for a moment; only a client that holds bodies back notices. A delivery over
// smallDelivery is kept in memory whole before its signature can be checked, so few of those. A git host
// sends from few addresses and does not repeat a refused delivery: the share of one address is
// large enough for a push to many repositories.
const (
	openBodies, openBodiesPerClient           = 128, 16
	smallDelivery                             = 64 << 10
	largeDeliveries, largeDeliveriesPerClient = 8, 4
)

// slowBody is how long a body may be on its way before it makes room for another one. A sign-in
// or a delivery is there in far less; a client that holds bodies back is cut off when the
// places are taken. One that keeps opening deliveries it does not finish is stopped by its
// address after about ten; until then others may be asked to try again.
const slowBody = 2 * time.Second

// places are what clients occupy, in all and per address, oldest first.
type places struct {
	mu               sync.Mutex
	total, perClient int
	slow             time.Duration
	held             []*place
}

type place struct {
	of     *places
	client string
	since  time.Time
	cut    func() // ends the read of the body; nil once the body is there
}

func newPlaces(total, perClient int) *places {
	return &places{total: total, perClient: perClient, slow: slowBody}
}

// take occupies a place of the client. When there is none, the oldest body that is still on its
// way after p.slow is cut off for it: one of the same client when that one has too many.
func (p *places) take(client string, cut func()) (*place, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	mine := 0
	for _, h := range p.held {
		if h.client == client {
			mine++
		}
	}
	if own := mine >= p.perClient; own || len(p.held) >= p.total {
		i := slices.IndexFunc(p.held, func(h *place) bool {
			return h.cut != nil && time.Since(h.since) > p.slow && (!own || h.client == client)
		})
		if i < 0 {
			return nil, false
		}
		p.held[i].cut()
		p.held = slices.Delete(p.held, i, i+1)
	}
	n := &place{of: p, client: client, since: time.Now(), cut: cut}
	p.held = append(p.held, n)
	return n, true
}

// arrived says that the body is there: from now on nothing is cut off.
func (h *place) arrived() {
	h.of.mu.Lock()
	defer h.of.mu.Unlock()
	h.cut = nil
}

func (h *place) leave() {
	h.of.mu.Lock()
	defer h.of.mu.Unlock()
	h.of.held = slices.DeleteFunc(h.of.held, func(o *place) bool { return o == h })
}

// cutter ends the read of a request's body at once.
func cutter(rc *http.ResponseController) func() {
	return func() { _ = rc.SetReadDeadline(time.Unix(1, 0)) }
}

func tooManyBodies(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	WriteError(w, http.StatusTooManyRequests, "rate_limited", "too many requests are arriving at once; try again in a few seconds")
}

func tooSlow(w http.ResponseWriter) {
	w.Header().Set("Connection", "close")
	WriteError(w, http.StatusRequestTimeout, "timeout", "the request took too long to arrive")
}

func timedOut(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// timedBody lifts the time limit when the whole body is there (net/http does so too for
// HTTP/1): from then on the server watches the connection for a client that goes away, and a
// deadline passing there would end the request itself. After a failed read the limit stays,
// because the server reads what is left of a body before it sends the answer, and would wait
// for it without end.
type timedBody struct {
	io.ReadCloser
	rc    *http.ResponseController
	ended bool
	place *place // nil with a credential
}

func (b *timedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		b.ended = true
		if b.place != nil {
			b.place.arrived()
		}
		_ = b.rc.SetReadDeadline(time.Time{})
	}
	return n, err
}

// leave gives the place back when the route has answered, and lets a client that has not sent
// everything go on for a second only.
func (b *timedBody) leave() {
	if !b.ended {
		_ = b.rc.SetReadDeadline(time.Now().Add(time.Second))
	}
	if b.place != nil {
		b.place.leave()
	}
}

type failedRead struct{ err error }

func (f failedRead) Read([]byte) (int, error) { return 0, f.err }

// receive takes the body of a request that may change something. The credential was checked
// when the headers came, and the client decides how long the body takes; so the body is read
// here, and then the credential is checked again: a session or token that ended in between
// runs nothing. A delivery of a webhook is larger and proves itself by its body, so its route
// reads it. receive writes the response and returns false when the request cannot go on;
// leave is called when the route has answered.
func (s *Server) receive(w http.ResponseWriter, r *http.Request, rt Route, p *Principal) (_ *Principal, leave func(), ok bool) {
	leave = func() {}
	if !unsafeMethod(r.Method) || rt.Pattern == uploadPattern || rt.Pattern == loadPattern || rt.Pattern == statePattern || r.Body == nil || r.Body == http.NoBody {
		return p, leave, true
	}
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Now().Add(s.bodyTime)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.log.Error("a request body cannot be given a time limit", "err", err.Error())
		WriteError(w, http.StatusInternalServerError, "internal", "the request could not be read")
		return nil, leave, false
	}
	body := &timedBody{ReadCloser: r.Body, rc: rc}
	if p.Kind == Anonymous {
		at, ok := s.openBodies.take(limits.ClientIP(r), cutter(rc))
		if !ok {
			body.leave()
			if rt.Auth == Signature {
				s.deliveryLost("too many requests were arriving at once")
			}
			tooManyBodies(w)
			return nil, leave, false
		}
		body.place = at
	}
	if rt.Auth == Signature {
		r.Body = body
		return p, body.leave, true
	}
	raw, err := io.ReadAll(io.LimitReader(body, smallBody))
	switch {
	case timedOut(err):
		body.leave()
		tooSlow(w)
		return nil, leave, false
	case err == nil && len(raw) == smallBody:
		err = &http.MaxBytesError{Limit: smallBody}
	}
	rest := io.Reader(http.NoBody)
	if err != nil {
		rest = failedRead{err} // the route says it in its own words
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(raw), rest), body}
	if p.Kind != Anonymous {
		if p, ok = s.resolve(w, r, rt); !ok {
			return nil, leave, false
		}
	}
	return p, body.leave, true
}
