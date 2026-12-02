package deploy

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// oomWrites counts the writes of services.last_oom_at (a trigger in the test database).
func oomWrites(t *testing.T, st *store.Store) *func() int {
	t.Helper()
	mustExec(t, st, `CREATE TABLE oom_writes(service INTEGER, at TEXT)`)
	mustExec(t, st, `CREATE TRIGGER oom_writes_t AFTER UPDATE OF last_oom_at ON services BEGIN INSERT INTO oom_writes VALUES (NEW.id, NEW.last_oom_at); END`)
	n := func() int {
		var c int
		if err := st.R.QueryRow(`SELECT COUNT(*) FROM oom_writes`).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	return &n
}

type tclock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *tclock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *tclock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func oomEv(svc int64, id string) agentops.Event {
	return agentops.Event{Action: "oom", ID: id, Service: strconv.FormatInt(svc, 10)}
}

var quietLog = slog.New(slog.NewTextHandler(io.Discard, nil))

// A container that is killed over and over costs one write a minute for its service,
// whatever the number of events, and another service is counted on its own.
func TestOOMEventWritesAtMostOncePerServicePerMinute(t *testing.T) {
	st := openStore(t)
	a, b := addService(t, st, "a"), addService(t, st, "b")
	writes := *oomWrites(t, st)
	clk := &tclock{t: time.Date(2026, 12, 1, 14, 2, 10, 0, time.UTC)}
	tr := NewOOMTracker(clk.now)
	ctx := context.Background()

	for i := 0; i < 50; i++ {
		tr.Note(oomEv(a, strings.Repeat("a", 64)))
		if i%7 == 0 {
			tr.Flush(ctx, st, quietLog)
		}
		clk.add(time.Second) // 50 s in all: inside the minute
	}
	tr.Note(oomEv(b, strings.Repeat("b", 64)))
	tr.Flush(ctx, st, quietLog)
	if n := writes(); n != 2 {
		t.Fatalf("%d writes for 50 events of one service and one of another, want 2", n)
	}
	// The minute is over: the next event writes again, and only that one.
	clk.add(30 * time.Second)
	tr.Note(oomEv(a, strings.Repeat("a", 64)))
	tr.Note(oomEv(a, strings.Repeat("a", 64)))
	tr.Flush(ctx, st, quietLog)
	if n := writes(); n != 3 {
		t.Fatalf("%d writes after the minute, want 3", n)
	}
	var at string
	if err := st.R.QueryRow(`SELECT last_oom_at FROM services WHERE id = ?`, a).Scan(&at); err != nil || at != "2026-12-01T14:03:30.000Z" {
		t.Errorf("last_oom_at %q %v", at, err)
	}
	// Other actions never count, and a Flush with nothing to write writes nothing.
	tr.Note(agentops.Event{Action: "die", ID: strings.Repeat("c", 64), Service: strconv.FormatInt(a, 10)})
	clk.add(time.Hour)
	tr.Flush(ctx, st, quietLog)
	if n := writes(); n != 3 {
		t.Errorf("%d writes", n)
	}
	// An event with no service label, or a service that does not exist, writes nothing.
	tr.Note(agentops.Event{Action: "oom", ID: strings.Repeat("d", 64)})
	tr.Note(oomEv(999, strings.Repeat("d", 64)))
	tr.Flush(ctx, st, quietLog)
	if n := writes(); n != 3 {
		t.Errorf("%d writes", n)
	}
}

// The time shown is the event's own when it is sane, else now.
func TestOOMEventTimeIsTheEventsUnlessItIsInTheFuture(t *testing.T) {
	st := openStore(t)
	a := addService(t, st, "a")
	now := time.Date(2026, 12, 1, 14, 2, 10, 0, time.UTC)
	for name, tc := range map[string]struct {
		ev   int64
		want string
	}{
		"the event's own time":  {now.Add(-5 * time.Second).Unix(), "2026-12-01T14:02:05.000Z"},
		"no time":               {0, "2026-12-01T14:02:10.000Z"},
		"a clock that is ahead": {now.Add(time.Hour).Unix(), "2026-12-01T14:02:10.000Z"},
	} {
		tr := NewOOMTracker(func() time.Time { return now })
		e := oomEv(a, strings.Repeat("a", 64))
		e.Time = tc.ev
		tr.Note(e)
		tr.Flush(context.Background(), st, quietLog)
		var at string
		if err := st.R.QueryRow(`SELECT last_oom_at FROM services WHERE id = ?`, a).Scan(&at); err != nil || at != tc.want {
			t.Errorf("%s: %q %v, want %q", name, at, err, tc.want)
		}
	}
}

// The coalescing timestamps are per service and go away with it: a delete forgets
// its service, and a service that no longer has a row is dropped by the Flush that
// finds none. The id list is bounded too.
func TestOOMCoalesceMapPrunedOnServiceDelete(t *testing.T) {
	g := newRRig(t)
	tr := NewOOMTracker(nil)
	g.runner.cfg.OOM = tr
	other := g.service("other")
	tr.Note(oomEv(g.svc, strings.Repeat("a", 64)))
	tr.Note(oomEv(other, strings.Repeat("b", 64)))
	if tr.Tracked() != 2 {
		t.Fatalf("tracked %d", tr.Tracked())
	}
	if _, err := g.runner.deleteRows(context.Background(), g.svc); err != nil {
		t.Fatal(err)
	}
	if tr.Tracked() != 1 {
		t.Fatalf("tracked %d after the delete, want 1 (the other service)", tr.Tracked())
	}
	// The unwritten event of the deleted service is gone as well.
	tr.Flush(context.Background(), g.st, quietLog)
	var n int
	if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM services WHERE last_oom_at IS NOT NULL`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d services have last_oom_at, %v", n, err)
	}
	// An event that arrives for a service already deleted is dropped by the Flush.
	tr.Note(oomEv(424242, strings.Repeat("c", 64)))
	if tr.Tracked() != 2 {
		t.Fatalf("tracked %d", tr.Tracked())
	}
	tr.Flush(context.Background(), g.st, quietLog)
	if tr.Tracked() != 1 {
		t.Errorf("tracked %d after a flush found no row, want 1", tr.Tracked())
	}
}

func TestOOMTrackerIsBoundedAndNilSafe(t *testing.T) {
	var none *OOMTracker
	none.Note(oomEv(1, "x"))
	none.Forget(1)
	none.Flush(context.Background(), nil, nil)
	if none.Seen("x") || none.Tracked() != 0 {
		t.Error("a nil tracker saw something")
	}
	tr := NewOOMTracker(nil)
	for i := 0; i < 5*maxOOMSeen; i++ {
		tr.Note(agentops.Event{Action: "oom", ID: fmt.Sprintf("%064d", i)})
	}
	if len(tr.seen) != maxOOMSeen {
		t.Errorf("%d ids kept, want %d", len(tr.seen), maxOOMSeen)
	}
	if tr.Seen(fmt.Sprintf("%064d", 0)) || !tr.Seen(fmt.Sprintf("%064d", 5*maxOOMSeen-1)) {
		t.Error("the oldest id should have been dropped and the newest kept")
	}
	for i := 1; i <= maxOOMServices+10; i++ {
		tr.Note(oomEv(int64(i), "s"))
	}
	if tr.Tracked() != maxOOMServices {
		t.Errorf("%d services tracked, want at most %d", tr.Tracked(), maxOOMServices)
	}
}

// The wiring: an oom event on the stream reaches last_oom_at through the reconciler's
// own loop, once a minute, and the same stream's other events are untouched.
func TestOOMEventReachesTheDatabaseThroughTheReconciler(t *testing.T) {
	clk := &tclock{t: time.Date(2026, 12, 1, 14, 2, 10, 0, time.UTC)}
	tr := NewOOMTracker(clk.now)
	g := newRecRig(t, func(_ *recRig, c *ReconcilerConfig) { c.OOM = tr })
	writes := *oomWrites(t, g.st)
	_, id := g.activeDeploy(g.svc, 1, "10.250.0.2", true)
	g.run()
	g.waitUp()
	for i := 0; i < 5; i++ {
		g.rops.emit("oom", id, g.svc)
	}
	g.until("the first write", func() bool { return writes() == 1 })
	g.rops.emit("oom", id, g.svc)
	time.Sleep(50 * time.Millisecond) // the loop has had every chance to write a second time
	if n := writes(); n != 1 {
		t.Fatalf("%d writes inside the minute", n)
	}
	clk.add(2 * time.Minute)
	g.rops.emit("oom", id, g.svc)
	g.until("the write after the minute", func() bool { return writes() == 2 })
	if !tr.Seen(id) {
		t.Error("the gate would not have seen the container")
	}
	// The container itself is still running: an oom event makes no claim that it restarted.
	if !g.runningC(id) {
		t.Error("the container was touched")
	}
}

// The Overview entry shows until the next successful deploy, or for 24 hours,
// decided when it is read, and it names the limit the live version runs with.
func TestOOMEntryHiddenAfterADeployOr24h(t *testing.T) {
	g := newSvcRig(t)
	open(t, g.r)
	g.create("shop", "api", nil)
	var svc int64
	if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'api'`).Scan(&svc); err != nil {
		t.Fatal(err)
	}
	snap := snapWith(func(s *Snapshot) { s.MemoryMB = 256 })
	raw, _ := snap.Marshal()
	live := addDeployWithSnap(t, g.st, svc, 1, "succeeded", "10.250.0.2", string(raw))
	mustExec(t, g.st, `UPDATE deploys SET finished_at = '2026-11-22T09:00:00.000Z' WHERE id = ?`, live)
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, live, svc)

	if o := g.get("shop/api"); o.OOM != nil || o.LastOOMAt != "" {
		t.Fatalf("no oom yet: %+v", o)
	}
	// 11:00 today: shown, with the limit of the live version.
	mustExec(t, g.st, `UPDATE services SET last_oom_at = '2026-11-22T11:00:00.000Z', last_oom_deploy_id = ? WHERE id = ?`, live, svc)
	o := g.get("shop/api")
	if o.OOM == nil || o.OOM.At != "2026-11-22T11:00:00.000Z" || o.OOM.MemoryMB != 256 || o.OOM.Deploy != 1 || !o.OOM.Live || o.LastOOMAt == "" {
		t.Fatalf("a recent oom after the live deploy: %+v", o.OOM)
	}
	// A deploy that succeeded BEFORE the oom does not hide it; one after it does.
	next := addDeployWithSnap(t, g.st, svc, 2, "succeeded", "10.250.0.3", string(raw))
	mustExec(t, g.st, `UPDATE deploys SET finished_at = '2026-11-22T10:59:59.000Z' WHERE id = ?`, next)
	if o := g.get("shop/api"); o.OOM == nil {
		t.Error("a deploy that finished before the oom hid it")
	}
	// A failed deploy after it does not hide it either.
	failed := addDeployWithSnap(t, g.st, svc, 3, "failed", nil, string(raw))
	mustExec(t, g.st, `UPDATE deploys SET finished_at = '2026-11-22T11:30:00.000Z' WHERE id = ?`, failed)
	if o := g.get("shop/api"); o.OOM == nil {
		t.Error("a failed deploy hid the entry")
	}
	mustExec(t, g.st, `UPDATE deploys SET finished_at = '2026-11-22T11:30:00.000Z' WHERE id = ?`, next)
	if o := g.get("shop/api"); o.OOM != nil || o.LastOOMAt != "2026-11-22T11:00:00.000Z" {
		t.Errorf("a successful deploy after the oom: entry %+v, last_oom_at %q (the fact stays)", o.OOM, o.LastOOMAt)
	}
	// Without a later deploy, 24 hours hide it: 23 h 59 m shows, 24 h does not.
	mustExec(t, g.st, `UPDATE deploys SET finished_at = '2026-11-22T08:00:00.000Z' WHERE id = ?`, next)
	g.clk.t = time.Date(2026, 11, 23, 10, 59, 0, 0, time.UTC)
	if o := g.get("shop/api"); o.OOM == nil {
		t.Error("hidden before 24 h")
	}
	g.clk.Add(time.Minute)
	if o := g.get("shop/api"); o.OOM != nil {
		t.Errorf("still shown at 24 h: %+v", o.OOM)
	}
	// The same rule for the list.
	list := must[ServicesOut](g, "services.list", m{})
	if len(list.Services) != 1 || list.Services[0].OOM != nil || list.Services[0].LastOOMAt == "" {
		t.Errorf("list: %+v", list.Services)
	}
}

