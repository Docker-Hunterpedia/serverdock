package statebackup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// keptState makes a kept folder of a new database, changed by sql.
func keptState(t *testing.T, sql string) (data, name string) {
	t.Helper()
	ctx := context.Background()
	data, name = t.TempDir(), "pre-restore-20260102T030405.000Z"
	dir := filepath.Join(data, "backups", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if sql != "" {
		if _, err := st.W.ExecContext(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return data, name
}

// The practice run of going back looks at the free space before it copies, and says of a
// state from a newer ServerDock that it is that.
func TestRehearseKeptRefusals(t *testing.T) {
	ctx := context.Background()
	data, name := keptState(t, "")
	_, err := RehearseKept(ctx, RehearseConfig{Data: data, KnownSchema: store.KnownSchema(), FreeSpace: func(string) (uint64, error) { return 1 << 20, nil }}, name)
	if !errors.Is(err, ErrNoSpace) {
		t.Error("with little space:", err)
	}
	data, name = keptState(t, `INSERT INTO schema_migrations(version, name, sha256, applied_at) VALUES (999, 'later', 'x', 'x')`)
	rep, err := RehearseKept(ctx, RehearseConfig{Data: data, KnownSchema: store.KnownSchema()}, name)
	if err != nil || rep.Restorable {
		t.Errorf("a newer state: %+v %v", rep, err)
	}
}
