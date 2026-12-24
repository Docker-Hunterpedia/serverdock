package databases

import (
	"context"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func TestCheckVersion(t *testing.T) {
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	for _, q := range []string{
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`,
		`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at) VALUES (1, 1, 'db', 'mysql:8.4.6', 'tcp', 60, 3, 'stop_first', 10, 10, 'x', 'x'), (2, 1, 'web', 'nginx:1', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`,
		`INSERT INTO databases(service_id, engine, db_name, db_user, engine_version, created_at) VALUES (1, 'mysql', 'app', 'app', '8.4', 'x')`,
		`INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, engine_version, created_at, since) VALUES (1, 'data', 'aaaaaaaa', 'kept', 'upgrade', '/var/lib/mysql', '9.7', 'x', 'x')`,
	} {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	snap := func(image string, sw *deploy.DataSwitch) deploy.Snapshot {
		return deploy.Snapshot{ImageRef: image, Switch: sw}
	}
	for name, c := range map[string]struct {
		service int64
		snap    deploy.Snapshot
		ok      bool
	}{
		"same version":          {1, snap("mysql:8.4.9", nil), true},
		"a rollback to 9.7":     {1, snap("mysql:9.7.4", nil), false},
		"unknown image":         {1, snap("mysql:latest", nil), true},
		"an app":                {2, snap("nginx:2", nil), true},
		"an upgrade":            {1, snap("mysql:9.7.4", &deploy.DataSwitch{Volume: "data", FromVersion: "8.4", ToVersion: "9.7"}), true},
		"a stale upgrade":       {1, snap("mysql:9.7.4", &deploy.DataSwitch{Volume: "data", FromVersion: "8.0", ToVersion: "9.7"}), false},
		"to a 9.7 volume":       {1, snap("mysql:8.4.6", &deploy.DataSwitch{Volume: "data", ToPart: "aaaaaaaa"}), false},
		"9.7 on its own volume": {1, snap("mysql:9.7.4", &deploy.DataSwitch{Volume: "data", ToPart: "aaaaaaaa"}), true},
		"an unrecorded volume":  {1, snap("mysql:8.4.6", &deploy.DataSwitch{Volume: "data", ToPart: "bbbbbbbb"}), true},
	} {
		if err := CheckVersion(context.Background(), st.R, c.service, c.snap); (err == nil) != c.ok {
			t.Error(name, err)
		}
	}
}
