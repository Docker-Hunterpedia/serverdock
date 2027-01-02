package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
)

// The faults the systems review of plan 0057 showed, and the ways a load ends.

// stepFake fails a step as often as errs says (-1: always).
type stepFake struct {
	*loadFake
	step  string
	times atomic.Int32
}

func (f *stepFake) DatabaseLoad(ctx context.Context, a agentops.LoadArgs) (agentops.LoadInfo, error) {
	out, err := f.loadFake.DatabaseLoad(ctx, a)
	if a.Step == f.step && f.times.Load() != 0 {
		f.times.Add(-1)
		return agentops.LoadInfo{}, &agent.OpError{Code: agent.CodeCancelled, Msg: "stopped"}
	}
	return out, err
}

func (g *loadRig) failing(step string, times int32) *stepFake {
	f := &stepFake{loadFake: g.f, step: step}
	f.times.Store(times)
	g.deps.Ops = f
	g.deps.LoadRetry = time.Millisecond
	return f
}

func (g *loadRig) attentionOf() (a string) {
	g.st.R.QueryRow(`SELECT COALESCE(needs_attention, '') FROM services WHERE id = 1`).Scan(&a)
	return a
}

// An exchange whose answer is an error may have been done: the names are looked at.
func TestAnExchangeThatFailedAfterItsCommitIsDone(t *testing.T) {
	g := newLoadRig(t, databases.Postgres)
	g.target()
	g.f.inspect = []agentops.LoadInfo{full}
	id := g.upload(loadedDump)
	g.failing(agentops.LoadExchange, 1)
	g.f.state = agentops.LoadInfo{Has: true, HasOld: true}
	l, err := g.press(person(true), id, nil)
	if err != nil || l.State != loads.Done || l.Stage != stageLoaded || !slices.Contains(g.f.did(), agentops.LoadDropOld) {
		t.Fatal(err, l.State, l.Stage, l.Error, g.f.did())
	}
}

// A database that is away for a moment does not turn a harmless failure into "incomplete":
// the clean-up is tried again.
func TestAShortPauseDoesNotMakeAPostgresDatabaseIncomplete(t *testing.T) {
	g := newLoadRig(t, databases.Postgres)
	g.target()
	g.f.inspect = []agentops.LoadInfo{full}
	g.f.result.Code = 2
	id := g.upload(loadedDump)
	g.failing(agentops.LoadEnd, 3)
	g.f.state = agentops.LoadInfo{Has: true, HasNew: true}
	l, _ := g.press(person(true), id, nil)
	if l.State != loads.Failed || g.attentionOf() != "" || !strings.Contains(l.Error, "Nothing was changed") {
		t.Fatal(l.State, g.attentionOf(), l.Error)
	}
}

// A clean-up that never works ends after its time, with the reason, and the lock is free.
func TestSettlingGivesUp(t *testing.T) {
	for _, c := range []struct{ engine, stage, state, says string }{
		{databases.Postgres, stageLoading, loads.Failed, "Nothing was changed"},
		{databases.Postgres, stageExchanging, loads.Incomplete, "not known whether the new data is in use"},
		{databases.MySQL, stageLoading, loads.Incomplete, "could not be cleaned up"},
	} {
		g := newLoadRig(t, c.engine)
		id := g.cutAt(c.engine, c.stage, false)
		g.failing(agentops.LoadEnd, -1)
		g.deps.LoadSettleFor = 30 * time.Millisecond
		l := g.settle(id)
		if l.State != c.state || !strings.Contains(l.Error, c.says) {
			t.Errorf("%s at %s: %s %q", c.engine, c.stage, l.State, l.Error)
		}
		if (l.State == loads.Incomplete) != (g.attentionOf() == deploy.AttentionRestoreInterrupted) {
			t.Errorf("%s at %s: mark %q", c.engine, c.stage, g.attentionOf())
		}
	}
}

