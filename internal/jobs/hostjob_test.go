package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

func busyKind(err error) string {
	var b *HostBusyError
	if errors.As(err, &b) {
		return b.Kind
	}
	return ""
}

// Plan 0049 D3: one of a server job, a server update and the self-update at a time.
func TestOneServerChangeAtATime(t *testing.T) {
	ctx := context.Background()
	job := json.RawMessage(`{"job":"unit.restart"}`)
	upd := json.RawMessage(`{"kind":"check"}`)
	enqueue := map[string]func(g *rcRig) error{
		KindHostJob: func(g *rcRig) error { _, err := g.s.EnqueueHostJob(ctx, job); return err },
		KindHostUpdate: func(g *rcRig) error {
			_, _, err := g.s.EnqueueHostUpdate(ctx, upd)
			return err
		},
		KindUpdate: func(g *rcRig) error {
			_, _, err := g.s.EnqueueUpdate(ctx, json.RawMessage(`{"version":"1.0.0"}`))
			return err
		},
	}
	for first := range enqueue {
		for second := range enqueue {
			g := newRCRig(t)
			if err := enqueue[first](g); err != nil {
				t.Fatalf("%s: %v", first, err)
			}
			for _, state := range []string{"queued", "running"} {
				if _, err := g.st.W.Exec(`UPDATE jobs SET state = ?`, state); err != nil {
					t.Fatal(err)
				}
				err := enqueue[second](g)
				switch {
				case first != second && busyKind(err) != first:
					t.Errorf("%s %s, then %s: %v", state, first, second, err)
				case first == KindHostJob && second == KindHostJob && busyKind(err) != KindHostJob:
					t.Errorf("a second server job: %v", err)
				}
			}
			var n int
			g.st.R.QueryRow(`SELECT count(*) FROM jobs WHERE state IN ('queued', 'running') AND kind IN (?, ?, ?)`, KindHostJob, KindHostUpdate, KindUpdate).Scan(&n)
			// A second self-update while one runs queues one behind it, as before this plan.
			if n != 1 && !(first == KindUpdate && second == KindUpdate) {
				t.Errorf("%s then %s: %d rows", first, second, n)
			}
		}
	}
}

// Following a run asks for nothing, so a self-update on trial does not stop it.
func TestFollowOnlyUpdateJobIsNotRefused(t *testing.T) {
	g := newRCRig(t)
	ctx := context.Background()
	if _, _, err := g.s.EnqueueUpdate(ctx, json.RawMessage(`{"version":"1.0.0"}`)); err != nil {
		t.Fatal(err)
	}
	if _, ins, err := g.s.EnqueueHostUpdate(ctx, json.RawMessage(`{"kind":"check","follow_seq":3}`)); err != nil || !ins {
		t.Errorf("%v %v", ins, err)
	}
}

func TestEnqueueHostJobRace(t *testing.T) {
	g := newRCRig(t)
	var inserted atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := g.s.EnqueueHostJob(context.Background(), json.RawMessage(`{}`)); err == nil {
				inserted.Add(1)
			}
		}()
	}
	wg.Wait()
	if inserted.Load() != 1 {
		t.Fatalf("%d of 20 inserted", inserted.Load())
	}
}

func TestRequeueHostJob(t *testing.T) {
	g := newRCRig(t)
	ctx := context.Background()
	if !IsSystemKind(KindHostJob) || systemLockKey(KindHostJob) != HostJobLockKey || systemTimeout(KindHostJob) < 2*3600 {
		t.Error("the kind is not a system kind with its own lock key")
	}
	id, err := g.s.EnqueueHostJob(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := g.js.RequeueHostJob(ctx, id, json.RawMessage(`{"follow":true}`)); ok {
		t.Error("a queued row was requeued")
	}
	if _, err := g.st.W.Exec(`UPDATE jobs SET state = 'running', boot_id = 'old', started_at = ?`, FormatTime(g.now)); err != nil {
		t.Fatal(err)
	}
	rows, err := g.js.RunningHostJobs(ctx, "new")
	if err != nil || len(rows) != 1 {
		t.Fatalf("%v %v", rows, err)
	}
	if ok, err := g.js.RequeueHostJob(ctx, id, json.RawMessage(`{"follow":true}`)); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	row, ok, err := g.js.LatestHostJob(ctx)
	if err != nil || !ok || row.ID != id || row.State != "queued" || string(row.Payload) != `{"follow":true}` {
		t.Errorf("%+v %v %v", row, ok, err)
	}
	if on, _ := g.js.HostJobActive(ctx); !on {
		t.Error("not active")
	}
}
