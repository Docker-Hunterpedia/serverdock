package statebackup

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// A restore leaves its marks in the copy, above every counter of the database it replaces,
// also when that one is ahead of the clock (plan 0054 D6).
func TestARestoreMarksWhatWasMadeBeforeItAboveTheLiveCounters(t *testing.T) {
	ctx := context.Background()
	data, st := liveData(t)
	c, err := create(t, data, st, testKey(t), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	const ahead = int64(1) << 45
	if _, err := st.W.ExecContext(ctx, `INSERT OR REPLACE INTO sqlite_sequence(rowid, name, seq)
		VALUES ((SELECT rowid FROM sqlite_sequence WHERE name = 'deploys'), 'deploys', ?)`, ahead); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(ctx, RestoreConfig{Data: data, Archive: filepath.Join(data, StateDir, c.Name), Passphrase: pass, KnownSchema: store.KnownSchema(), FreeSpace: noLimit}); err != nil {
		t.Fatal(err)
	}
	restored := reopen(t, data)
	m, err := ReadMarks(ctx, restored.R)
	if err != nil {
		t.Fatal(err)
	}
	if m.Deploy <= ahead || m.Service == 0 || m.Project == 0 {
		t.Errorf("marks %+v, want deploys above %d and every counter set", m, ahead)
	}
}
