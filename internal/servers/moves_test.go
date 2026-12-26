package servers

import "testing"

// Plan 0046: a move pins the machine by instance and certificate serial. A renewal is still
// that machine; a new enrollment is not, and it takes the server's site certificates.
func TestARenewalKeepsAMovePinnedAndAnEnrollmentDoesNot(t *testing.T) {
	f, e := enrolledFixture(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := f.st.W.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	move := `INSERT INTO app_moves(mode, from_ref, to_ref, to_server, to_instance, to_cert_serial, state, choices_json, actor_kind, actor_id, created_at)
		VALUES ('move', 'a/b', 'c/b', 'web-1', 'i', ?, ?, '{}', 'user', '1', 'x')`
	exec(move, e.Cert.Serial, "switched")
	exec(move, e.Cert.Serial, "done")
	pinned := func(state string) (s string) {
		t.Helper()
		if err := f.st.R.QueryRow(`SELECT to_cert_serial FROM app_moves WHERE state = ?`, state).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	// The server a move left from is pinned the same way.
	from := `INSERT INTO app_moves(mode, from_ref, to_ref, from_server, from_instance, from_cert_serial, state, choices_json, actor_kind, actor_id, created_at)
		VALUES ('move', 'd/b', 'e/b', 'web-1', 'i', ?, ?, '{}', 'user', '1', 'x')`
	exec(from, e.Cert.Serial, "returned")
	exec(from, e.Cert.Serial, "failed")
	pinnedFrom := func(state string) (s string) {
		t.Helper()
		if err := f.st.R.QueryRow(`SELECT from_cert_serial FROM app_moves WHERE state = ? AND from_server IS NOT NULL`, state).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	next, err := issue(f.reg, "web-1", csr(t), "system", "system")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := f.reg.PromoteCAS(ctx, "WEB-1", e.Cert.Serial, next.Serial); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got := pinned("switched"); got != next.Serial {
		t.Errorf("after the renewal: %s", got)
	}
	if got := pinned("done"); got != e.Cert.Serial {
		t.Errorf("a finished move changed: %s", got)
	}

	if got := pinnedFrom("returned"); got != next.Serial {
		t.Errorf("the server it left from, after the renewal: %s", got)
	}
	if got := pinnedFrom("failed"); got != e.Cert.Serial {
		t.Errorf("a failed move changed: %s", got)
	}

	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 's', 'i', 'tcp', 60, 3, 'stop_first', 10, 10, 'x', 'x')`)
	exec(`INSERT INTO domains(id, name, kind, service_id, created_at) VALUES (1, 'a.example.com', 'app', 1, 'x')`)
	exec(`INSERT INTO site_certificates(domain_id, server_name, source, state, requested_at) VALUES (1, 'web-1', 'own', 'requested', 'x')`)
	added, err := f.reg.Add(ctx, "web-1", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.reg.Enroll(ctx, added.Token, csr(t), "203.0.113.5"); err != nil {
		t.Fatal(err)
	}
	if got := pinned("switched"); got != next.Serial {
		t.Errorf("a new enrollment changed the pinned serial: %s", got)
	}
	var n int
	if err := f.st.R.QueryRow(`SELECT count(*) FROM site_certificates`).Scan(&n); err != nil || n != 1 {
		t.Errorf("a new enrollment dropped a certificate row: the same machine still has its keys (%d %v)", n, err)
	}
}
