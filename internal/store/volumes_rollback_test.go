package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// An older ServerDock put back on the migrated database (plan 0042): it refuses to start and
// changes nothing. Going back means putting the pre-migration backup back, which it opens.
func TestOlderReleaseOnTheVolumesSchema(t *testing.T) {
	ctx := context.Background()
	older := BuiltinMigrations()[:25] // the release before 0026
	dir := t.TempDir()
	s, err := OpenWith(ctx, dir, Options{Migrations: older})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.W.Exec(`INSERT INTO meta(key, value) VALUES ('before', 'yes')`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenWith(ctx, dir, Options{Migrations: older}); !IsRefusal(err) {
		t.Fatalf("the older release: %v", err)
	}
	s, err = Open(ctx, dir) // nothing was changed by the refusal
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	backups, err := filepath.Glob(filepath.Join(dir, backupDir, "*"))
	if err != nil || len(backups) != 1 {
		t.Fatal(backups, err)
	}
	back := t.TempDir()
	copyFile(t, backups[0], filepath.Join(back, fileName))
	s, err = OpenWith(ctx, back, Options{Migrations: older})
	if err != nil {
		t.Fatal("the backup put back:", err)
	}
	defer s.Close()
	var v string
	if err := s.R.QueryRow(`SELECT value FROM meta WHERE key = 'before'`).Scan(&v); err != nil || v != "yes" {
		t.Fatal(v, err)
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err == nil {
		err = os.WriteFile(to, b, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}
