package store_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// A v6 database upgrades to v7: every job row is kept, the deploys -> jobs reference
// still holds, and a job can now end "deferred".
func TestUpgradeFromV6AddsTheDeferredJobState(t *testing.T) {
	ctx := context.Background()
	dir := fixtureDir(t, "v6.db")
	var before int
	{
		ro, err := store.OpenReadOnly(dir, store.ReadOnlyOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := ro.DB.QueryRow(`SELECT count(*) FROM jobs`).Scan(&before); err != nil {
			t.Fatal(err)
		}
		ro.Close()
	}
	s, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var after int
	if err := s.R.QueryRow(`SELECT count(*) FROM jobs`).Scan(&after); err != nil || after != before {
		t.Fatalf("jobs: %d rows after, %d before (%v)", after, before, err)
	}
	mustExec(t, s.W, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
		VALUES ('update', 'install:update', 'deferred', 'system', 'system', 'system', ?, '{}', ?, 60, ?)`, ts, ts, ts)
	if _, err := s.W.Exec(`INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
		VALUES ('update', 'install:update', 'paused', 'system', 'system', 'system', ?, '{}', ?, 60, ?)`, ts, ts, ts); err == nil {
		t.Fatal("an unknown state was accepted")
	}
	rows, err := s.R.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	if rows.Next() {
		t.Fatal("foreign key violations after the rebuild")
	}
	rows.Close()
	var idx int
	if err := s.R.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = 'jobs' AND name IN ('jobs_due', 'jobs_session', 'jobs_one_running_per_lock')`).Scan(&idx); err != nil || idx != 3 {
		t.Fatalf("jobs indexes: %d (%v)", idx, err)
	}
}

// The trial's skip: with SkipPreMigrateBackup the runner takes no pre-migrate backup;
// without it, it does (a stale or terminal update.json never sets the option: the
// server decides that in internal/update).
func TestSkipPreMigrateBackupIsTheOnlyWayToSkipIt(t *testing.T) {
	ctx := context.Background()
	for _, skip := range []bool{true, false} {
		dir := fixtureDir(t, "v6.db")
		s, err := store.OpenWith(ctx, dir, store.Options{SkipPreMigrateBackup: skip})
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
		bs, _ := filepath.Glob(filepath.Join(dir, "backups", "pre-migrate-*.db"))
		if skip && len(bs) != 0 || !skip && len(bs) != 1 {
			t.Errorf("skip=%v: backups %v", skip, bs)
		}
	}
}

// Snapshot, then the restore order: the snapshot replaces the database, -wal and -shm
// are gone, and a second run (snapshot already renamed) reports ErrNotExist.
func TestSnapshotAndRestoreOrder(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, s.W, `INSERT INTO meta(key, value) VALUES ('before', '1')`)
	snap := filepath.Join(dir, "snap.db")
	if err := s.Snapshot(ctx, snap); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(snap); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("snapshot %v %v", st, err)
	}
	mustExec(t, s.W, `INSERT INTO meta(key, value) VALUES ('after', '1')`)
	s.Close()
	unlock, err := store.Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RestoreSnapshot(dir, snap); err != nil {
		t.Fatal(err)
	}
	if err := store.RestoreSnapshot(dir, snap); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("second restore: %v", err)
	}
	for _, sfx := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(filepath.Join(dir, store.FileName+sfx)); err == nil {
			t.Errorf("%s left", sfx)
		}
	}
	// The lock is held: a server could not open the directory.
	if _, err := store.Lock(dir); !errors.Is(err, store.ErrLocked) {
		t.Errorf("second lock: %v", err)
	}
	unlock()
	s2, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	var n int
	_ = s2.R.QueryRow(`SELECT count(*) FROM meta WHERE key IN ('before', 'after')`).Scan(&n)
	if n != 1 {
		t.Fatalf("restored rows %d, want only the one before the snapshot", n)
	}
}

// A half-written state archive is wiped at the next open, like a half-written backup.
func TestHalfWrittenStateArchiveIsWipedAtOpen(t *testing.T) {
	dir := t.TempDir()
	sd := filepath.Join(dir, "backups", "state")
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(sd, "state-x.sdstate.tmp")
	keep := filepath.Join(sd, "state-y.sdstate")
	for _, p := range []string{tmp, keep} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := os.Stat(tmp); err == nil {
		t.Error("the .tmp archive was kept")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Error("a finished archive was removed")
	}
}
