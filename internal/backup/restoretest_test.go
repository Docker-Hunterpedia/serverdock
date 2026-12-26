package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// fakeTests is the restore test half of fakeOps.
type fakeTests struct {
	starts                              []agentops.RestoreTestStartArgs
	loads                               []agentops.RestoreTestLoadArgs
	ends                                []int64
	startErr, loadErr, checkErr, endErr error
	count                               int64
	onLoad                              func(ctx context.Context) // runs inside a load
}

func (f *fakeOps) RestoreTestStart(_ context.Context, a agentops.RestoreTestStartArgs) (string, error) {
	f.starts = append(f.starts, a)
	return strings.Repeat("d", 64), f.startErr
}

func (f *fakeOps) RestoreTestLoad(ctx context.Context, a agentops.RestoreTestLoadArgs) error {
	f.loads = append(f.loads, a)
	if f.onLoad != nil {
		f.onLoad(ctx)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return f.loadErr
}

func (f *fakeOps) RestoreTestCheck(_ context.Context, a agentops.RestoreTestCheckArgs) (int64, error) {
	if a.ID != strings.Repeat("d", 64) {
		return 0, errors.New("check got the wrong container")
	}
	return f.count, f.checkErr
}

func (f *fakeOps) RestoreTestEnd(_ context.Context, test int64) (int, error) {
	f.ends = append(f.ends, test)
	return 0, f.endErr
}

const testImage = "sha256:" + "ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12"

type tested struct {
	service       int64
	state, reason string
}

// testRig is a database with a target, one verified backup and a live image.
func testRig(t *testing.T, engine string) (*rig, *[]tested) {
	t.Helper()
	g := newRig(t)
	g.database(engine)
	g.target()
	if _, err := g.st.W.Exec(`UPDATE deploys SET image_id = ? WHERE id = 7`, testImage); err != nil {
		t.Fatal(err)
	}
	var heard []tested
	g.deps.OnTested = func(s int64, state, r string) { heard = append(heard, tested{s, state, r}) }
	g.deps.MemAvailable = func() (uint64, bool) { return 4 << 30, true }
	g.manualBackup()
	return g, &heard
}

// test queues a test by hand and runs it.
func (g *rig) test(in map[string]any) error {
	g.t.Helper()
	in["service"] = "shop/db"
	out, err := g.call(admin(), "backups.test_restore", in)
	if err != nil {
		g.t.Fatal(err)
	}
	err = g.runJob(out.(QueuedOut).Job)
	g.st.W.Exec(`UPDATE jobs SET state = 'succeeded', finished_at = 'x' WHERE id = ?`, out.(QueuedOut).Job)
	return err
}

func (g *rig) lastTest() RestoreTestOut {
	g.t.Helper()
	out, err := g.call(admin(), "backups.list", map[string]any{"service": "shop/db"})
	if err != nil {
		g.t.Fatal(err)
	}
	if l := out.(ListOut); l.RestoreTest != nil {
		return *l.RestoreTest
	}
	return RestoreTestOut{}
}

func TestRestoreTestPasses(t *testing.T) {
	for engine, c := range map[string]struct {
		count int64
		want  string
		mem   int
	}{"postgres": {42, "42 tables", 256}, "mysql": {1, "1 table", 768}, "redis": {0, "0 keys", 128}, "mongodb": {2, "2 collections", 768}, "clickhouse": {3, "3 tables", 1280}} {
		t.Run(engine, func(t *testing.T) {
			g, heard := testRig(t, engine)
			if l := g.lastTest(); l.State != "" {
				t.Fatalf("never tested, but %+v", l)
			}
			g.ops.count = c.count
			if err := g.test(map[string]any{}); err != nil {
				t.Fatal(err)
			}
			if l := g.lastTest(); l.State != "passed" || l.Detail != c.want || l.Backup != 1 || l.FinishedAt == "" {
				t.Fatalf("%+v", l)
			}
			if len(*heard) != 1 || (*heard)[0] != (tested{1, "passed", c.want}) {
				t.Fatalf("%+v", *heard)
			}
			s, l := g.ops.starts[0], g.ops.loads[0]
			if s.ImageID != testImage || s.RawBytes != 400 || s.MemoryMB != c.mem || s.DB.Test != 1 || s.DB.Engine != engine {
				t.Fatalf("start: %d MB, %d bytes, %s", s.MemoryMB, s.RawBytes, s.DB)
			}
			if l.Backup.Container != strings.Repeat("d", 64) || l.Backup.DumpSHA256 != strings.Repeat("ab", 32) || l.Backup.Key != g.ops.runs[0].Key {
				t.Fatal("the load is not of this backup into this container")
			}
			// Leftovers go before it, its own container after it.
			if fmt.Sprint(g.ops.ends) != "[0 1]" {
				t.Fatalf("ends %v", g.ops.ends)
			}
			// The live password is nowhere in what the agent was sent.
			live, err := deploy.Live(context.Background(), g.st, g.deps.Box, 1)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal([]any{s, l})
			for name, v := range live.Env {
				if len(v) >= 8 && strings.Contains(string(raw), v) {
					t.Errorf("the live value of %s was sent", name)
				}
			}
			if len(s.DB.Password) != 32 || !strings.Contains(strings.Join(l.Backup.Dump.Env, " "), s.DB.Password) {
				t.Error("the restore does not use the test's own password")
			}
			if engine == "postgres" && !strings.HasPrefix(strings.Join(l.Backup.Dump.Cmd, " "), "pg_restore --no-privileges ") {
				t.Errorf("%v", l.Backup.Dump.Cmd)
			}
			if err := g.test(map[string]any{}); err != nil {
				t.Fatal(err)
			}
			if g.ops.starts[1].DB.Password == s.DB.Password {
				t.Error("two tests share a password")
			}
		})
	}
}

// Every reason a test does not pass: it is recorded, it is heard, and the test's container is
// asked to go whenever one may exist.
func TestRestoreTestFailures(t *testing.T) {
	op := func(msg string) error { return &agent.OpError{Code: agent.CodeDocker, Msg: msg} }
	for name, c := range map[string]struct {
		change func(g *rig)
		want   string
		starts int
		state  string
	}{
		"free memory too small": {func(g *rig) { g.deps.MemAvailable = func() (uint64, bool) { return 512<<20 - 1, true } }, "not enough free memory: the test needs 512 MB (256 MB of them stay free for everything else) and 511 MB are free", 0, "not_run"},
		"free memory unknown":   {func(g *rig) { g.deps.MemAvailable = func() (uint64, bool) { return 0, false } }, "free memory cannot be read", 0, "not_run"},
		"no memory reader":      {func(g *rig) { g.deps.MemAvailable = nil }, "free memory cannot be read", 0, "not_run"},
		"disk too small": {func(g *rig) {
			g.ops.startErr = op("not enough free disk space: the test needs 1024 MB and 3 MB are free")
		}, "not enough free disk space", 1, "not_run"},
		"out of memory while it loads": {func(g *rig) {
			g.ops.loadErr = &agent.OpError{Code: agent.CodeOutOfMemory, Msg: "the test database ran out of memory"}
		}, "ran out of memory", 1, "not_run"},
		"no live version": {func(g *rig) { g.st.W.Exec(`UPDATE deploys SET image_id = NULL`) }, "deploy it first", 0, "not_run"},
		"backup gone":     {func(g *rig) { g.st.W.Exec(`UPDATE backups SET state = 'deleted'`) }, "backup 1 is deleted: only a verified backup can be tested", 0, "failed"},
		"no target": {func(g *rig) {
			g.st.W.Exec(`UPDATE backup_targets SET removed_at = 'x', secret = NULL, is_default = 0, state_archives = 0`)
		}, "was removed", 0, "not_run"},
		"another key": {func(g *rig) {
			g.run.openKeyFn = func(context.Context, target, string) ([]byte, error) { return nil, errWrongKey }
		}, "cannot be opened with this master key", 0, "failed"},
		"storage down before it starts": {func(g *rig) {
			g.run.openKeyFn = func(context.Context, target, string) ([]byte, error) {
				return nil, &stream.StatusError{Op: "get object", Status: 503, Code: "SlowDown"}
			}
		}, "the backup storage did not answer: s3: get object: HTTP 503", 0, "not_run"},
		"storage key that may not read": {func(g *rig) {
			g.run.openKeyFn = func(context.Context, target, string) ([]byte, error) {
				return nil, &stream.StatusError{Op: "get object", Status: 403, Code: "AccessDenied"}
			}
		}, "the backup storage refused to hand out the backup: s3: get object: HTTP 403", 0, "failed"},
		"storage down while it loads": {func(g *rig) {
			g.ops.loadErr = &agent.OpError{Code: agent.CodeUnavailable, Msg: "s3: get object: timed out"}
		}, "the backup storage did not answer: s3: get object: timed out", 1, "not_run"},
		"a leftover that stays": {func(g *rig) { g.ops.endErr = op("busy") }, "earlier test could not be removed", 0, "not_run"},
		"disk full during the load": {func(g *rig) {
			g.ops.loadErr = &agent.OpError{Code: agent.CodeDiskFull, Msg: "not enough free disk space: the restore was stopped when only 900 MB were free"}
		}, "the restore was stopped when only 900 MB were free", 1, "not_run"},
		"a damaged dump":        {func(g *rig) { g.ops.loadErr = op("the restore command failed (exit 1)") }, "the restore command failed (exit 1)", 1, "failed"},
		"not readable":          {func(g *rig) { g.ops.checkErr = op("the restored database could not be read back") }, "could not be read back", 1, "failed"},
		"a secret in the error": {func(g *rig) { g.ops.loadErr = op("denied for " + secretSentinel) }, "denied for", 1, "failed"},
	} {
		t.Run(name, func(t *testing.T) {
			g, heard := testRig(t, "postgres")
			out, err := g.call(admin(), "backups.test_restore", map[string]any{"service": "shop/db"})
			if err != nil {
				t.Fatal(err)
			}
			c.change(g)
			err = g.runJob(out.(QueuedOut).Job)
			l := g.lastTest()
			if err == nil || l.State != c.state || !strings.Contains(l.Detail, c.want) || strings.Contains(l.Detail+err.Error(), secretSentinel) {
				t.Fatalf("%v, %+v", err, l)
			}
			if len(*heard) != 1 || (*heard)[0] != (tested{1, c.state, l.Detail}) {
				t.Fatalf("%+v", *heard)
			}
			if len(g.ops.starts) != c.starts || (c.starts == 1 && g.ops.ends[len(g.ops.ends)-1] != 1) {
				t.Fatalf("%d starts, ends %v", len(g.ops.starts), g.ops.ends)
			}
		})
	}
}

func TestRestoreTestTimesOutAndIsCancelled(t *testing.T) {
	g, heard := testRig(t, "postgres")
	g.ops.onLoad = func(ctx context.Context) { <-ctx.Done() }
	restoreTestLimit = 20 * time.Millisecond
	defer func() { restoreTestLimit = RestoreTestLimit }()
	if err := g.test(map[string]any{}); err == nil {
		t.Fatal("no error")
	}
	if l := g.lastTest(); l.State != "failed" || l.Detail != "it took longer than 30 minutes" || len(*heard) != 1 {
		t.Fatalf("%+v %+v", l, *heard)
	}
	restoreTestLimit = RestoreTestLimit
	ctx, cancel := context.WithCancel(context.Background())
	g.ops.onLoad = func(context.Context) { cancel() }
	out, err := g.call(admin(), "backups.test_restore", map[string]any{"service": "shop/db"})
	if err != nil {
		t.Fatal(err)
	}
	j, _ := g.sched.Store().Get(context.Background(), out.(QueuedOut).Job)
	if err := g.run.Run(ctx, j); err == nil {
		t.Fatal("no error")
	}
	// A test somebody stopped is recorded and raises nothing, and its container goes.
	if l := g.lastTest(); l.State != "not_run" || l.Detail != "it was cancelled" || len(*heard) != 1 || g.ops.ends[len(g.ops.ends)-1] != 2 {
		t.Fatalf("%+v %+v %v", l, *heard, g.ops.ends)
	}
}

// The reserve is on top of the limit of the engine, and exactly both is enough.
func TestRestoreTestMemoryReserve(t *testing.T) {
	g, _ := testRig(t, "mysql")
	free := uint64(1024<<20 - 1)
	g.deps.MemAvailable = func() (uint64, bool) { return free, true }
	if err := g.test(map[string]any{}); err == nil || len(g.ops.starts) != 0 {
		t.Fatalf("768 MB and a reserve of 256 MB fit in 1023 MB: %v", err)
	}
	free++
	if err := g.test(map[string]any{}); err != nil {
		t.Fatal(err)
	}
}

// A stop of ServerDock leaves the row running; the next start ends it, raises the alert and
// removes the container by its label.
func TestInterruptedRestoreTest(t *testing.T) {
	for _, kind := range []string{jobs.KindRestoreTest, jobs.KindRestoreTestScheduled} {
		t.Run(kind, func(t *testing.T) {
			g, heard := testRig(t, "postgres")
			var job int64
			if kind == jobs.KindRestoreTest {
				out, err := g.call(admin(), "backups.test_restore", map[string]any{"service": "shop/db"})
				if err != nil {
					t.Fatal(err)
				}
				job = out.(QueuedOut).Job
			} else {
				job, _, _ = g.sched.EnqueueScheduledRestoreTest(context.Background(), jobs.RestoreTestPayload{Service: 1, Backup: 1})
			}
			ctx, cancel := context.WithCancelCause(context.Background())
			g.ops.onLoad = func(context.Context) { cancel(jobs.ErrShutdown) }
			j, err := g.sched.Store().Get(context.Background(), job)
			if err != nil {
				t.Fatal(err)
			}
			if err := g.run.Run(ctx, j); err == nil {
				t.Fatal("no error")
			}
			if l := g.lastTest(); l.State != "running" || len(*heard) != 0 {
				t.Fatalf("%+v %+v", l, *heard)
			}
			since := time.Now().Add(-time.Minute)
			g.st.W.Exec(`UPDATE jobs SET state = 'running', boot_id = 'old' WHERE id = ?`, job)
			if n, err := deploy.ResolveInterrupted(context.Background(), g.st, "new", time.Now(), nil); err != nil || n != 1 {
				t.Fatalf("%d %v", n, err)
			}
			g.deps.SettleInterrupted(context.Background(), since)
			if l := g.lastTest(); l.State != "not_run" || l.Detail != "ServerDock stopped while it was running" {
				t.Fatalf("%+v", l)
			}
			if len(*heard) != 1 || (*heard)[0].state != TestNotRun {
				t.Fatalf("%+v", *heard)
			}
			n := len(g.ops.ends)
			g.run.SweepRestoreTests(context.Background())
			if len(g.ops.ends) != n+1 || g.ops.ends[n] != 0 {
				t.Fatalf("ends %v", g.ops.ends)
			}
			// The sweep never takes the container of a test that runs.
			g.run.testMu.Lock()
			g.run.SweepRestoreTests(context.Background())
			g.run.testMu.Unlock()
			if len(g.ops.ends) != n+1 {
				t.Fatal("the sweep ran beside a test")
			}
		})
	}
}

func TestQueueRestoreTestRefusals(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	ask := func(in map[string]any) error {
		in["service"] = "shop/db"
		_, err := g.call(admin(), "backups.test_restore", in)
		return err
	}
	if err := ask(map[string]any{}); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "backup target") {
		t.Fatalf("no target: %v", err)
	}
	g.target()
	if err := ask(map[string]any{}); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "back it up first") {
		t.Fatalf("no backup: %v", err)
	}
	g.manualBackup()
	if err := ask(map[string]any{"backup": 99}); !errors.Is(err, actions.ErrNotFound) {
		t.Fatalf("an unknown backup: %v", err)
	}
	g.st.W.Exec(`INSERT INTO backups(service_ref, engine, kind, state, object_key, started_at) VALUES ('shop/other', 'postgres', 'manual', 'verified', 'k2', 'x')`)
	if err := ask(map[string]any{"backup": 2}); !errors.Is(err, actions.ErrNotFound) {
		t.Fatalf("another database's backup: %v", err)
	}
	g.st.W.Exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, started_at, missing_at) VALUES (1, 'shop/db', 'postgres', 'manual', 'deleted', 'k3', 'x', 'x')`)
	if err := ask(map[string]any{"backup": 3}); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("a missing backup: %v", err)
	}
	if err := ask(map[string]any{"backup": -1}); !errors.Is(err, actions.ErrInvalidInput) {
		t.Fatalf("a negative id: %v", err)
	}
	if err := ask(map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if err := ask(map[string]any{"backup": 1}); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "already queued") {
		t.Fatalf("a second test: %v", err)
	}
	// Nobody but the job runner runs one.
	for _, name := range []string{"jobs.run_restore_test", "backups.run_scheduled_test"} {
		if _, err := g.call(admin(), name, map[string]any{"job": 1}); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestScheduleKeepsRestoreTestDays(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	set := func(in map[string]any) (ScheduleOut, error) {
		in["service"], in["schedule"] = "shop/db", "@daily"
		out, err := g.call(admin(), "backups.schedule_set", in)
		o, _ := out.(ScheduleOut)
		return o, err
	}
	for _, c := range []struct {
		in   map[string]any
		want int
	}{{map[string]any{}, 0}, {map[string]any{"restore_test_days": 90}, 90}, {map[string]any{}, 90}, {map[string]any{"keep": 3}, 90}, {map[string]any{"restore_test_days": 0}, 0}, {map[string]any{"restore_test_days": 1}, 1}} {
		o, err := set(c.in)
		if err != nil || o.RestoreTestDays != c.want {
			t.Fatalf("%v: %+v %v", c.in, o, err)
		}
	}
	for _, n := range []int{-1, 91} {
		if _, err := set(map[string]any{"restore_test_days": n}); !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("%d: %v", n, err)
		}
	}
	out, err := g.call(admin(), "backups.list", map[string]any{"service": "shop/db"})
	if err != nil || out.(ListOut).RestoreTestDays != 1 || out.(ListOut).RestoreTest != nil {
		t.Fatalf("%+v %v", out, err)
	}
}

// A scheduled backup queues a test of itself when the last test, passed or failed, is old
// enough; a manual backup, a failed one and a database with the tests off queue none.
func TestScheduledBackupQueuesADueTest(t *testing.T) {
	g, _ := testRig(t, "postgres")
	setDays := func(n int) {
		if _, err := g.call(admin(), "backups.schedule_set", map[string]any{"service": "shop/db", "schedule": "0 4 * * *", "restore_test_days": n}); err != nil {
			t.Fatal(err)
		}
	}
	// scheduled runs a scheduled backup and returns the backup and the test it queued (0: none).
	scheduled := func() (backup, tests int64) {
		t.Helper()
		id, _, err := g.sched.EnqueueScheduledBackup(context.Background(), 1, g.now)
		if err != nil {
			t.Fatal(err)
		}
		g.st.R.QueryRow(`SELECT id FROM jobs WHERE state = 'queued' AND kind = ?`, jobs.KindBackupScheduled).Scan(&id)
		g.st.W.Exec(`UPDATE jobs SET state = 'running' WHERE id = ?`, id)
		_ = g.runJob(id)
		g.st.W.Exec(`UPDATE jobs SET state = 'succeeded', finished_at = 'x' WHERE id = ?`, id)
		g.st.R.QueryRow(`SELECT max(id) FROM backups`).Scan(&backup)
		var tid, tb int64
		g.st.R.QueryRow(`SELECT id, json_extract(payload_json, '$.backup') FROM jobs WHERE state = 'queued' AND kind = ? AND actor_kind = 'system'`, jobs.KindRestoreTestScheduled).Scan(&tid, &tb)
		if tid != 0 {
			if tb != backup {
				t.Fatalf("the test is of backup %d, not of %d", tb, backup)
			}
			if err := g.runJob(tid); err != nil && g.ops.loadErr == nil {
				t.Fatal(err)
			}
			g.st.W.Exec(`UPDATE jobs SET state = 'succeeded', finished_at = 'x' WHERE id = ?`, tid)
		}
		return backup, tid
	}
	setDays(0)
	if _, id := scheduled(); id != 0 {
		t.Fatal("tests are off, and one was queued")
	}
	setDays(7)
	g.manualBackup()
	var n int
	if g.st.R.QueryRow(`SELECT count(*) FROM jobs WHERE lock_key = 'restore_test'`).Scan(&n); n != 0 {
		t.Fatal("a manual backup queued a test")
	}
	g.ops.loadErr = &agent.OpError{Code: agent.CodeDocker, Msg: "the restore command failed (exit 1)"}
	if _, id := scheduled(); id == 0 { // never tested: due; it fails
		t.Fatal("the first scheduled backup queued no test")
	}
	g.ops.loadErr = nil
	start := g.now
	g.now = start.Add(6 * 24 * time.Hour)
	if _, id := scheduled(); id != 0 {
		t.Fatal("the last test is 6 days old, and another was queued")
	}
	g.now = start.Add(7*24*time.Hour - 10*time.Minute) // this backup was a little quicker
	if _, id := scheduled(); id == 0 {
		t.Fatal("a week later no test was queued")
	}
	g.now = g.now.Add(30 * 24 * time.Hour)
	g.ops.runErr = errors.New("no")
	if _, id := scheduled(); id != 0 {
		t.Fatal("a failed backup was tested")
	}
	// Every scheduled run was the system's, in the audit log too.
	if g.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'backups.run_scheduled_test' AND actor_kind = 'system'`).Scan(&n); n == 0 {
		t.Fatal("no audit row of the system")
	}
}

