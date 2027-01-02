package backup

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
)

// cutAt leaves a load as a stop of ServerDock leaves it: running at this stage, its job over.
func (g *loadRig) cutAt(engine, stage string, wasEmpty bool) string {
	g.t.Helper()
	dump := loadedDump
	switch engine {
	case databases.MySQL:
		dump = mysqlDump
	case databases.Redis:
		dump = "REDIS0011\xfe\x00\x00\x01a\x011\xff\x00\x00\x00\x00\x00\x00\x00\x00"
	case databases.MongoDB:
		g.t.Skip("MongoDB takes MySQL's way through settling")
	}
	id := g.upload(dump)
	if _, err := g.st.W.Exec(`UPDATE loads SET state = 'running', stage = ?, was_empty = ? WHERE id = ?`, stage, wasEmpty, id); err != nil {
		g.t.Fatal(err)
	}
	return id
}

func (g *loadRig) settle(id string) loads.Load {
	g.t.Helper()
	settle, err := g.run.SettleLoads(context.Background())
	if err != nil {
		g.t.Fatal(err)
	}
	settle(context.Background())
	l, err := g.store.Get(context.Background(), id)
	if err != nil {
		g.t.Fatal(err)
	}
	return l
}

// The rows of D6 that TestSettlingACutLoad has no kill for.
func TestSettlingTheOtherRows(t *testing.T) {
	for _, c := range []struct {
		name, engine, stage string
		wasEmpty            bool
		at                  agentops.LoadInfo
		state, want         string
		steps               []string
	}{
		{"while apps were stopped", databases.MySQL, stageStopping, false, agentops.LoadInfo{}, loads.Failed, "Nothing was changed", nil},
		// Postgres: `loaded` is written after the exchange; the old one may still be there.
		{"Postgres, loaded, old still there", databases.Postgres, stageLoaded, false, agentops.LoadInfo{Has: true, HasOld: true}, loads.Done, "data was loaded", []string{"drop_old"}},
		{"Postgres, loaded, into an empty one", databases.Postgres, stageLoaded, true, agentops.LoadInfo{Has: true}, loads.Done, "data was loaded", []string{"drop_old"}},
		{"Postgres, failed and cleaned up", databases.Postgres, stageCleared, false, agentops.LoadInfo{}, loads.Failed, "had failed", nil},
		{"MySQL, failed and cleaned up, was empty", databases.MySQL, stageCleared, true, agentops.LoadInfo{}, loads.Failed, "had failed", nil},
		{"Redis, empty before", databases.Redis, stageLoading, true, agentops.LoadInfo{}, loads.Failed, "empty, as before", []string{"discard"}},
		{"Redis, data before", databases.Redis, stageLoading, false, agentops.LoadInfo{}, loads.Incomplete, "incomplete", []string{"discard"}},
		{"MySQL, empty before", databases.MySQL, stageLoading, true, agentops.LoadInfo{}, loads.Failed, "empty, as before", []string{"end", "prepare"}},
		{"MySQL, cut while preparing, data before", databases.MySQL, stagePreparing, false, agentops.LoadInfo{}, loads.Incomplete, "incomplete", []string{"end", "ensure"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newLoadRig(t, c.engine)
			id := g.cutAt(c.engine, c.stage, c.wasEmpty)
			g.f.state = c.at
			before := len(g.f.did())
			l := g.settle(id)
			if l.State != c.state || !strings.Contains(l.Error, c.want) {
				t.Fatalf("%s %q", l.State, l.Error)
			}
			if did := g.f.did()[before:]; !slices.Equal(did, c.steps) {
				t.Errorf("steps %v, want %v", did, c.steps)
			}
			// Once anything was removed, it is written that the load is over: before apps start.
			if c.state == loads.Failed && (slices.Contains(c.steps, "discard") || slices.Contains(c.steps, "prepare")) && l.Stage != stageCleared {
				t.Errorf("stage %q", l.Stage)
			}
		})
	}
}

