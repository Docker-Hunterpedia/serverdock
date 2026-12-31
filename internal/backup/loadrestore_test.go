package backup

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// stateRestored makes a state backup of the rig's ServerDock now and restores it into a new
// data directory, which it returns.
func stateRestored(t *testing.T, st *store.Store) string {
	t.Helper()
	const pass = "a passphrase long enough for a state backup"
	key, mac, err := statebackup.NewKey(pass, nil)
	if err != nil {
		t.Fatal(err)
	}
	from, to := t.TempDir(), t.TempDir()
	noLimit := func(string) (uint64, error) { return 1 << 40, nil }
	c, err := statebackup.Create(context.Background(), statebackup.CreateConfig{Data: from, Pub: key, MACKey: mac, Version: "0.3.0", Snapshot: st.Snapshot, FreeSpace: noLimit})
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := store.Lock(to)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, err := statebackup.Restore(context.Background(), statebackup.RestoreConfig{Data: to, Archive: filepath.Join(from, statebackup.StateDir, c.Name),
		Passphrase: pass, KnownSchema: store.KnownSchema(), FreeSpace: noLimit}); err != nil {
		t.Fatal(err)
	}
	return to
}

// A state backup made while a load runs holds it as running. Restored weeks later, that load
// is long over: nothing may be asked of the live database on its word.
func TestARestoredStateBackupSettlesNoLoad(t *testing.T) {
	for _, engine := range []string{databases.MySQL, databases.Redis} {
		t.Run(engine, func(t *testing.T) {
			g := newLoadRig(t, engine)
			// Empty before: the case in which settling empties the database.
			id := g.cutAt(engine, stageLoading, true)
			g2 := newRigIn(t, stateRestored(t, g.st))
			store := newLoadStore(g2, t.TempDir())
			f := &loadFake{fakeOps: g2.ops}
			g2.deps.Ops, g2.ops.deploy = f, "7"
			g2.deps.LoadRetry, g2.deps.LoadSettleFor = time.Millisecond, 50*time.Millisecond
			settle, err := g2.run.SettleLoads(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			settle(context.Background())
			if did := f.did(); len(did) != 0 {
				t.Errorf("the live database was touched: %v", did)
			}
			l, err := store.Get(context.Background(), id)
			if err != nil || l.State != loads.Failed || l.Error == "" {
				t.Errorf("%v %s %q", err, l.State, l.Error)
			}
		})
	}
}
