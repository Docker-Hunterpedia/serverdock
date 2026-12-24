package databases

import (
	"context"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func TestListSaysTheVersionAndTheWayBack(t *testing.T) {
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	run := func(q string) {
		t.Helper()
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	run(`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`)
	run(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at) VALUES (1, 1, 'db', 'postgres:17.6-alpine', 'tcp', 60, 3, 'stop_first', 10, 10, 'x', 'x')`)
	run(`INSERT INTO databases(service_id, engine, db_name, db_user, engine_version, created_at) VALUES (1, 'postgres', 'app', 'app', '17', 'x')`)
	d := Deps{DB: st, Host: func() Host { return Host{} }}
	one := func() Out {
		t.Helper()
		out, err := d.list(context.Background())
		if err != nil || len(out.Databases) != 1 {
			t.Fatal(out, err)
		}
		return out.Databases[0]
	}
	if o := one(); o.Version != "17" || o.UpgradeTo != "18" || o.UndoTo != "" {
		t.Fatalf("%+v", o)
	}
	run(`UPDATE databases SET engine_version = '18'`)
	run(`INSERT INTO volume_switches(service_id, volume, reason, from_part, to_part, from_target, to_target, from_image, to_image, from_version, to_version, created_at)
		VALUES (1, 'data', 'upgrade', '', 'aaaaaaaa', '/a', '/b', 'x', 'y', '17', '18', '2026-01-03T10:00:00.000Z')`)
	if o := one(); o.UpgradeTo != "" || o.UndoTo != "" {
		t.Fatal("a way back without the old volume:", o.UndoTo)
	}
	run(`INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, created_at, since) VALUES (1, 'data', '', 'kept', 'upgrade', '/a', 'x', 'x')`)
	if o := one(); o.UndoTo != "17" || o.UndoSince != "2026-01-03T10:00:00.000Z" {
		t.Fatalf("%+v", o)
	}
}