// A test that did not run leaves the interval alone, so the next scheduled backup is tested.
func TestATestThatDidNotRunIsTriedAgain(t *testing.T) {
	g, heard := testRig(t, "postgres")
	g.st.W.Exec(`UPDATE databases SET restore_test_days = 30`)
	g.deps.MemAvailable = func() (uint64, bool) { return 1 << 20, true }
	if err := g.test(map[string]any{}); err == nil || g.lastTest().State != TestNotRun || (*heard)[0].state != TestNotRun {
		t.Fatalf("%+v %+v", g.lastTest(), *heard)
	}
	queued := func() (n int) {
		g.run.queueDueTest(context.Background(), 1, 1)
		g.st.R.QueryRow(`SELECT count(*) FROM jobs WHERE state = 'queued' AND kind = ?`, jobs.KindRestoreTestScheduled).Scan(&n)
		g.st.W.Exec(`UPDATE jobs SET state = 'succeeded', finished_at = 'x' WHERE state = 'queued'`)
		return n
	}
	if queued() != 1 {
		t.Fatal("the next backup is not tested")
	}
	g.deps.MemAvailable = func() (uint64, bool) { return 4 << 30, true }
	if err := g.test(map[string]any{}); err != nil || queued() != 0 {
		t.Fatalf("after a test that ran: %v", err)
	}
}

