package domainstore

import (
	"context"
	"testing"
)

// A certificate of a server counts only while the app is on that server: after a move the old
// one's is neither shown as installed nor listed for the new one.
func TestASiteCertificateCountsOnlyForTheAppsServer(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	d, err := s.Add(ctx, AddIn{Raw: "app.example.org", ServiceID: 1, Source: SourceUpload})
	if err != nil {
		t.Fatal(err)
	}
	// An app on each server; service 1 is on the panel's. A project never changes server.
	service := map[string]int{"": 1}
	for i, server := range []string{"web1", "web2", "web3"} {
		id := i + 2
		exec(t, s.DB, `INSERT INTO servers(name, state, created_at, updated_at) VALUES (?, 'pending', ?, ?)`, server, ts, ts)
		exec(t, s.DB, `INSERT INTO projects(id, name, server_name, created_at) VALUES (?, ?, ?, ?)`, id, server, server, ts)
		exec(t, s.DB, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (?, ?, 'app', 'nginx:1', 'running', 60, 3, 'blue_green', 10, 10, ?, ?)`, id, id, ts, ts)
		service[server] = id
	}
	for _, server := range []string{"web1", "web2"} {
		exec(t, s.DB, `INSERT INTO site_certificates(domain_id, server_name, source, state, chain_pem, sha256, not_after, requested_at, installed_at)
			VALUES (?, ?, 'own', 'installed', ?, ?, ?, ?, ?)`, d.ID, server, "chain of "+server, server, ts, ts, ts)
	}
	on := func(server, want string) {
		t.Helper()
		exec(t, s.DB, `UPDATE domains SET service_id = ? WHERE id = ?`, service[server], d.ID)
		c, ok, err := s.GetSiteCert(ctx, d.Name)
		if err != nil || ok != (want != "") || c.SHA256 != want {
			t.Errorf("on %q: %v %q %v", server, ok, c.SHA256, err)
		}
		shown, err := s.ShownUploads(ctx)
		if err != nil || shown[d.Name].SHA256 != want {
			t.Errorf("on %q, shown: %q %v", server, shown[d.Name].SHA256, err)
		}
	}
	on("web1", "web1")
	on("web2", "web2")
	on("web3", "")
	on("", "")
}
