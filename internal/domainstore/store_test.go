package domainstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

const ts = "2026-12-01T10:00:00.000Z"

var testNow = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

// newStore opens a fresh database with one project and `services` services (ids 1..n).
func newStore(t *testing.T, services int) *Store {
	t.Helper()
	db := storetest.Open(t)
	exec(t, db, `INSERT INTO projects(id, name, created_at) VALUES (1, 'demo', ?)`, ts)
	for i := 1; i <= services; i++ {
		exec(t, db, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (?, 1, ?, 'nginx:1', 'running', 60, 3, 'blue_green', 10, 10, ?, ?)`, i, fmt.Sprintf("svc%d", i), ts, ts)
	}
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, box)
	s.Now = func() time.Time { return testNow }
	return s
}

func exec(t *testing.T, db *store.Store, q string, args ...any) {
	t.Helper()
	if _, err := db.W.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func TestAddNormalisesValidatesAndStamps(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	d, err := s.Add(ctx, AddIn{Raw: "  Bücher.Example.DE. ", ServiceID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if d.Name != "xn--bcher-kva.example.de" || d.Kind != KindApp || d.ServiceID != 1 || d.CertSource != SourceACME || d.TestCerts ||
		d.AcmeStartedAt != "2026-12-02T12:00:00.000Z" || d.CreatedAt != d.AcmeStartedAt || d.CertFailTimes != "[]" || d.AcmePaused {
		t.Errorf("%+v", d)
	}
	// Get finds it through any spelling of the ASCII name.
	for _, n := range []string{"xn--bcher-kva.example.de", "XN--BCHER-KVA.example.de."} {
		if got, err := s.Get(ctx, n); err != nil || got.ID != d.ID {
			t.Errorf("Get(%q): %v %v", n, got.ID, err)
		}
	}
	// An upload domain has no ACME clock; test certificates only for automatic ones.
	u, err := s.Add(ctx, AddIn{Raw: "files.example.com", ServiceID: 1, Source: SourceUpload})
	if err != nil || u.CertSource != SourceUpload || u.AcmeStartedAt != "" {
		t.Errorf("%+v %v", u, err)
	}
	if _, err := s.Add(ctx, AddIn{Raw: "t.example.com", ServiceID: 1, Source: SourceUpload, TestCerts: true}); err == nil {
		t.Error("test certificates on an uploaded domain")
	}
	tc, err := s.Add(ctx, AddIn{Raw: "stage.example.com", ServiceID: 1, TestCerts: true})
	if err != nil || !tc.TestCerts {
		t.Errorf("%+v %v", tc, err)
	}
	if _, err := s.Add(ctx, AddIn{Raw: "x.example.com", ServiceID: 1, Source: "other"}); err == nil {
		t.Error("an unknown source")
	}
	// The per-service list is oldest first (the oldest is the primary domain).
	l, err := s.ListByService(ctx, 1)
	if err != nil || len(l) != 3 || l[0].ID != d.ID || l[1].ID != u.ID || l[2].ID != tc.ID {
		t.Errorf("%v %v", l, err)
	}
}

func TestAddRefusesBadNamesAndPanelHosts(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	for _, in := range []string{"", "localhost", "1.2.3.4", "a.*.example.com", "*.com", "exa mple.com", "{env.X}.com"} {
		_, err := s.Add(ctx, AddIn{Raw: in, ServiceID: 1})
		if !domains.IsNameError(err) {
			t.Errorf("%q: %v", in, err)
		}
	}
	if _, err := s.Add(ctx, AddIn{Raw: "Panel.example.com", ServiceID: 1, PanelHosts: []string{"panel.example.com:8443"}}); !domains.IsNameError(err) {
		t.Errorf("a --panel-host name: %v", err)
	}
	// A private name is no bad name (plan 0046 G): it is refused while no internal CA holds it.
	if _, err := s.Add(ctx, AddIn{Raw: "a.local", ServiceID: 1, Source: SourceUpload}); !errors.Is(err, ErrPrivateName) {
		t.Errorf("a private name with no authority: %v", err)
	}
	if l, _ := s.List(ctx); len(l) != 0 {
		t.Errorf("%d rows after refusals", len(l))
	}
}

func TestAddDuplicateAndMissingService(t *testing.T) {
	s := newStore(t, 2)
	ctx := context.Background()
	if _, err := s.Add(ctx, AddIn{Raw: "a.example.com", ServiceID: 1}); err != nil {
		t.Fatal(err)
	}
	for _, in := range []AddIn{{Raw: "A.example.com.", ServiceID: 1}, {Raw: "a.example.com", ServiceID: 2}} {
		if _, err := s.Add(ctx, in); !errors.Is(err, ErrExists) {
			t.Errorf("%+v: %v", in, err)
		}
	}
	// The panel domain's name is taken for apps too.
	exec(t, s.DB, `INSERT INTO domains(name, kind, created_at) VALUES ('panel.example.com', 'panel', ?)`, ts)
	if _, err := s.Add(ctx, AddIn{Raw: "panel.example.com", ServiceID: 1}); !errors.Is(err, ErrExists) {
		t.Errorf("the panel domain's name: %v", err)
	}
	for _, id := range []int64{0, -1, 99} {
		if _, err := s.Add(ctx, AddIn{Raw: "b.example.com", ServiceID: id}); !errors.Is(err, ErrNoService) {
			t.Errorf("service %d: %v", id, err)
		}
	}
	if _, err := s.Get(ctx, "nope.example.com"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	if _, err := s.Get(ctx, "bad name"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
}

func TestDomainCaps(t *testing.T) {
	s := newStore(t, 20)
	ctx := context.Background()
	for i := 0; i < domains.MaxPerService; i++ {
		if _, err := s.Add(ctx, AddIn{Raw: fmt.Sprintf("a%d.example.com", i), ServiceID: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Add(ctx, AddIn{Raw: "one-more.example.com", ServiceID: 1}); !errors.Is(err, ErrTooManyForService) {
		t.Errorf("the 11th domain of a service: %v", err)
	}
	// Other services still have room, up to 200 rows in total (the panel domain counts).
	exec(t, s.DB, `INSERT INTO domains(name, kind, created_at) VALUES ('panel.example.com', 'panel', ?)`, ts)
	n := domains.MaxPerService + 1
	for svc := int64(2); svc <= 20 && n < domains.MaxTotal; svc++ {
		for i := 0; i < domains.MaxPerService && n < domains.MaxTotal; i++ {
			if _, err := s.Add(ctx, AddIn{Raw: fmt.Sprintf("s%d-%d.example.com", svc, i), ServiceID: svc}); err != nil {
				t.Fatalf("row %d: %v", n, err)
			}
			n++
		}
	}
	if l, _ := s.List(ctx); len(l) != domains.MaxTotal {
		t.Fatalf("%d rows", len(l))
	}
	if _, err := s.Add(ctx, AddIn{Raw: "over.example.com", ServiceID: 20}); !errors.Is(err, ErrTooMany) {
		t.Errorf("the 201st row: %v", err)
	}
	if l, _ := s.List(ctx); l[0].Kind != KindPanel {
		t.Error("the panel domain is not listed first")
	}
}

func TestRemoveCascadesToTheCertificateAndKeepsTheRestartLog(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	if _, err := s.Add(ctx, AddIn{Raw: "a.example.com", ServiceID: 1}); err != nil {
		t.Fatal(err)
	}
	exec(t, s.DB, `INSERT INTO acme_restart_log(name, at) VALUES ('a.example.com', ?)`, ts)
	if err := s.Remove(ctx, "A.example.com."); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(ctx, "a.example.com"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	var n int
	if err := s.DB.R.QueryRow(`SELECT count(*) FROM acme_restart_log WHERE name = 'a.example.com'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("restart log rows %d %v", n, err)
	}
	// The name is free again.
	if _, err := s.Add(ctx, AddIn{Raw: "a.example.com", ServiceID: 1}); err != nil {
		t.Error(err)
	}
}

// Database lookups key on domains.ParseName (the ASCII form), not on the Host function.
func TestLookupsUseTheASCIINameNotTheHostFunction(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	if _, err := s.Add(ctx, AddIn{Raw: "a.example.com", ServiceID: 1}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a.example.com:8080", "a.example.com:", "[a.example.com]", "a.example.com..", " a b.example.com"} {
		if _, err := s.Get(ctx, n); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get(%q): %v", n, err)
		}
		if err := s.Remove(ctx, n); !errors.Is(err, ErrNotFound) {
			t.Errorf("Remove(%q): %v", n, err)
		}
	}
	if l, _ := s.List(ctx); len(l) != 1 {
		t.Fatalf("%d rows after refused removes", len(l))
	}
	// A Unicode name is stored in ASCII and found, and removed, by either form.
	d, err := s.Add(ctx, AddIn{Raw: "Bücher.example.de", ServiceID: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"bücher.example.de", "BÜCHER.example.de.", d.Name} {
		if got, err := s.Get(ctx, n); err != nil || got.ID != d.ID {
			t.Errorf("Get(%q): %v", n, err)
		}
	}
	if err := s.Remove(ctx, "bücher.example.de"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, d.Name); !errors.Is(err, ErrNotFound) {
		t.Error("still there")
	}
}

func TestCheckCapsIsTheOneCapCheck(t *testing.T) {
	s := newStore(t, 2)
	ctx := context.Background()
	for i := 0; i < domains.MaxPerService; i++ {
		if _, err := s.Add(ctx, AddIn{Raw: fmt.Sprintf("a%d.example.com", i), ServiceID: 1}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(svc int64) error {
		return s.DB.WriteTx(ctx, func(tx *sql.Tx) error { return s.checkCaps(ctx, tx, svc) })
	}
	if err := check(1); !errors.Is(err, ErrTooManyForService) {
		t.Errorf("service 1: %v", err)
	}
	if err := check(2); err != nil {
		t.Errorf("service 2: %v", err)
	}
	if err := check(0); err != nil { // the panel domain: total only
		t.Errorf("panel: %v", err)
	}
	// addTx composes inside the caller's transaction, and a rollback leaves nothing.
	err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := s.addTx(ctx, tx, AddIn{Raw: "b.example.com", ServiceID: 2}); err != nil {
			return err
		}
		return errors.New("roll back")
	})
	if err == nil {
		t.Fatal("no rollback")
	}
	if _, err := s.Get(ctx, "b.example.com"); !errors.Is(err, ErrNotFound) {
		t.Error("the rolled-back domain exists")
	}
}
