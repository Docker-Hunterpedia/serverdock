package jobs

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

// Plan 0039: environments.delete checks again, inside each delete's own enqueue, that the
// project is still not a production one. A refusal there must leave nothing behind.
func TestEnqueueDeleteRunsInTxAndItsRefusalRollsBack(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	svc := e.service(t, "web")
	queued, err := e.js.EnqueueDeploy(ctx, deploy(svc))
	if err != nil {
		t.Fatal(err)
	}
	refused := errors.New("not an environment any more")
	n := NewDelete{ServiceID: svc, Target: "p/web", Actor: testActor, InTx: func(context.Context, *sql.Tx) error { return refused }}
	if _, err := e.js.EnqueueDelete(ctx, n); !errors.Is(err, refused) {
		t.Fatalf("delete: %v", err)
	}
	if got := e.state(t, queued.JobID); got != StateQueued {
		t.Errorf("the queued deploy is %s after a refused delete", got)
	}
	var ran bool
	n.InTx = func(ctx context.Context, tx *sql.Tx) error {
		ran = true
		var deletes int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE kind = ?`, KindServiceDelete).Scan(&deletes); err != nil {
			return err
		}
		if deletes != 0 {
			return errors.New("InTx ran after the delete job was inserted")
		}
		return nil
	}
	if _, err := e.js.EnqueueDelete(ctx, n); err != nil || !ran {
		t.Fatalf("delete: %v, InTx ran %v", err, ran)
	}
}
