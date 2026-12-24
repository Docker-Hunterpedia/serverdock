package proxy

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyevents"
	"github.com/mholt/acmez/v3/acme"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// Certificate events (plan 0006 D7). Departure: the text of an event is cleaned by
// cleanEventText below, not agent.CleanText (internal/agent imports this package, so
// it cannot be imported here); the rules are the same (control and format characters
// dropped, white space folded, cut on a rune boundary). The deny permission subscribes a plain Go handler
// in its own Provision (server mode, exactly once per load). Events are best
// effort: no safety rule depends on one arriving. The handler never returns an
// error (certmagic would turn it into an abort), reads only the fields below and
// never csr_pem or a path.

// EventDeadline is the real deadline of one event write: it bounds the database
// wait too, and so the delay a slow writer adds to the first served certificate
// (Emit is synchronous in certmagic's goroutine, V8).
const EventDeadline = 2 * time.Second

// BootBufferSize is how many events are kept before a writer is wired.
const BootBufferSize = 64

// MaxEventDetail bounds the problem detail ServerDock stores (the control plane cuts to
// it after classifying). MaxEventInput bounds what the agent hands over: a Let's
// Encrypt "paused identifier" message lists names before its portal link, so cutting
// at 300 first would hide the shape the classifier needs (plan 0006 Revision 8, review
// fix 13). Tokens in the text are removed here, before anything leaves the agent.
const (
	MaxEventDetail = 300
	MaxEventInput  = 2048
)

// Event kinds.
const (
	EventObtained = "obtained"
	EventFailed   = "failed"
)

// CertEvent is the part of a certificate event ServerDock keeps.
type CertEvent struct {
	Kind       string // EventObtained or EventFailed
	Identifier string
	Renewal    bool
	// At is when Caddy emitted the event (not when we wrote it): a late drain of the
	// boot buffer must not make an old failure look new.
	At     time.Time
	Issuer string // the issuer key (obtained) or the first issuer (failed)
	// ProblemType and Detail come from an ACME problem (failed): the type URN and
	// the cleaned detail, at most MaxEventInput bytes, tokens removed. Both are empty for an error
	// that is not a problem document.
	ProblemType string
	Detail      string
}

// EventWriter records one event. It must give up when ctx ends. The SQLite driver
// interrupts a statement when its context ends, so no separate busy timeout is
// needed (Revision 7, review fix 8).
type EventWriter func(ctx context.Context, e CertEvent) error

var errSecondSubscription = errors.New("proxy: the certificate events are already subscribed in this load")

// subscriptions counts calls of subscribeEvents (tests).
var subscriptions atomic.Int64

// sink is the adapter between the handler and the writer.
var sink struct {
	mu      sync.Mutex
	buf     []CertEvent
	w       EventWriter
	dropped atomic.Int64
}

// SetEventWriter wires the writer (server mode). The boot buffer is drained first,
// in order and in the caller's goroutine, under ONE shared deadline of EventDeadline:
// what does not fit in it is counted as dropped. The writer is published only after
// the buffer is empty, so an event that arrives meanwhile queues behind the old ones
// and none overtakes them. It starts no goroutine. A nil writer unwires.
func SetEventWriter(w EventWriter) {
	if w == nil {
		sink.mu.Lock()
		sink.w = nil
		sink.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), EventDeadline)
	defer cancel()
	for {
		sink.mu.Lock()
		pending := sink.buf
		sink.buf = nil
		if len(pending) == 0 {
			sink.w = w
			sink.mu.Unlock()
			return
		}
		sink.mu.Unlock()
		for _, e := range pending {
			if ctx.Err() != nil {
				sink.dropped.Add(1)
				continue
			}
			if err := w(ctx, e); err != nil {
				sink.dropped.Add(1)
			}
		}
	}
}

// DroppedEvents counts the events we received and failed to write, boot-buffer
// overflow included. Events Caddy itself drops (an attempt a later load cancelled)
// are invisible to us and not counted.
func DroppedEvents() int64 { return sink.dropped.Load() }

