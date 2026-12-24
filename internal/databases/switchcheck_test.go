package databases

import (
	"context"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func versionStore(t *testing.T) *store.Store {
	t.Helper()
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
	return st
}

func TestCheckVersion(t *testing.T) {
	st := versionStore(t)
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

// What the image says of itself holds, whatever it is called (security M1 of plan 0042).
func TestCheckStartImage(t *testing.T) {
	st := versionStore(t)
	const live, other = "sha256:live", "sha256:other"
	if _, err := st.W.Exec(`INSERT INTO deploys(id, service_id, number, kind, status, snapshot_json, image_id, actor_kind, actor_id, created_at) VALUES (1, 1, 1, 'deploy', 'succeeded', '{}', ?, 'user', '1', 'x')`, live); err != nil {
		t.Fatal(err)
	}
	if _, err := st.W.Exec(`UPDATE services SET active_deploy_id = 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	mysql := func(v string) map[string]string { return map[string]string{"mysql": v} }
	for name, c := range map[string]struct {
		image string
		img   deploy.RunImage
		ok    bool
	}{
		"mysql:9":                  {"mysql:9", deploy.RunImage{ID: other, Engines: mysql("9.7.4.1-1.el9")}, false},
		"mysql:lts":                {"mysql:lts", deploy.RunImage{ID: other, Engines: mysql("9.7.4-1.el9")}, false},
		"a digest":                 {"mysql@sha256:x", deploy.RunImage{ID: other, Engines: mysql("9.7.4")}, false},
		"a tag that lies":          {"mysql:8.4.6@sha256:x", deploy.RunImage{ID: other, Engines: mysql("9.7.4")}, false},
		"latest of this version":   {"mysql:latest", deploy.RunImage{ID: other, Engines: mysql("8.4.9-1.el9")}, true},
		"says nothing":             {"mysql:latest", deploy.RunImage{ID: other}, false},
		"says nothing, but tagged": {"mysql:8.4.9", deploy.RunImage{ID: other}, false},
		"the live image":           {"mysql:latest", deploy.RunImage{ID: live}, true},
	} {
		if err := CheckStartImage(context.Background(), st.R, 1, deploy.Snapshot{ImageRef: c.image}, c.img); (err == nil) != c.ok {
			t.Error(name, err)
		}
	}
	// An app is not asked.
	if err := CheckStartImage(context.Background(), st.R, 2, deploy.Snapshot{ImageRef: "nginx:2"}, deploy.RunImage{ID: other}); err != nil {
		t.Error(err)
	}
}
