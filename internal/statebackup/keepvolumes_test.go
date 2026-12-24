package statebackup

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// A volume that was being filled when the state was saved keeps a mark: it may be half there.
func TestKeepVolumesTxMarksWhatWasBeingFilled(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	for _, q := range []string{
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`,
		`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at) VALUES (1, 1, 's', 'i', 'tcp', 60, 3, 'stop_first', 10, 10, 'x', 'x')`,
		`INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, created_at, since) VALUES
			(1, 'data', 'aaaaaaaa', 'filling', 'upgrade', '/d', 'x', 'x'), (1, 'data', 'bbbbbbbb', 'ready', 'upgrade', '/d', 'x', 'x'),
			(1, 'data', 'cccccccc', 'failed', 'restore', '/d', 'x', 'x'), (1, 'data', 'dddddddd', 'kept', 'upgrade', '/d', 'x', 'x')`,
	} {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	// Twice: a second restore of the same state keeps the mark.
	for range 2 {
		if err := st.WriteTx(ctx, func(tx *sql.Tx) error { return KeepVolumesTx(ctx, tx, time.Now()) }); err != nil {
			t.Fatal(err)
		}
	}
	var got string
	if err := st.R.QueryRow(`SELECT group_concat(part || ':' || state || ':' || COALESCE(error, '-'), ' ' ORDER BY part) FROM spare_volumes`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "aaaaaaaa:found:was being filled bbbbbbbb:found:- cccccccc:found:was being filled dddddddd:kept:-"; got != want {
		t.Fatal(got)
	}
}