// A database that was not empty is left incomplete and its apps stay stopped.
func TestSettlingAnIncompleteLoadStartsNoApp(t *testing.T) {
	g := newLoadRig(t, databases.MySQL)
	g.app()
	id := g.cutAt(databases.MySQL, stageLoading, false)
	if _, err := g.st.W.Exec(`UPDATE loads SET stopped_json = '[{"service":2,"ref":"shop/web"}]' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := g.st.W.Exec(`UPDATE services SET stopped_at = 'x' WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	if l := g.settle(id); l.State != loads.Incomplete || g.starts(2) != 0 {
		t.Fatal(l.State, l.Error, g.starts(2))
	}
}

// The emptying of a database that was empty before is tried until it works.
type refusesOnce struct {
	*loadFake
	n int
}

func (f *refusesOnce) DatabaseLoad(ctx context.Context, a agentops.LoadArgs) (agentops.LoadInfo, error) {
	if a.Step == agentops.LoadPrepare {
		if f.n++; f.n == 1 {
			return agentops.LoadInfo{}, context.DeadlineExceeded
		}
	}
	return f.loadFake.DatabaseLoad(ctx, a)
}

func TestSettlingTriesAgain(t *testing.T) {
	g := newLoadRig(t, databases.MySQL)
	id := g.cutAt(databases.MySQL, stageLoading, true)
	ops := &refusesOnce{loadFake: g.f}
	g.deps.Ops = ops
	if l := g.settle(id); l.State != loads.Failed || !strings.Contains(l.Error, "empty, as before") || ops.n != 2 {
		t.Fatal(l.State, l.Error, ops.n)
	}
}

// Until `loaded` is on the disk, Postgres keeps the old database.
func TestTheOldDatabaseStaysUntilLoadedIsWritten(t *testing.T) {
	g := newLoadRig(t, databases.Postgres)
	id := g.upload(loadedDump)
	if _, err := g.st.W.Exec(`CREATE TRIGGER no_loaded BEFORE UPDATE OF stage ON loads WHEN NEW.stage = 'loaded' BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	ran := make(chan loads.Load, 1)
	go func() {
		l, _ := g.press(person(true), id, nil)
		ran <- l
	}()
	for deadline := time.Now().Add(20 * time.Second); !slices.Contains(g.f.did(), agentops.LoadExchange); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(g.f.did())
		}
	}
	select {
	case l := <-ran:
		t.Fatalf("it ended: %s %q", l.State, l.Error)
	case <-time.After(1200 * time.Millisecond):
	}
	if slices.Contains(g.f.did(), agentops.LoadDropOld) {
		t.Fatal("the old database was removed before the end of the load was written")
	}
	if _, err := g.st.W.Exec(`DROP TRIGGER no_loaded`); err != nil {
		t.Fatal(err)
	}
	select {
	case l := <-ran:
		if l.State != loads.Done || !slices.Contains(g.f.did(), agentops.LoadDropOld) {
			t.Fatal(l.State, l.Error, g.f.did())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("it did not go on")
	}
}

// demoted is the person as they are when the job runs: no longer an administrator.
type demoted struct{}

func (demoted) RefreshJobActor(_ context.Context, a actions.Actor, _ time.Time) (actions.Actor, error) {
	return actions.UserSessionActor("1", "s1", actions.RoleMember, actions.ScopeWrite, time.Now().AddDate(1, 0, 0)), nil
}

func TestARoleLostWhileTheLoadWaitedLoadsNothing(t *testing.T) {
	g := newLoadRig(t, databases.Postgres)
	id := g.upload(loadedDump)
	out, err := g.call(person(true), "databases.load", map[string]any{"service": "shop/db", "upload": id}, "shop/db")
	if err != nil {
		t.Fatal(err)
	}
	g.deps.Refresh = demoted{}
	job := out.(QueuedOut).Job
	g.st.W.Exec(`UPDATE jobs SET state = 'running' WHERE id = ?`, job)
	before := len(g.f.did())
	_ = g.runJob(job)
	for _, step := range g.f.did()[before:] {
		if step != agentops.LoadInspect {
			t.Errorf("the database was touched: %s", step)
		}
	}
	l, err := g.store.Get(context.Background(), id)
	if err != nil || l.State == loads.Done {
		t.Fatal(err, l.State, l.Error)
	}
	t.Log(l.State, l.Error)
}

// loads.get says what is true now: not an app that runs again, not an incomplete database
// that a backup was put back into, not a new volume that is no longer waiting.
func TestWhatALoadSaysEndsWhenItIsNotSoAnyMore(t *testing.T) {
	g := newLoadRig(t, databases.MySQL)
	g.app()
	g.target()
	id := g.upload(mysqlDump)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := g.st.W.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE loads SET state = 'incomplete', stopped_json = '[{"service":2,"ref":"shop/web","job":0}]', finished_at = '2026-12-01T10:00:00.000Z' WHERE id = ?`, id)
	get := func(volume string) *loads.View {
		t.Helper()
		out, err := g.call(person(true), "loads.get", map[string]any{"service": "shop/db", "volume": volume})
		if err != nil {
			t.Fatal(err)
		}
		return out.(loads.GetOut).Load
	}
	exec(`UPDATE services SET stopped_at = 'x' WHERE id = 2`)
	if v := get(""); !strings.Contains(string(v.Stopped), "shop/web") || v.PutBack != "" {
		t.Fatalf("stopped %s, put back %q", v.Stopped, v.PutBack)
	}
	exec(`UPDATE services SET stopped_at = NULL WHERE id = 2`)
	if v := get(""); len(v.Stopped) != 0 {
		t.Errorf("an app that runs is still said to be stopped: %s", v.Stopped)
	}
	exec(`INSERT INTO backups(id, service_id, service_ref, engine, kind, state, object_key, started_at) VALUES (9, 1, 'shop/db', 'mysql', 'pre_restore', 'verified', 'k9', '2026-12-01T09:59:00.000Z')`)
	exec(`INSERT INTO restores(service_id, backup_id, state, started_at) VALUES (1, 9, 'failed', '2026-12-01T11:00:00.000Z')`)
	if v := get(""); v.PutBack != "" {
		t.Errorf("a failed restore counts: %q", v.PutBack)
	}
	exec(`INSERT INTO restores(service_id, backup_id, state, started_at) VALUES (1, 9, 'succeeded', '2026-12-01T12:00:00.000Z')`)
	if v := get(""); v.PutBack != "2026-12-01T09:59:00.000Z" {
		t.Errorf("put back %q", v.PutBack)
	}
	// A volume: the new one waits until it is switched to (or removed).
	exec(`INSERT INTO loads(id, service_id, kind, volume, name, bytes, state, created_by, session_id, created_at, finished_at)
		VALUES ('v1', 1, 'volume', 'data', 'f.tar', 1, 'done', '1', 's1', '2026-12-01T10:00:00.000Z', '2026-12-01T10:01:00.000Z')`)
	exec(`INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, created_at, since) VALUES (1, 'data', 'aa', 'ready', 'load', '/data', 'x', 'x')`)
	if v := get("data"); !v.Waiting {
		t.Error("the new volume waits and it is not said")
	}
	exec(`DELETE FROM spare_volumes WHERE service_id = 1`)
	if v := get("data"); v.Waiting {
		t.Error("said to wait after the switch")
	}
}

// A Postgres load that cannot be cleaned up names the database that stays.
func TestALoadGivenUpNamesTheDatabaseThatStays(t *testing.T) {
	g := newLoadRig(t, databases.Postgres)
	x := &loadRun{r: g.run, l: loads.Load{ID: "l1", Stage: stageLoading}, info: databases.Info{Engine: databases.Postgres, Ref: "shop/db", DBName: "app"}}
	o := x.giveUp("The load stopped.", nil, context.DeadlineExceeded)
	if o.state != loads.Failed || !strings.Contains(o.message, "app_sdload") {
		t.Fatal(o.state, o.message)
	}
}

// A restart of ServerDock during the backup before a load, and a second one while the next
// start settles it: the row stays running until the apps can be started.
func TestARestartDuringALoadStartsTheAppsAtTheNextStart(t *testing.T) {
	g := newLoadRig(t, databases.MySQL)
	g.app()
	g.target()
	g.f.inspect = []agentops.LoadInfo{full}
	id := g.upload(mysqlDump)
	q, err := g.call(person(true), "databases.load", map[string]any{"service": "shop/db", "upload": id, "stop": []string{"shop/web"}}, "shop/db")
	if err != nil {
		t.Fatal(err)
	}
	job := q.(QueuedOut).Job
	defer g.powerJobs()()
	stopping, stop := context.WithCancel(context.Background())
	jctx, cancel := context.WithCancel(context.Background())
	defer stop()
	defer cancel()
	g.deps.Stopping = stopping
	// ServerDock stops first, then the scheduler cancels the job.
	g.ops.during = func() { stop(); cancel() }
	g.ops.runErr = context.Canceled
	g.st.W.Exec(`UPDATE jobs SET state = 'running' WHERE id = ?`, job)
	if err := g.runJobCtx(jctx, job); err == nil {
		t.Fatal("the job did not fail")
	}
	if _, err := g.st.W.Exec(`UPDATE jobs SET state = 'failed' WHERE id = ?`, job); err != nil {
		t.Fatal(err)
	}
	check := func(when string, l loads.Load, state string, starts int) {
		t.Helper()
		if l.State != state || g.starts(2) != starts {
			t.Fatalf("%s: %s %q, %d starts", when, l.State, l.Error, g.starts(2))
		}
	}
	l, err := g.store.Get(context.Background(), id)
	if err != nil || l.Stage != stageStopping {
		t.Fatal(err, l.Stage)
	}
	check("after the first stop", l, loads.Running, 0)
	check("stopped again while settling", g.settle(id), loads.Running, 0)
	g.deps.Stopping = context.Background()
	l = g.settle(id)
	check("after the start", l, loads.Failed, 1)
	if !strings.Contains(l.Error, "restarted during the load") || !strings.Contains(l.Error, "Nothing was changed") {
		t.Error(l.Error)
	}
	if slices.Contains(g.f.did(), "prepare") {
		t.Error(g.f.did())
	}
}
