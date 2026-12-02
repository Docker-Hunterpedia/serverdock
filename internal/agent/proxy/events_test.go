package proxy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/caddyserver/caddy/v2"
	"github.com/mholt/acmez/v3/acme"
)

func newEvent(t *testing.T, name string, data map[string]any) caddy.Event {
	t.Helper()
	ev, err := caddy.NewEvent(caddy.Context{}, name, data)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

// The handler never returns an error: certmagic would turn it into an abort.
func TestEventHandlerNeverReturnsAnError(t *testing.T) {
	resetSink(t)
	var got []CertEvent
	SetEventWriter(func(_ context.Context, e CertEvent) error { got = append(got, e); return errors.New("db is down") })
	h := certEventHandler{}
	for name, data := range map[string]map[string]any{
		"nil data":        nil,
		"wrong types":     {"identifier": 5, "renewal": "yes", "issuers": 3, "error": "text", "issuer": []int{1}},
		"no identifier":   {"renewal": true},
		"an acme problem": {"identifier": "a.example.com", "error": acme.Problem{Type: "urn:ietf:params:acme:error:rateLimited", Detail: "too many"}},
		"a wrapped one":   {"identifier": "a.example.com", "error": fmt.Errorf("obtaining: %w", acme.Problem{Type: "x", Detail: "y"})},
		"plain error":     {"identifier": "a.example.com", "error": errors.New("connection refused")},
	} {
		for _, ev := range []string{"cert_obtained", "cert_failed", "cert_obtaining", "other"} {
			if err := h.Handle(t.Context(), newEvent(t, ev, data)); err != nil {
				t.Errorf("%s/%s: %v", name, ev, err)
			}
		}
	}
	// A writer that fails is counted, not returned.
	if DroppedEvents() == 0 || len(got) == 0 {
		t.Errorf("dropped %d, delivered %d", DroppedEvents(), len(got))
	}
}

// Only the allowed fields cross: never csr_pem, a storage path or a key path.
func TestEventPayloadDropsCSRAndPaths(t *testing.T) {
	resetSink(t)
	var got []CertEvent
	SetEventWriter(func(_ context.Context, e CertEvent) error { got = append(got, e); return nil })
	secret := "SECRET-CSR-AND-PATHS"
	data := map[string]any{
		"identifier": "a.example.com", "renewal": true, "issuer": "acme-v02.api.letsencrypt.org-directory",
		"csr_pem": secret, "storage_path": "/data/caddy/" + secret, "private_key_path": "/data/caddy/" + secret + ".key",
		"certificate_path": "/p/" + secret, "metadata_path": "/m/" + secret,
	}
	if err := (certEventHandler{}).Handle(t.Context(), newEvent(t, "cert_obtained", data)); err != nil {
		t.Fatal(err)
	}
	failed := map[string]any{"identifier": "b.example.com", "renewal": false, "issuers": []string{"le"}, "csr_pem": secret,
		"error": acme.Problem{Type: "urn:ietf:params:acme:error:unauthorized", Detail: "bad\r\n‮text\x00 " + strings.Repeat("é", 400)}}
	_ = (certEventHandler{}).Handle(t.Context(), newEvent(t, "cert_failed", failed))
	if len(got) != 2 {
		t.Fatalf("%d events", len(got))
	}
	if s := fmt.Sprintf("%+v", got); strings.Contains(s, secret) || strings.Contains(s, "/data/caddy") {
		t.Errorf("the event carries a path or a CSR: %s", s)
	}
	if got[0].At.IsZero() {
		t.Error("the event has no time of its own")
	}
	got[0].At = time.Time{}
	if got[0] != (CertEvent{Kind: EventObtained, Identifier: "a.example.com", Renewal: true, Issuer: "acme-v02.api.letsencrypt.org-directory"}) {
		t.Errorf("%+v", got[0])
	}
	d := got[1].Detail
	if got[1].ProblemType != "urn:ietf:params:acme:error:unauthorized" || len(d) > MaxEventDetail || strings.ContainsAny(d, "\r\n\x00‮") || !strings.HasPrefix(d, "bad text") {
		t.Errorf("%q (%d bytes)", d, len(d))
	}
}

// A real SQLite write held by another transaction (internal/store's single writer):
// the writer, given the event deadline, gives up in time and the drop is counted. No
// separate busy timeout is needed: the context bounds the wait (review fix 8).
func TestCertEventWriteGivesUpWithin2s(t *testing.T) {
	resetSink(t)
	db, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.WriteTx(t.Context(), func(tx *sql.Tx) error { _, err := tx.Exec(`CREATE TABLE ev (id TEXT)`); return err }); err != nil {
		t.Fatal(err)
	}
	release, held := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- db.WriteTx(context.Background(), func(tx *sql.Tx) error { // the write lock
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	defer func() { close(release); <-done }()

	var elapsed time.Duration
	SetEventWriter(func(ctx context.Context, e CertEvent) error {
		start := time.Now()
		defer func() { elapsed = time.Since(start) }()
		return db.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO ev VALUES (?)`, e.Identifier)
			return err
		})
	})
	deliver(CertEvent{Kind: EventObtained, Identifier: "a.example.com"})
	if elapsed > EventDeadline+500*time.Millisecond || elapsed < time.Second {
		t.Errorf("the write took %v, want about %v", elapsed, EventDeadline)
	}
	if DroppedEvents() != 1 {
		t.Errorf("dropped %d, want 1", DroppedEvents())
	}
}

func TestBootBufferHolds64AndCountsOverflow(t *testing.T) {
	resetSink(t)
	before := runtime.NumGoroutine()
	for i := 0; i < BootBufferSize+6; i++ {
		deliver(CertEvent{Kind: EventObtained, Identifier: fmt.Sprintf("n%02d.example.com", i)})
	}
	if DroppedEvents() != 6 {
		t.Fatalf("overflow counted %d, want 6", DroppedEvents())
	}
	var mu sync.Mutex
	var got []string
	w := func(_ context.Context, e CertEvent) error {
		mu.Lock()
		got = append(got, e.Identifier)
		mu.Unlock()
		return nil
	}
	SetEventWriter(w)
	if len(got) != BootBufferSize || got[0] != "n00.example.com" || got[63] != "n63.example.com" {
		t.Fatalf("drained %d events: first %v", len(got), got[:1])
	}
	// Drained once: wiring again replays nothing, and later events go straight through.
	SetEventWriter(w)
	deliver(CertEvent{Kind: EventFailed, Identifier: "late.example.com"})
	if len(got) != BootBufferSize+1 || got[64] != "late.example.com" {
		t.Errorf("%d events after the second wiring", len(got))
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Errorf("the buffer started a goroutine (%d -> %d)", before, after)
	}
}

func TestSecondSubscriptionInOneInstanceIsRefused(t *testing.T) {
	d := &Deny{Events: true, subscribed: true}
	if err := d.Provision(caddy.Context{}); !errors.Is(err, errSecondSubscription) {
		t.Fatalf("%v", err)
	}
	// Without the flag (agent mode) Provision subscribes nothing and never fails.
	n := subscriptions.Load()
	if err := (&Deny{}).Provision(caddy.Context{}); err != nil || subscriptions.Load() != n {
		t.Fatalf("%v %d", err, subscriptions.Load()-n)
	}
}

// Agent mode (no panel) subscribes to nothing: its config has no deny module, no
// events app and no tls app, and loading it calls no subscription.
func TestNoEventSubscriptionInAgentMode(t *testing.T) {
	n := subscriptions.Load()
	cfg := Config{DataDir: t.TempDir(), Listen: freeAddr(t), Upstream: "127.0.0.1:1"}
	b, err := BuildConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"serverdock_deny", `"events"`, `"tls"`, "get_certificate"} {
		if strings.Contains(string(b), s) {
			t.Errorf("the agent config holds %s", s)
		}
	}
	if err := Load(cfg); err != nil {
		t.Fatal(err)
	}
	defer Stop()
	if subscriptions.Load() != n {
		t.Error("agent mode subscribed to events")
	}
}