// A test that made room for a restore or a build says so. A row nothing runs behind (its end
// could not be written) is settled by the next test, whatever became of its job.
func TestRestoreTestGivesWayAndSettlesStaleRows(t *testing.T) {
	g, heard := testRig(t, "postgres")
	g.st.W.Exec(`INSERT INTO restore_tests(id, service_id, backup_id, state, started_at) VALUES (1, 1, 1, 'running', 'x')`)
	ctx, cancel := context.WithCancelCause(context.Background())
	g.ops.onLoad = func(context.Context) { cancel(jobs.CancelCause{Reason: jobs.ReasonGaveWay}) }
	out, err := g.call(admin(), "backups.test_restore", map[string]any{"service": "shop/db"})
	if err != nil {
		t.Fatal(err)
	}
	j, _ := g.sched.Store().Get(context.Background(), out.(QueuedOut).Job)
	if err := g.run.Run(ctx, j); err == nil {
		t.Fatal("no error")
	}
	if l := g.lastTest(); l.ID != 2 || l.State != TestNotRun || l.Detail != jobs.ReasonGaveWay || len(*heard) != 0 {
		t.Fatalf("%+v %+v", l, *heard)
	}
	var state, detail string
	g.st.R.QueryRow(`SELECT state, detail FROM restore_tests WHERE id = 1`).Scan(&state, &detail)
	if state != TestNotRun || detail != deploy.RestoreTestInterrupted {
		t.Fatalf("the stale row is %s: %s", state, detail)
	}
}

