package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
)

// A disk that takes 35 seconds to wake while a leftover is removed costs the backup nothing:
// the clean-up comes after it. (The clock is synctest's.)
func TestSlowDiskCleanUpDoesNotFailTheBackup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newRig(t)
		g.database("postgres")
		g.deps.Dirs = targets.Dirs{Data: t.TempDir()}
		local := g.must(obj{"kind": "local"})
		g.exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, error, object_key, started_at, finished_at, target_id) VALUES (1, 'shop/db', 'postgres', 'manual', 'failed', 'x', 'serverdock/shop-db/cut.sdbk', '2026-12-09T00:00:00.000Z', '2026-12-09T00:00:00.000Z', ?)`, local.ID)
		partial := filepath.Join(local.Dir, "serverdock/shop-db/cut.sdbk.partial")
		if err := os.MkdirAll(filepath.Dir(partial), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(partial, []byte("half"), 0o600); err != nil {
			t.Fatal(err)
		}
		var slow atomic.Int32
		old := targets.DiskCall
		targets.DiskCall = func(kind string) {
			if kind == "remove" {
				slow.Add(1)
				time.Sleep(35 * time.Second)
			}
		}
		defer func() { targets.DiskCall = old }()
		// The agent's upload, as far as the disk is concerned: refused while a call hangs.
		marker, err := os.ReadFile(filepath.Join(local.Dir, ".serverdock-target"))
		if err != nil {
			t.Fatal(err)
		}
		g.ops.onRun = func(key string) {
			up, err := targets.NewLocal(local.Dir, strings.TrimSpace(string(marker)), func(string) error { return nil }).NewUpload(context.Background(), key)
			if err != nil {
				t.Error("the upload:", err)
				return
			}
			up.Abort()
		}
		g.manualBackup() // fails the test unless the job succeeds
		var verified int
		if err := g.st.R.QueryRow(`SELECT count(*) FROM backups WHERE state = 'verified'`).Scan(&verified); err != nil || verified != 1 || slow.Load() != 1 {
			t.Fatal(verified, slow.Load(), err)
		}
		time.Sleep(time.Minute) // the disk wakes; what was left behind returns
		synctest.Wait()
		if _, err := os.Stat(partial); !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
		g.manualBackup()
		time.Sleep(time.Minute)
		synctest.Wait()
	})
}
