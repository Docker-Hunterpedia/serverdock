package proxy

import (
	"context"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Events that arrive before the registry is wired wait in the 64-entry buffer, are
// written to the domain rows in order when the writer is wired (the way the server
// plugs domains.record_cert_event in), and the overflow is counted (plan 0006 step 6).
func TestEventsBeforeRegistryAreBufferedThenWritten(t *testing.T) {
	resetSink(t)
	db, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.W.Exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.W.Exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 'web', 'nginx:1', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`); err != nil {
		t.Fatal(err)
	}
	ds := domainstore.New(db, nil)
	if _, err := ds.Add(context.Background(), domainstore.AddIn{Raw: "a.example.com", ServiceID: 1}); err != nil {
		t.Fatal(err)
	}
	// 70 events before any writer: 64 are kept, 6 are counted as dropped.
	at := time.Now().UTC().Add(-time.Minute)
	for i := 0; i < 70; i++ {
		deliver(CertEvent{Kind: EventFailed, Identifier: "a.example.com", At: at.Add(time.Duration(i) * time.Millisecond),
			ProblemType: "urn:ietf:params:acme:error:connection", Detail: "Timeout during connect"})
	}
	if DroppedEvents() != 6 {
		t.Fatalf("dropped %d, want 6", DroppedEvents())
	}
	SetEventWriter(func(ctx context.Context, e CertEvent) error {
		_, err := ds.RecordCertEvent(ctx, domainstore.CertEvent{Obtained: e.Kind == EventObtained, Identifier: e.Identifier, Renewal: e.Renewal,
			At: e.At, Issuer: e.Issuer, ProblemType: e.ProblemType, Detail: e.Detail})
		return err
	})
	d, err := ds.Get(context.Background(), "a.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if d.CertErrorCode != "acme_connection" || d.CertErrorDetail != "Timeout during connect" {
		t.Errorf("%+v", d)
	}
	if d.CertErrorAt != at.Add(63*time.Millisecond).Format(domainstore.TimeLayout) {
		t.Errorf("the row carries %s: the time the event was emitted, in order", d.CertErrorAt)
	}
	if DroppedEvents() != 6 {
		t.Errorf("dropped %d after the drain", DroppedEvents())
	}
}
