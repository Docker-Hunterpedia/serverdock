package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The second pass of a support bundle hides what a value with a reference becomes, also when
// neither the variable nor the shared value holds it alone.
func TestComposedValuesForTheBundle(t *testing.T) {
	dir := newData(t)
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, err := secretbox.New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	seal := func(aad string, vars ...map[string]any) []byte {
		pt, _ := json.Marshal(map[string]any{"v": 1, "vars": vars})
		ct, err := box.Seal(aad, pt)
		if err != nil {
			t.Fatal(err)
		}
		return ct
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.W.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at) VALUES (1, 1, 'web', 'nginx:1', 'tcp', 5, 1, 'blue_green', 10, 10, 'x', 'x')`)
	exec(`INSERT INTO shared_env_versions(id, project_id, scope, ciphertext, names_json, actor_kind, actor_id, created_at) VALUES (1, 1, 'project', ?, '[]', 'user', '1', 'x')`,
		seal("shared_env_versions/1/project", map[string]any{"name": "PW", "value": "canary-shared-pw"}))
	exec(`INSERT INTO service_env_versions(id, service_id, version, ciphertext, names_json, actor_kind, actor_id, created_at) VALUES (1, 1, 1, ?, '[]', 'user', '1', 'x')`,
		seal("service_env_versions/1/v1", map[string]any{"name": "URL", "value": "db://u:${{project.PW}}@h", "secret": true, "ref": true}))
	exec(`UPDATE services SET env_version_id = 1 WHERE id = 1`)

	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "serverdock.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	got, err := composedValues(context.Background(), db, box)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, "db://u:canary-shared-pw@h") {
		t.Fatalf("%d values, the filled-in one is not among them", len(got))
	}
}
