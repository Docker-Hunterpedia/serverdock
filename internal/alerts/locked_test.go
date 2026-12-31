package alerts

import (
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0067, D5: the alert of a backup says the lock only from this very backup's row.
func TestABackupAlertSaysALockedTableOfItsOwnRow(t *testing.T) {
	locked := "the backup failed: " + store.LockWaitNote + ` Table "orders" (schema "public") is locked.`
	other := "the backup failed: the dump command failed (exit 1): " + store.LockWaitNote
	for name, c := range map[string]struct {
		row   int64
		state string
		named bool
	}{
		"its row":                     {1, "failed", true},
		"a failure before any row":    {0, "failed", false},
		"a database's text":           {2, "failed", false},
		"a row that is not a failure": {1, "verified", false},
	} {
		t.Run(name, func(t *testing.T) {
			e, f, _, st := rig(t)
			seedService(t, st)
			for id, reason := range []string{locked, other} {
				if _, err := st.W.Exec(`INSERT INTO backups(id, service_id, service_ref, engine, kind, state, object_key, error, started_at)
					VALUES (?, 1, 'shop/api', 'postgres', 'scheduled', ?, ?, ?, 'x')`, id+1, c.state, name+reason, reason); err != nil {
					t.Fatal(err)
				}
			}
			e.BackupFinished(1, true, true, c.row)
			e.Wait()
			if f.count() != 1 || strings.Contains(f.sent[0].Text, `Table "orders"`) != c.named || !strings.Contains(f.sent[0].Text, "The scheduled backup of shop/api failed") {
				t.Fatalf("sent %+v", f.sent)
			}
		})
	}
}
