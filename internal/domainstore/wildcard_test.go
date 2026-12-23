package domainstore

import (
	"context"
	"errors"
	"testing"
)

// Plan 0041: a wildcard, and a name that another server's DNS check covers, need the caller's
// word that it checked the 2FA; a stored wildcard is found by its name.
func TestAddNeedsTheGateForWildcardsAndCoveredNames(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, 1)
	const svc = 1
	if _, err := s.Add(ctx, AddIn{Raw: "*.example.com", ServiceID: svc}); !errors.Is(err, ErrNameNeedsGate) {
		t.Fatalf("a wildcard without the gate: %v", err)
	}
	d, err := s.Add(ctx, AddIn{Raw: "*.Example.com.", ServiceID: svc, Source: SourceUpload, Gated: true})
	if err != nil || d.Name != "*.example.com" {
		t.Fatalf("%+v %v", d, err)
	}
	if got, err := s.Get(ctx, "*.EXAMPLE.com"); err != nil || got.Name != d.Name {
		t.Fatalf("%+v %v", got, err)
	}
	if err := s.Remove(ctx, "*.example.com"); err != nil {
		t.Fatal(err)
	}

	// A DNS-01 name on the server "web1".
	exec(t, s.DB, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('web1', 'pending', 'x', 'x')`)
	exec(t, s.DB, `INSERT INTO projects(id, name, server_name, created_at) VALUES (9, 'far', 'web1', 'x')`)
	exec(t, s.DB, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (90, 9, 'app', 'i', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x')`)
	exec(t, s.DB, `INSERT INTO dns_zones(id, name, cf_zone_id, cf_account_id, token, state, created_at, updated_at) VALUES (1, 'example.net', 'z', 'a', x'00', 'ok', 'x', 'x')`)
	exec(t, s.DB, `INSERT INTO domains(name, kind, service_id, zone_id, challenge, created_at) VALUES ('apps.example.net', 'app', 90, 1, 'dns', 'x')`)
	for _, name := range []string{"a.apps.example.net", "a.b.c.apps.example.net"} {
		if _, err := s.Add(ctx, AddIn{Raw: name, ServiceID: svc}); !errors.Is(err, ErrNameNeedsGate) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, in := range []AddIn{
		{Raw: "xapps.example.net", ServiceID: svc},                // not below it
		{Raw: "example.net", ServiceID: svc},                      // above it
		{Raw: "same.apps.example.net", ServiceID: 90},             // the same server
		{Raw: "ok.apps.example.net", ServiceID: svc, Gated: true}, // the caller checked
	} {
		if _, err := s.Add(ctx, in); err != nil {
			t.Errorf("%s: %v", in.Raw, err)
		}
	}
}
