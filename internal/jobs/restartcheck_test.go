package jobs

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

type rcRig struct {
	st  *store.Store
	js  *Store
	s   *Scheduler
	now time.Time
	mu  sync.Mutex
}

func newRCRig(t *testing.T) *rcRig {
	t.Helper()
	g := &rcRig{st: newEnv(t).st, now: time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)}
	g.js = NewStore(g.st, func() time.Time { g.mu.Lock(); defer g.mu.Unlock(); return g.now })
	s, err := NewScheduler(Config{Store: g.js, Run: func(context.Context, Job) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	g.s = s
	return g
}

func (g *rcRig) advance(d time.Duration) { g.mu.Lock(); g.now = g.now.Add(d); g.mu.Unlock() }

func (g *rcRig) rows(t *testing.T) []struct {
	ID       int64
	State    string
	RunAfter time.Time
	P        RestartCheckPayload
} {
	t.Helper()
	rs, err := g.st.R.Query(`SELECT id, state, run_after, payload_json FROM jobs WHERE kind = ? ORDER BY id`, KindRestartCheck)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	var out []struct {
		ID       int64
		State    string
		RunAfter time.Time
		P        RestartCheckPayload
	}
	for rs.Next() {
		var r struct {
			ID       int64
			State    string
			RunAfter time.Time
			P        RestartCheckPayload
		}
		var ra, pj string
		if err := rs.Scan(&r.ID, &r.State, &ra, &pj); err != nil {
			t.Fatal(err)
		}
		r.RunAfter, _ = ParseTime(ra)
		_ = json.Unmarshal([]byte(pj), &r.P)
		out = append(out, r)
	}
	return out
}

func drain(s *Scheduler) bool {
	select {
	case <-s.notify:
		return true
	default:
		return false
	}
}

func TestRestartCheckIsASystemKind(t *testing.T) {
	if !IsSystemKind(KindRestartCheck) || systemLockKey(KindRestartCheck) != "install:restart_check" || systemTimeout(KindRestartCheck) != 150 {
		t.Fatal("the kind is not wired")
	}
	for _, k := range LongKinds {
		if k == KindRestartCheck {
			t.Fatal("restart_check is not a long kind")
		}
	}
}

func TestEnqueueRestartCheckPushesTheQueuedRow(t *testing.T) {
	g := newRCRig(t)
	ctx := context.Background()
	e1 := RestartPoint{What: "docker", At: "2026-12-11T09:59:30Z"}
	id, ins, err := g.s.EnqueueRestartCheck(ctx, e1, RestartCheckDelay)
	if err != nil || !ins {
		t.Fatal(id, ins, err)
	}
	if !drain(g.s) {
		t.Fatal("the scheduler was not woken")
	}
	rows := g.rows(t)
	if len(rows) != 1 || !rows[0].RunAfter.Equal(g.now.Add(2*time.Minute)) || rows[0].P.First != e1 || rows[0].P.Latest != e1 || rows[0].P.Events != 1 {
		t.Fatalf("%+v", rows)
	}
	// A second restart 90 s later: one row, run_after = the second notice + 2 min, first kept.
	g.advance(90 * time.Second)
	e2 := RestartPoint{What: "server", At: "2026-12-11T10:01:20Z"}
	id2, ins, err := g.s.EnqueueRestartCheck(ctx, e2, RestartCheckDelay)
	if err != nil || ins || id2 != id {
		t.Fatal(id2, ins, err)
	}
	if !drain(g.s) {
		t.Fatal("the scheduler was not woken after the update, so its timer would not move")
	}
	rows = g.rows(t)
	if len(rows) != 1 || !rows[0].RunAfter.Equal(g.now.Add(2*time.Minute)) || rows[0].P.First != e1 || rows[0].P.Latest != e2 || rows[0].P.Events != 2 {
		t.Fatalf("%+v", rows)
	}
	// The scheduler's next-due answer is the later time.
	if due, ok, err := g.js.NextDue(ctx, g.now); err != nil || !ok || !due.Equal(g.now.Add(2*time.Minute)) {
		t.Fatalf("%v %v %v", due, ok, err)
	}
	// A third: events = 3.
	if _, _, err := g.s.EnqueueRestartCheck(ctx, e2, RestartCheckDelay); err != nil {
		t.Fatal(err)
	}
	if rows = g.rows(t); rows[0].P.Events != 3 {
		t.Fatalf("%+v", rows)
	}
}

func TestEnqueueRestartCheckLeavesARunningRow(t *testing.T) {
	g := newRCRig(t)
	ctx := context.Background()
	e1 := RestartPoint{What: "docker", At: "2026-12-11T09:59:30Z"}
	id, _, _ := g.s.EnqueueRestartCheck(ctx, e1, time.Second)
	if _, err := g.st.W.Exec(`UPDATE jobs SET state = 'running' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	e2 := RestartPoint{What: "docker", At: "2026-12-11T10:00:10Z"}
	id2, ins, err := g.s.EnqueueRestartCheck(ctx, e2, RestartCheckDelay)
	if err != nil || !ins || id2 == id {
		t.Fatal(id2, ins, err)
	}
	rows := g.rows(t)
	if len(rows) != 2 || rows[0].State != "running" || rows[0].P.Latest != e1 || rows[1].State != "queued" || rows[1].P.First != e2 {
		t.Fatalf("%+v", rows)
	}
	var lock string
	_ = g.st.R.QueryRow(`SELECT lock_key FROM jobs WHERE id = ?`, id2).Scan(&lock)
	if lock != RestartCheckLockKey {
		t.Fatal(lock)
	}
}

func TestEnqueueRestartCheckConcurrentIsOneRow(t *testing.T) {
	g := newRCRig(t)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := g.s.EnqueueRestartCheck(context.Background(), RestartPoint{What: "docker", At: "2026-12-11T09:59:3" + string(rune('0'+i%10)) + "Z"}, RestartCheckDelay)
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	rows := g.rows(t)
	if len(rows) != 1 || rows[0].P.Events != 8 {
		t.Fatalf("%+v", rows)
	}
}

func TestEnqueueRestartCheckSurvivesReopenAndRejectsBadDelay(t *testing.T) {
	g := newRCRig(t)
	ctx := context.Background()
	if _, _, err := g.s.EnqueueRestartCheck(ctx, RestartPoint{What: "docker", At: "2026-12-11T09:59:30Z"}, 2*time.Hour); err == nil {
		t.Error("a delay of two hours was accepted")
	}
	if _, _, err := g.s.EnqueueRestartCheck(ctx, RestartPoint{What: "docker", At: "2026-12-11T09:59:30Z"}, RestartCheckDelay); err != nil {
		t.Fatal(err)
	}
	// A new Store over the same database (a restart) still finds the row.
	js2 := NewStore(g.st, func() time.Time { return g.now })
	if at, ok, err := js2.QueuedSystem(ctx, KindRestartCheck); err != nil || !ok || !at.Equal(g.now.Add(2*time.Minute)) {
		t.Fatalf("%v %v %v", at, ok, err)
	}
}