func TestOOMEntryRule(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		oom, ok string
		show    bool
	}{
		"none":               {"", "", false},
		"recent, no deploy":  {"2026-12-01T11:00:00.000Z", "", true},
		"deploy before":      {"2026-12-01T11:00:00.000Z", "2026-12-01T10:00:00.000Z", true},
		"deploy after":       {"2026-12-01T11:00:00.000Z", "2026-12-01T11:30:00.000Z", false},
		"deploy at the same": {"2026-12-01T11:00:00.000Z", "2026-12-01T11:00:00.000Z", false},
		"a day old":          {"2026-11-30T12:00:00.000Z", "", false},
		"almost a day":       {"2026-11-30T12:00:01.000Z", "", true},
		"unreadable":         {"yesterday", "", false},
		"unreadable deploy":  {"2026-12-01T11:00:00.000Z", "x", true},
	} {
		if _, got := OOMEntry(tc.oom, tc.ok, now); got != tc.show {
			t.Errorf("%s: %v, want %v", name, got, tc.show)
		}
	}
}

// The entry names the limit of the deploy whose container was killed, never the live
// version's: a candidate that ran out of memory under its own (smaller) limit, an older
// blue-green container that kept running after the switch, and an event that named no
// deploy at all.
func TestOOMEntryNamesTheKilledDeploysLimit(t *testing.T) {
	g := newSvcRig(t)
	open(t, g.r)
	g.create("shop", "api", nil)
	var svc int64
	if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'api'`).Scan(&svc); err != nil {
		t.Fatal(err)
	}
	withMem := func(mb int) string {
		raw, _ := snapWith(func(s *Snapshot) { s.MemoryMB = mb }).Marshal()
		return string(raw)
	}
	old := addDeployWithSnap(t, g.st, svc, 1, "succeeded", "10.250.0.2", withMem(128))
	live := addDeployWithSnap(t, g.st, svc, 2, "succeeded", "10.250.0.3", withMem(512))
	cand := addDeployWithSnap(t, g.st, svc, 3, "running", "10.250.0.4", withMem(64))
	for _, d := range []int64{old, live} {
		mustExec(t, g.st, `UPDATE deploys SET finished_at = '2026-11-22T08:00:00.000Z' WHERE id = ?`, d)
	}
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = ?, last_oom_at = '2026-11-22T11:00:00.000Z' WHERE id = ?`, live, svc)
	for name, tc := range map[string]struct {
		deploy       any
		num, mb      int
		liveVersion  bool
		wantDeployed bool
	}{
		"the live version":                          {live, 2, 512, true, true},
		"a candidate, not live, with its own limit": {cand, 3, 64, false, true},
		"the old blue-green container":              {old, 1, 128, false, true},
		"an event with no deploy":                   {nil, 0, 0, false, false},
	} {
		mustExec(t, g.st, `UPDATE services SET last_oom_deploy_id = ? WHERE id = ?`, tc.deploy, svc)
		o := g.get("shop/api").OOM
		if o == nil || o.Deploy != tc.num || o.MemoryMB != tc.mb || o.Live != tc.liveVersion {
			t.Errorf("%s: %+v, want deploy %d, %d MB, live %v", name, o, tc.num, tc.mb, tc.liveVersion)
		}
	}
	// A deploy of ANOTHER service is never read: the join checks the service.
	g.create("shop", "other", nil)
	var other int64
	_ = g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'other'`).Scan(&other)
	foreign := addDeployWithSnap(t, g.st, other, 1, "succeeded", "10.250.0.9", withMem(32))
	mustExec(t, g.st, `UPDATE services SET last_oom_deploy_id = ? WHERE id = ?`, foreign, svc)
	if o := g.get("shop/api").OOM; o == nil || o.Deploy != 0 || o.MemoryMB != 0 {
		t.Errorf("another service's deploy was read: %+v", o)
	}
	// The deploy's pruning leaves the entry without a limit, not with the live one's.
	mustExec(t, g.st, `UPDATE services SET last_oom_deploy_id = ? WHERE id = ?`, cand, svc)
	mustExec(t, g.st, `DELETE FROM deploys WHERE id = ?`, cand)
	if o := g.get("shop/api").OOM; o == nil || o.Deploy != 0 || o.MemoryMB != 0 {
		t.Errorf("after the deploy was deleted: %+v", o)
	}
}

// The event's deploy label is kept (the service's own deploys only), and the write that
// fails is put back for the next flush instead of being dropped.
func TestOOMFlushKeepsTheDeployAndRequeuesAFailedWrite(t *testing.T) {
	st := openStore(t)
	a, b := addService(t, st, "a"), addService(t, st, "b")
	da := addDeploy(t, st, a, 1, "succeeded", "10.250.0.2")
	db := addDeploy(t, st, b, 1, "succeeded", "10.250.0.3")
	clk := &tclock{t: time.Date(2026, 12, 1, 14, 2, 10, 0, time.UTC)}
	tr := NewOOMTracker(clk.now)
	ctx := context.Background()
	ev := func(svc, dep int64) agentops.Event {
		e := oomEv(svc, strings.Repeat("a", 64))
		e.Deploy = strconv.FormatInt(dep, 10)
		return e
	}
	tr.Note(ev(a, da))
	tr.Note(ev(b, da)) // a label naming another service's deploy
	tr.Flush(ctx, st, quietLog)
	var got, other *int64
	if err := st.R.QueryRow(`SELECT last_oom_deploy_id FROM services WHERE id = ?`, a).Scan(&got); err != nil || got == nil || *got != da {
		t.Errorf("service a: %v %v", got, err)
	}
	if err := st.R.QueryRow(`SELECT last_oom_deploy_id FROM services WHERE id = ?`, b).Scan(&other); err != nil || other != nil {
		t.Errorf("service b kept a deploy of another service: %v %v", other, err)
	}
	_ = db
	// A write that fails (the table is locked out by a trigger) is requeued, not dropped.
	clk.add(2 * time.Minute)
	mustExec(t, st, `CREATE TRIGGER oom_block BEFORE UPDATE OF last_oom_at ON services BEGIN SELECT RAISE(ABORT, 'blocked'); END`)
	tr.Note(ev(a, da))
	tr.Flush(ctx, st, quietLog)
	var at string
	_ = st.R.QueryRow(`SELECT last_oom_at FROM services WHERE id = ?`, a).Scan(&at)
	if at != "2026-12-01T14:02:10.000Z" {
		t.Fatalf("the blocked write went through: %q", at)
	}
	mustExec(t, st, `DROP TRIGGER oom_block`)
	tr.Flush(ctx, st, quietLog) // no new event: the requeued one is written
	_ = st.R.QueryRow(`SELECT last_oom_at FROM services WHERE id = ?`, a).Scan(&at)
	if at != "2026-12-01T14:04:10.000Z" {
		t.Errorf("the failed write was dropped: last_oom_at %q", at)
	}
	// A newer event that arrived while the failed batch was out wins over the requeued one.
	clk.add(2 * time.Minute)
	old := map[int64]oomPending{a: {at: clk.now().Add(-time.Hour), deploy: da}}
	tr.mu.Lock()
	tr.pending = map[int64]oomPending{a: {at: clk.now(), deploy: da}}
	tr.requeueLocked(old)
	p := tr.pending[a]
	tr.mu.Unlock()
	if !p.at.Equal(clk.now()) {
		t.Errorf("the requeued event replaced a newer one: %v", p.at)
	}
}

// A container killed in a loop is one id in the ring (it must not push out the id of a
// candidate that a gate is still asking about), and a full service map drops the entries
// that no longer coalesce anything instead of ignoring every new service.
func TestOOMRingDedupsAndAFullMapPrunesOldEntries(t *testing.T) {
	clk := &tclock{t: time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)}
	tr := NewOOMTracker(clk.now)
	for i := 0; i < 500; i++ {
		tr.Note(oomEv(1, strings.Repeat("c", 64)))
	}
	if len(tr.seen) != 1 {
		t.Errorf("%d ids for one container", len(tr.seen))
	}
	tr.Note(oomEv(2, strings.Repeat("d", 64)))
	for i := 0; i < 5*maxOOMSeen; i++ {
		tr.Note(agentops.Event{Action: "oom", ID: fmt.Sprintf("%064d", i%3)}) // three ids, again and again
	}
	if len(tr.seen) != 5 || !tr.Seen(strings.Repeat("c", 64)) {
		t.Errorf("ring %d ids, the early ones lost", len(tr.seen))
	}
	tr = NewOOMTracker(clk.now)
	for i := 1; i <= maxOOMServices; i++ {
		tr.Note(oomEv(int64(i), "s"))
	}
	tr.Note(oomEv(maxOOMServices+1, "s"))
	if tr.Tracked() != maxOOMServices {
		t.Fatalf("a full map took a new service inside the window: %d", tr.Tracked())
	}
	clk.add(2 * oomWriteEvery)
	tr.Note(oomEv(maxOOMServices+1, "s"))
	if tr.Tracked() != 1 {
		t.Errorf("after the window the old entries stay: %d tracked, want 1", tr.Tracked())
	}
}