func write(w EventWriter, e CertEvent) {
	ctx, cancel := context.WithTimeout(context.Background(), EventDeadline)
	defer cancel()
	if err := w(ctx, e); err != nil {
		sink.dropped.Add(1)
	}
}

// deliver hands an event to the writer, or keeps it (up to BootBufferSize) until one
// is wired.
func deliver(e CertEvent) {
	sink.mu.Lock()
	w := sink.w
	if w == nil {
		if len(sink.buf) < BootBufferSize {
			sink.buf = append(sink.buf, e)
		} else {
			sink.dropped.Add(1)
		}
		sink.mu.Unlock()
		return
	}
	sink.mu.Unlock()
	write(w, e)
}

// certEventHandler is the Go handler (not a Caddy module).
type certEventHandler struct {
	byDNS []string // the names proved by DNS-01
}

// Handle never returns an error and never panics on an unexpected payload.
func (h certEventHandler) Handle(_ context.Context, ev caddy.Event) error {
	defer func() { _ = recover() }()
	if e, ok := eventFrom(ev); ok {
		noteOrder(&e, slices.Contains(h.byDNS, e.Identifier))
		noteRedirectEvent(e)
		deliver(e)
	}
	return nil
}

// eventFrom keeps only the allowed fields.
func eventFrom(ev caddy.Event) (CertEvent, bool) {
	var out CertEvent
	switch ev.Name() {
	case "cert_obtained":
		out.Kind = EventObtained
	case "cert_failed":
		out.Kind = EventFailed
	default:
		return out, false
	}
	id, _ := ev.Data["identifier"].(string)
	if id == "" {
		return out, false
	}
	out.At = ev.Timestamp()
	out.Identifier = cleanEventText(id, 253)
	out.Renewal, _ = ev.Data["renewal"].(bool)
	switch out.Kind {
	case EventObtained:
		iss, _ := ev.Data["issuer"].(string)
		out.Issuer = cleanEventText(iss, 200)
	case EventFailed:
		if list, ok := ev.Data["issuers"].([]string); ok && len(list) > 0 {
			out.Issuer = cleanEventText(list[0], 200)
		}
		// Classified with errors.As, never by matching the text (V8).
		if err, ok := ev.Data["error"].(error); ok {
			var p acme.Problem
			if errors.As(err, &p) {
				out.ProblemType = cleanEventText(p.Type, 200)
				out.Detail = cleanEventText(domains.StripTokens(p.Detail), MaxEventInput)
			}
		}
	}
	return out, true
}

// cleanEventText drops control, format and separator characters (a CA's text is
// untrusted), folds white space and cuts on a rune boundary at max bytes.
func cleanEventText(s string, max int) string {
	out := make([]rune, 0, len(s))
	size := 0
	space := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			space = len(out) > 0
			continue
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError:
			continue
		}
		n := utf8.RuneLen(r)
		add := n
		if space {
			add++
		}
		if size+add > max {
			break
		}
		if space {
			out = append(out, ' ')
			space = false
		}
		out = append(out, r)
		size += n + add - n
	}
	return string(out)
}

// subscribeEvents is called from serverdock_deny's Provision, which Caddy runs
// before any app starts: the subscription cannot race the events app's own start
// (E1) and no Emit can run before it (the permission is provisioned before the
// automation policies create certmagic's configs).
func subscribeEvents(ctx caddy.Context, byDNS []string) error {
	subscriptions.Add(1)
	a, err := ctx.App("events")
	if err != nil {
		return err
	}
	app, ok := a.(*caddyevents.App)
	if !ok {
		return errors.New("proxy: the events app has an unexpected type")
	}
	for _, name := range []string{"cert_obtained", "cert_failed"} {
		if err := app.On(name, certEventHandler{byDNS: byDNS}); err != nil {
			return err
		}
	}
	return nil
}
