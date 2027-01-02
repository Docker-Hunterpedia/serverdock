package statebackup

import (
	"context"
	"database/sql"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

// Plan 0066 E1: a restored state proves nothing and has seen nothing.
func TestARestoreEndsTheProofsOfPushes(t *testing.T) {
	st := storetest.Open(t)
	for _, q := range []string{
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`,
		`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (1, 1, 'web', 'x', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`,
		`INSERT INTO git_sources(service_id, kind, repo_url, branch, push_proven_at, seen_sha, created_at, updated_at) VALUES (1, 'git', 'https://git.example.com/a/b', 'main', 'x', 'x', 'x', 'x')`,
	} {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	if err := st.WriteTx(ctx, func(tx *sql.Tx) error { return endPushProofs(ctx, tx) }); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := st.R.QueryRow(`SELECT COUNT(*) FROM git_sources WHERE push_proven_at IS NOT NULL OR seen_sha IS NOT NULL`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d %v", left, err)
	}
}