// Tests that can never fit this server are refused when they are turned on.
func TestScheduleRefusesTestsThatNeverFit(t *testing.T) {
	g := newRig(t)
	g.database("mysql")
	total := uint64(1024<<20 - 1)
	g.deps.MemTotal = func() (uint64, bool) { return total, true }
	set := func(days int) error {
		_, err := g.call(admin(), "backups.schedule_set", map[string]any{"service": "shop/db", "schedule": "@daily", "restore_test_days": days})
		return err
	}
	if err := set(7); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "needs 1024 MB free") {
		t.Fatalf("%v", err)
	}
	if err := set(0); err != nil {
		t.Fatal(err)
	}
	total++
	if err := set(7); err != nil {
		t.Fatal(err)
	}
	total = 1 // already on: a change of the schedule is not refused
	if err := set(7); err != nil {
		t.Fatal(err)
	}
}

// Old tests of a database are dropped, and retention leaves the copy under test alone.
func TestRestoreTestRecordsAreBounded(t *testing.T) {
	g, _ := testRig(t, "postgres")
	for range keepRestoreTests + 5 {
		g.st.W.Exec(`INSERT INTO restore_tests(service_id, backup_id, state, detail, started_at, finished_at) VALUES (1, 1, 'passed', '1 table', '2026-12-01T00:00:00.000Z', 'x')`)
	}
	if err := g.test(map[string]any{}); err != nil {
		t.Fatal(err)
	}
	var n int
	if g.st.R.QueryRow(`SELECT count(*) FROM restore_tests`).Scan(&n); n != keepRestoreTests {
		t.Fatalf("%d rows", n)
	}
	bucket := g.bucketTarget()
	g.addCopy(bucket, 1, true)
	g.st.W.Exec(`UPDATE databases SET keep = 1`)
	var id int64
	g.st.R.QueryRow(`SELECT max(id) FROM backups`).Scan(&id)
	g.st.W.Exec(`INSERT INTO restore_tests(service_id, backup_id, state, started_at) VALUES (1, ?, 'running', 'x')`, id)
	g.manualBackup()
	var state string
	if g.st.R.QueryRow(`SELECT state FROM backups WHERE id = ?`, id).Scan(&state); state != "verified" {
		t.Fatalf("the copy under test is %s", state)
	}
}

// A copy that is gone from the bucket is said to be gone, and marked.
func TestRestoreTestOfAMissingCopy(t *testing.T) {
	g, _ := testRig(t, "postgres")
	bucket := g.bucketTarget()
	g.addCopy(bucket, 1, false)
	g.run.openKeyFn = nil
	if err := g.test(map[string]any{}); err == nil {
		t.Fatal("no error")
	}
	if l := g.lastTest(); l.Detail != MissingNotice {
		t.Fatalf("%+v", l)
	}
	if s := g.states()["serverdock/shop-db/c001.sdbk"]; !strings.HasPrefix(s, "deleted/2") {
		t.Fatalf("not marked: %s", s)
	}
}
