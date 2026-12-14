package deploy

import (
	"context"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

func enrolledServerRow(t *testing.T, g *svcRig, name, state string) {
	t.Helper()
	serial := any(nil)
	if state == "enrolled" {
		serial = "01" + name
	}
	mustExec(t, g.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, 'x', 'x')`,
		name, state, serial, serial, nullIf(serial, "x"), nullIf(serial, "x"))
}

func projectServer(t *testing.T, g *svcRig, project string) (string, bool) {
	t.Helper()
	var s *string
	if err := g.st.R.QueryRow(`SELECT server_name FROM projects WHERE name = ?`, project).Scan(&s); err != nil {
		t.Fatal(err)
	}
	if s == nil {
		return "", false
	}
	return *s, true
}

// TestCreateIntoExistingProjectOtherServerIs409: the server is part of the project choice. A new
// project gets the server named (in the registry's spelling); an existing project keeps its own,
// and naming another one answers 409 whichever way round; leaving it out adopts the project's.
func TestCreateIntoExistingProjectOtherServerIs409(t *testing.T) {
	g := newSvcRig(t)
	enrolledServerRow(t, g, "Web1", "enrolled")
	enrolledServerRow(t, g, "web2", "enrolled")

	g.create("shop", "api", m{"server": "web1"}) // any case of the name
	if s, ok := projectServer(t, g, "shop"); !ok || s != "Web1" {
		t.Fatalf("project server %q %v: the registry's spelling is stored", s, ok)
	}
	// The same project, another server.
	_, err := callAs[ServiceChangeOut](g, adminActor(), "services.create", m{"project": "shop", "name": "worker", "image_ref": "nginx", "server": "web2"})
	wantKind(t, err, actions.ErrConflict)
	if !strings.Contains(err.Error(), "project shop is on Web1; choose Web1 or another project name") {
		t.Errorf("the message: %v", err)
	}
	// This server for a project on a remote one.
	g.create("local", "api", nil)
	_, err = callAs[ServiceChangeOut](g, adminActor(), "services.create", m{"project": "local", "name": "w", "image_ref": "nginx", "server": "web2"})
	wantKind(t, err, actions.ErrConflict)
	if !strings.Contains(err.Error(), "project local is on this server") {
		t.Errorf("the message: %v", err)
	}
	// Leaving the server out adopts the project's.
	out := g.create("shop", "worker", nil)
	if out.Service.Name != "worker" {
		t.Fatalf("%+v", out)
	}
	if n := countRows(t, g.st, "projects"); n != 2 {
		t.Errorf("%d projects", n)
	}
	// The racing creates of one new name: the second one is refused, nothing half-made.
	g.create("race", "a", m{"server": "web2"})
	_, err = callAs[ServiceChangeOut](g, adminActor(), "services.create", m{"project": "race", "name": "b", "image_ref": "nginx", "server": "Web1"})
	wantKind(t, err, actions.ErrConflict)
	if s, _ := projectServer(t, g, "race"); s != "web2" {
		t.Errorf("race project on %q", s)
	}
}

func TestRemoteServiceRefusesPublicPortBindsAndOtherKinds(t *testing.T) {
	g := newSvcRig(t)
	enrolledServerRow(t, g, "web1", "enrolled")
	enrolledServerRow(t, g, "pend", "pending")
	base := func(extra m) m {
		in := m{"project": "shop", "name": "api", "image_ref": "nginx:1", "container_port": 80, "server": "web1"}
		for k, v := range extra {
			in[k] = v
		}
		return in
	}
	for name, in := range map[string]m{
		"public port": base(m{"public_port": 9000}),
		"git":         base(m{"image_ref": "", "git": m{"url": "https://github.com/o/r.git", "branch": "main"}}),
		"domain":      base(m{"domain": "app.example.com"}),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := callAs[ServiceChangeOut](g, adminActor(), "services.create", in)
			if err == nil {
				t.Fatal("accepted")
			}
			if countRows(t, g.st, "services") != 0 || countRows(t, g.st, "projects") != 0 {
				t.Fatalf("a refusal left rows behind: %v", err)
			}
		})
	}
	// An unknown server and one that is not enrolled.
	_, err := callAs[ServiceChangeOut](g, adminActor(), "services.create", base(m{"server": "nope"}))
	wantKind(t, err, actions.ErrInvalidInput)
	_, err = callAs[ServiceChangeOut](g, adminActor(), "services.create", base(m{"server": "pend"}))
	wantKind(t, err, actions.ErrConflict)
	_, err = callAs[ServiceChangeOut](g, adminActor(), "services.create", base(m{"server": "bad name!"}))
	wantKind(t, err, actions.ErrInvalidInput)
	if countRows(t, g.st, "projects") != 0 {
		t.Fatal("a refusal made a project")
	}
	// An existing remote project refuses a public port even when the server is left out.
	g.create("shop", "api", m{"server": "web1", "container_port": 80})
	_, err = callAs[ServiceChangeOut](g, adminActor(), "services.create", m{"project": "shop", "name": "b", "image_ref": "nginx", "container_port": 80, "public_port": 9001})
	wantKind(t, err, actions.ErrConflict)
	if !strings.Contains(err.Error(), "web1") {
		t.Errorf("the refusal names the server: %v", err)
	}
}

// TestDeployCopiesServerFromProject: the deploy row records the server its project is on, in the
// enqueue transaction (history; no foreign key).
func TestDeployCopiesServerFromProject(t *testing.T) {
	g := newSvcRig(t)
	enrolledServerRow(t, g, "web1", "enrolled")
	g.create("shop", "api", m{"server": "web1"})
	g.create("loc", "api", nil)
	st := jobs.NewStore(g.st, nil)
	for _, c := range []struct {
		ref  string
		want any
	}{{"shop/api", "web1"}, {"loc/api", nil}} {
		var svc int64
		if err := g.st.R.QueryRow(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name || '/' || s.name = ?`, c.ref).Scan(&svc); err != nil {
			t.Fatal(err)
		}
		if _, err := st.EnqueueDeploy(context.Background(), jobs.NewDeploy{ServiceID: svc, Kind: "deploy", Snapshot: []byte(`{}`), Settings: jobs.Settings{Strategy: jobs.StrategyBlueGreen, HealthTimeoutS: 60, DrainS: 10, StopGraceS: 10}, Actor: jobs.Actor{Kind: "user", ID: "1", Blob: "x"}}); err != nil {
			t.Fatalf("%s: %v", c.ref, err)
		}
		var got *string
		if err := g.st.R.QueryRow(`SELECT server_name FROM deploys WHERE service_id = ?`, svc).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if (c.want == nil) != (got == nil) || (got != nil && *got != c.want) {
			t.Errorf("%s: deploy server %v, want %v", c.ref, got, c.want)
		}
	}
}

func nullIf(v any, _ string) any {
	if v == nil {
		return nil
	}
	return "2027-01-01T00:00:00Z"
}
