package alerts

import (
	"context"
	"strings"
	"testing"
)

// The restart alert names MongoDB 8 only where there is one and the kernel stops it.
func TestMongoKernelNote(t *testing.T) {
	was := kernelRelease
	t.Cleanup(func() { kernelRelease = was })
	e, _, _, st := rig(t)
	ctx := context.Background()
	note := func(release string) string {
		kernelRelease = func() string { return release }
		return e.mongoKernelNote(ctx)
	}
	if note("7.0.5") != "" {
		t.Fatal("no MongoDB, but a note")
	}
	for _, q := range []string{
		`INSERT INTO projects(id, name, created_at) VALUES (90, 'mg', 'x')`,
		`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at) VALUES (90, 90, 'db', 'mongo:8.0.40', 'running', 600, 3, 'stop_first', 10, 30, 'x', 'x')`,
		`INSERT INTO databases(service_id, engine, db_name, db_user, engine_version, created_at) VALUES (90, 'mongodb', 'app', 'app', '8.0', 'x')`,
	} {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if n := note("7.0.5"); !strings.HasPrefix(n, "MongoDB 8 does not start on Linux 7.0.5.") {
		t.Fatal(n)
	}
	if note("7.0.14") != "" || note("7.0.0-28-generic") != "" {
		t.Fatal("a note on a kernel MongoDB may start on")
	}
	if _, err := st.W.Exec(`UPDATE databases SET engine_version = '7.0'`); err != nil {
		t.Fatal(err)
	}
	if note("7.0.5") != "" {
		t.Fatal("MongoDB 7.0 starts everywhere")
	}
}