// What the end cannot be written, the database stays locked, also when the job is cancelled.
func TestTheLockStaysUntilTheEndIsWritten(t *testing.T) {
	g := newLoadRig(t, databases.Postgres)
	id := g.upload(loadedDump)
	stopping, stop := context.WithCancel(context.Background())
	g.deps.Stopping, g.deps.LoadRetry = stopping, time.Millisecond
	g.st.W.Exec(`CREATE TRIGGER no_loaded BEFORE UPDATE OF stage ON loads WHEN NEW.stage = 'loaded' BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	out, err := g.call(person(true), "databases.load", map[string]any{"service": "shop/db", "upload": id}, "shop/db")
	if err != nil {
		t.Fatal(err)
	}
	job := out.(QueuedOut).Job
	g.st.W.Exec(`UPDATE jobs SET state = 'running' WHERE id = ?`, job)
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan error, 1)
	go func() { ran <- g.runJobCtx(ctx, job) }()
	for deadline := time.Now().Add(20 * time.Second); !slices.Contains(g.f.did(), agentops.LoadExchange); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(g.f.did())
		}
	}
	cancel() // the job's cancel, or its time
	select {
	case err := <-ran:
		t.Fatal("the job ended and let the database go:", err)
	case <-time.After(time.Second):
	}
	stop()
	select {
	case <-ran:
	case <-time.After(20 * time.Second):
		t.Fatal("a stop of ServerDock did not end it")
	}
	l, err := g.store.Get(context.Background(), id)
	if err != nil || l.State != loads.Running || slices.Contains(g.f.did(), agentops.LoadDropOld) {
		t.Fatal(err, l.State, g.f.did())
	}
}

// Redis is always started again after a failed load, so that the backup can be put back.
func TestAFailedRedisLoadLeavesARunningRedis(t *testing.T) {
	g := newLoadRig(t, databases.Redis)
	g.target()
	g.f.inspect = []agentops.LoadInfo{{}}
	g.f.inErr = &agent.OpError{Code: agent.CodeDiskFull, Msg: "not enough free disk space"}
	l, _ := g.press(person(true), g.upload("REDIS0011\xfe\x00\x00\x01a\x011\xff\x00\x00\x00\x00\x00\x00\x00\x00"), map[string]any{"no_other_apps": true})
	if l.State != loads.Incomplete || g.f.did()[len(g.f.did())-1] != agentops.LoadDiscard {
		t.Fatal(l.State, l.Error, g.f.did())
	}
}

// MySQL's database is made again if the stop came between its DROP and its CREATE.
func TestSettlingMakesMySQLsDatabaseAgain(t *testing.T) {
	g := newLoadRig(t, databases.MySQL)
	id := g.cutAt(databases.MySQL, stagePreparing, false)
	g.settle(id)
	if !slices.Contains(g.f.did(), agentops.LoadEnsure) {
		t.Fatal(g.f.did())
	}
}

// The backup holds what the apps wrote: they are stopped before it is taken.
func TestAppsAreStoppedBeforeTheBackup(t *testing.T) {
	g := newLoadRig(t, databases.MySQL)
	g.app()
	g.target()
	g.f.inspect = []agentops.LoadInfo{full}
	var up atomic.Bool
	g.ops.during = func() {
		var is bool
		g.st.R.QueryRow(`SELECT stopped_at IS NULL FROM services WHERE id = 2`).Scan(&is)
		up.Store(is)
	}
	defer g.powerJobs()()
	l, err := g.press(person(true), g.upload(mysqlDump), map[string]any{"stop": []string{"shop/web"}})
	if err != nil || l.PreBackup == 0 || up.Load() {
		t.Fatal(err, l.State, l.Error, l.PreBackup, up.Load())
	}
}

// Nothing is deleted by age or number while a database is left incomplete.
func TestTheBackupOfBeforeStaysWhileTheDatabaseIsIncomplete(t *testing.T) {
	g := newLoadRig(t, databases.MySQL)
	bucket := g.bucketTarget()
	id := g.upload(mysqlDump)
	pre, err := g.run.backup(context.Background(), 1, "pre_restore", 0)
	if err != nil {
		t.Fatal(err)
	}
	g.st.W.Exec(`UPDATE backups SET started_at = '2001-01-01T00:00:00.000Z' WHERE id = ?`, pre)
	g.st.W.Exec(`UPDATE loads SET state = 'incomplete', pre_backup_id = ? WHERE id = ?`, pre, id)
	g.run.attention(context.Background(), 1)
	state := func() (s string) {
		g.st.R.QueryRow(`SELECT state FROM backups WHERE id = ?`, pre).Scan(&s)
		return s
	}
	g.run.prune(context.Background(), 1)
	if state() != "verified" {
		t.Fatal("the copy from before the load is", state())
	}
	g.st.W.Exec(`UPDATE services SET needs_attention = NULL WHERE id = 1`)
	g.seedBucket(bucket)
	g.run.prune(context.Background(), 1)
	if state() != "deleted" {
		t.Error("after the mark is gone the copy is", state())
	}
}

// The file goes with its job, however that ended, for both kinds.
func TestTheFileGoesWithAJobThatNeverRan(t *testing.T) {
	for _, end := range []string{
		`UPDATE jobs SET state = 'cancelled' WHERE id = ?`,
		`UPDATE jobs SET state = 'failed' WHERE id = ?`,
		`DELETE FROM jobs WHERE id = ?`,
	} {
		g := newLoadRig(t, databases.Postgres)
		id := g.upload(loadedDump)
		out, err := g.call(person(false), "databases.load", map[string]any{"service": "shop/db", "upload": id}, "shop/db")
		if err != nil {
			t.Fatal(err)
		}
		p, _ := g.store.Path(id)
		if err := g.store.Sweep(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(p); err != nil {
			t.Fatal("the file of a queued job went:", err)
		}
		if _, err := g.st.W.Exec(end, out.(QueuedOut).Job); err != nil {
			t.Fatal(err)
		}
		if err := g.store.Sweep(context.Background()); err != nil {
			t.Fatal(err)
		}
		l, err := g.store.Get(context.Background(), id)
		if _, serr := os.Stat(p); !errors.Is(serr, os.ErrNotExist) || err != nil || l.State != loads.Failed {
			t.Errorf("%s: file %v, row %s", end, serr, l.State)
		}
		g.upload(loadedDump) // and the next upload is taken
	}
}

// Access from outside is turned off before a load, is kept in the load's row, and nothing
// turns it on again, however the load ends.
func TestOutsideAccessStaysOff(t *testing.T) {
	for _, name := range []string{"good", "failed", "cut"} {
		g := newLoadRig(t, databases.Postgres)
		g.target()
		if _, err := g.st.W.Exec(`INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, allow_json, public, created_at, updated_at) VALUES (1, 'tcp', 15432, 5432, 'postgres', '["203.0.113.7/32"]', 0, 1, 1)`); err != nil {
			t.Fatal(err)
		}
		var held, released atomic.Int32
		g.deps.HoldDatabase = func(context.Context, int64) (func(), error) {
			held.Add(1)
			return func() { released.Add(1) }, nil
		}
		open := func() (n int) {
			g.st.R.QueryRow(`SELECT count(*) FROM port_forwards WHERE service_id = 1`).Scan(&n)
			return n
		}
		id := g.upload(loadedDump)
		g.f.state = agentops.LoadInfo{Has: true, HasNew: true}
		var l loads.Load
		switch name {
		case "cut":
			x := &loadRun{r: g.run, l: loads.Load{ID: id, Service: 1}, args: agentops.LoadArgs{Service: 1}}
			if err := x.closeAccess(context.Background()); err != nil {
				t.Fatal(err)
			}
			g.st.W.Exec(`UPDATE loads SET state = 'running', stage = ? WHERE id = ?`, stageLoading, id)
			l = g.settle(id)
		default:
			if name == "failed" {
				g.f.result.Code = 2
			}
			l, _ = g.press(person(true), id, nil)
			if held.Load() != 1 || released.Load() != 1 {
				t.Errorf("%s: held %d, released %d", name, held.Load(), released.Load())
			}
		}
		if open() != 0 || !strings.Contains(string(l.Outside), "15432") || !strings.Contains(string(l.Outside), "203.0.113.7") {
			t.Errorf("%s: %d forwards, kept %s (%s %q)", name, open(), l.Outside, l.State, l.Error)
		}
	}
}

// The unpacked data has to fit on Docker's disk before an app is stopped or a backup taken,
// and the refusal says both numbers and, when the size is not known, that it is not.
func TestALoadThatDoesNotFitIsRefused(t *testing.T) {
	g := newLoadRig(t, databases.MySQL)
	g.target()
	g.deps.DockerFree = func(context.Context) (uint64, error) { return 1 << 20, nil }
	l, _ := g.press(person(true), g.upload(mysqlDump), map[string]any{"no_other_apps": true})
	if l.State != loads.Failed || len(g.kinds()) != 0 || len(g.ops.runs) != 0 {
		t.Fatalf("%s %q, jobs %v, backups %d", l.State, l.Error, g.kinds(), len(g.ops.runs))
	}
	for _, want := range []string{"needs 1025 MB free", "of the unpacked data", "and 1 MB are", "Nothing was changed"} {
		if !strings.Contains(l.Error, want) {
			t.Errorf("%q does not say %q", l.Error, want)
		}
	}
}

func TestNoRoomSaysWhatIsNotKnown(t *testing.T) {
	s := LoadSource{FileBytes: 100 << 20}
	if got := noRoom(s, loadRoom(s), 5<<20); !strings.Contains(got, "needs 1524 MB free (its size when unpacked is not known, so five times the 100 MB of the file") || !strings.Contains(got, "and 5 MB are") {
		t.Error(got)
	}
	s.Unpacked = 200 << 20
	if got := noRoom(s, loadRoom(s), 5<<20); !strings.Contains(got, "needs 1624 MB free (three times the 200 MB of the unpacked data") {
		t.Error(got)
	}
}

// Which apps the load stopped is on the disk before each is stopped: after a power loss they
// must still be named, or nothing starts them again.
func TestTheStoppedAppsAreWrittenDurably(t *testing.T) {
	g := newLoadRig(t, databases.MySQL)
	g.app()
	for _, q := range []string{
		`CREATE TABLE seen(sync INTEGER)`,
		`CREATE TRIGGER seen AFTER UPDATE OF stopped_json ON loads WHEN new.stopped_json IS NOT NULL BEGIN INSERT INTO seen SELECT synchronous FROM pragma_synchronous; END`,
	} {
		if _, err := g.st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	defer g.powerJobs()()
	l, err := g.press(person(true), g.upload(mysqlDump), map[string]any{"stop": []string{"shop/web"}})
	if err != nil || l.State != loads.Done {
		t.Fatal(err, l.State, l.Error)
	}
	var writes, lost int
	if err := g.st.R.QueryRow(`SELECT count(*), count(*) FILTER (WHERE sync < 2) FROM seen`).Scan(&writes, &lost); err != nil {
		t.Fatal(err)
	}
	if writes == 0 || lost != 0 {
		t.Errorf("%d of %d writes of the stopped apps are not durable", lost, writes)
	}
}

// Beside an incomplete database the copies from before the load all stay, and the later
// ones are pruned as usual, so scheduled dumps do not pile up.
func TestRetentionBesideAnIncompleteDatabase(t *testing.T) {
	const ended = "2026-12-05T12:00:00.000Z"
	type row struct{ kind, at string }
	before := []row{{"manual", "2026-11-01"}, {"scheduled", "2026-11-02"}, {"scheduled", "2026-12-04"}, {"pre_restore", "2026-12-05"}, {"pre_update", "2026-11-03"}}
	after := []row{{"scheduled", "2026-12-06"}, {"scheduled", "2026-12-07"}, {"scheduled", "2026-12-08"}, {"pre_update", "2026-11-30"}}
	for _, c := range []struct {
		name          string
		rows          []row
		marked        bool
		wantDeletedAt []string
	}{
		{"incomplete", append(slices.Clone(before), after[:3]...), true, []string{"2026-12-06"}},
		{"no mark", append(slices.Clone(before), after[:3]...), false, []string{"2026-11-01", "2026-11-02", "2026-12-04", "2026-12-06"}},
		{"only copies from before", before, true, nil},
		{"a newer pre-update copy does not push out the old one", []row{before[4], after[3], {"pre_update", "2026-12-06"}}, true, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newLoadRig(t, databases.MySQL)
			bucket := g.bucketTarget()
			if _, err := g.call(admin(), "backups.schedule_set", map[string]any{"service": "shop/db", "schedule": "30 3 * * *", "timezone": "UTC", "keep": 2}); err != nil {
				t.Fatal(err)
			}
			id := g.upload(mysqlDump)
			g.st.W.Exec(`UPDATE loads SET state = 'incomplete', finished_at = ? WHERE id = ?`, ended, id)
			if c.marked {
				g.run.attention(context.Background(), 1)
			}
			for i, r := range c.rows {
				if _, err := g.st.W.Exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, started_at, target_id)
					VALUES (1, 'shop/db', 'mysql', ?, 'verified', ?, ?, (SELECT id FROM backup_targets WHERE is_default = 1))`,
					r.kind, fmt.Sprintf("k%d", i), r.at+"T00:00:00.000Z"); err != nil {
					t.Fatal(err)
				}
			}
			g.seedBucket(bucket)
			g.run.prune(context.Background(), 1)
			var got []string
			rows, err := g.st.R.Query(`SELECT substr(started_at, 1, 10) FROM backups WHERE state = 'deleted' ORDER BY started_at`)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			for rows.Next() {
				var at string
				rows.Scan(&at)
				got = append(got, at)
			}
			if !slices.Equal(got, c.wantDeletedAt) {
				t.Errorf("deleted %v, want %v", got, c.wantDeletedAt)
			}
		})
	}
}
