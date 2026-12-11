package store

import "testing"

// Migration 0014 (plan 0019): the versions-kept setting, the removed mark with its
// trigger, and the backfill for images cleanup removed before it.
func TestMigration0014KeepVersions(t *testing.T) {
	dir := t.TempDir()
	s, err := openWithT(t, dir, Options{Migrations: builtin[:13]})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.W.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	img := func(c string) string {
		b := make([]byte, 64)
		for i := range b {
			b[i] = c[0]
		}
		return "sha256:" + string(b)
	}
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 'web', 'nginx:1', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x')`)
	dep := func(id, n int, image any) {
		exec(`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (?, 1, ?, 'deploy', '{}', 'succeeded', 'user', '1', 'x')`, id, n)
		if image != nil {
			exec(`UPDATE deploys SET image_id = ? WHERE id = ?`, image, id)
		}
	}
	dep(1, 1, img("a")) // cleanup removed it before the migration: its managed_images row is gone
	dep(2, 2, img("b")) // still recorded
	dep(3, 3, nil)      // no image
	dep(4, 4, "not-an-image-id")
	exec(`DELETE FROM managed_images WHERE image_id = ?`, img("a"))
	s.Close()

	s, err = openWithT(t, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var keep int
	if err := s.R.QueryRow(`SELECT keep_versions FROM services WHERE id = 1`).Scan(&keep); err != nil || keep != 10 {
		t.Fatalf("an existing service has keep_versions %d (%v), want 10", keep, err)
	}
	for _, bad := range []int{0, 11} {
		if _, err := s.W.Exec(`UPDATE services SET keep_versions = ? WHERE id = 1`, bad); err == nil {
			t.Fatalf("keep_versions %d accepted", bad)
		}
	}
	removed := func(id int) bool {
		var v *int64
		if err := s.R.QueryRow(`SELECT image_removed_at FROM deploys WHERE id = ?`, id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v != nil
	}
	if !removed(1) || removed(2) || removed(3) || removed(4) {
		t.Fatalf("backfill: #1 %v (want true), #2 %v, #3 %v, #4 %v (want false)", removed(1), removed(2), removed(3), removed(4))
	}

	// The trigger: a later deploy that records the same image clears the mark on all
	// rows of the image, and does not loop.
	if _, err := s.W.Exec(`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (5, 1, 5, 'rollback', '{}', 'queued', 'user', '1', 'x')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.W.Exec(`UPDATE deploys SET image_removed_at = 7 WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	if !removed(2) {
		t.Fatal("the mark was not written")
	}
	if _, err := s.W.Exec(`UPDATE deploys SET image_id = ? WHERE id = 5`, img("b")); err != nil {
		t.Fatal(err)
	}
	if removed(2) || !removed(1) {
		t.Fatalf("after the image came back: #2 removed %v (want false), #1 removed %v (want true: another image)", removed(2), removed(1))
	}
}
