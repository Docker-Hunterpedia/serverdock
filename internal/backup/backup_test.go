package backup

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream/s3test"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

const secretSentinel = "S3-SECRET-sentinel-123456"

type nopProxy struct{}

func (nopProxy) ProxyApply(context.Context, []agentops.Route, bool) (agentops.ApplyResult, error) {
	return agentops.ApplyResult{}, nil
}

type hostFacts struct{}

func (hostFacts) Facts(context.Context) (dockerapi.HostFacts, error) {
	return dockerapi.HostFacts{Version: "29.9.3", MemTotal: 4 << 30, NCPU: 4}, nil
}

// fakeOps is the local agent: it records the args and answers as told.
type fakeOps struct {
	mu        sync.Mutex
	deploy    string
	runs      []agentops.BackupArgs
	verifies  int
	restores  []agentops.BackupArgs
	runErr    error
	verifyErr error
	restErr   error
	stopped   bool // the database's container does not run
	startedAt string
	// onRun, if set, is told each uploaded key (the fake ops upload nothing themselves).
	onRun func(key string)
	// during, if set, runs while a dump runs.
	during func()
	fakeTests
}

func (f *fakeOps) BackupRun(_ context.Context, a agentops.BackupArgs) (agentops.BackupResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs = append(f.runs, a)
	if f.during != nil {
		f.during()
	}
	if f.onRun != nil {
		f.onRun(a.Key)
	}
	if f.runErr != nil {
		return agentops.BackupResult{}, f.runErr
	}
	return agentops.BackupResult{DumpBytes: 100, DumpSHA256: strings.Repeat("ab", 32), RawBytes: 400, StoredBytes: 180}, nil
}

func (f *fakeOps) BackupVerify(_ context.Context, a agentops.BackupArgs) (agentops.BackupResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.verifies++
	if a.DumpBytes != 100 || a.RawBytes != 400 || a.Wrapped != "" || a.Dump.Env != nil {
		return agentops.BackupResult{}, errors.New("verify got the wrong args")
	}
	return agentops.BackupResult{}, f.verifyErr
}

func (f *fakeOps) BackupRestore(_ context.Context, a agentops.BackupArgs) (agentops.BackupResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restores = append(f.restores, a)
	return agentops.BackupResult{}, f.restErr
}

func (f *fakeOps) ContainerList(context.Context) (agentops.ListResult, error) {
	return agentops.ListResult{Containers: []agentops.ListedContainer{{ID: strings.Repeat("c", 64), Labels: agentops.ListedLabels{Service: "1", Deploy: f.deploy}}}}, nil
}

func (f *fakeOps) ContainerInspect(_ context.Context, id string) (agentops.ContainerState, error) {
	return agentops.ContainerState{ID: id, Owned: true, Running: !f.stopped, StartedAt: f.startedAt}, nil
}

type refresher struct{}

// As the real one does, it gives people and tokens their role: a job's actor has none.
func (refresher) RefreshJobActor(_ context.Context, a actions.Actor, _ time.Time) (actions.Actor, error) {
	switch a.Kind() {
	case actions.KindToken:
		return actions.TokenActor(a.ID(), actions.RoleAdmin, a.Scope()), nil
	case actions.KindUser:
		return actions.UserSessionActor(a.ID(), a.SessionID(), actions.RoleAdmin, a.Scope(), a.TwoFactorUntil()).WithHostKind(a.HostKind()), nil
	}
	return a, nil
}

type rig struct {
	t     *testing.T
	st    *store.Store
	reg   *actions.Registry
	ops   *fakeOps
	sched *jobs.Scheduler
	run   *Runner
	deps  *Deps
	now   time.Time
}

var admin = func() actions.Actor {
	return actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
}

func newRig(t *testing.T) *rig {
	t.Helper()
	return newRigIn(t, t.TempDir())
}

// newRigIn is newRig with its database in dir: one that is there is opened as it is.
func newRigIn(t *testing.T, dir string) *rig {
	t.Helper()
	st := storetest.OpenIn(t, dir)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, log)
	box, _ := secretbox.New(bytes.Repeat([]byte{5}, 32))
	// One fixed clock for the rig, the job store and the scheduler (jobs.Store's
	// contract), so the tests do not depend on today's date.
	g := &rig{t: t, st: st, reg: reg, now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	clock := func() time.Time { return g.now }
	sched, err := jobs.NewScheduler(jobs.Config{Store: jobs.NewStore(st, clock), Now: clock, Run: func(context.Context, jobs.Job) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	deploy.RegisterServiceActions(reg, deploy.ServiceDeps{DB: st, Routes: deploy.NewRoutes(st, nopProxy{}, log), Box: box, Jobs: sched, Host: hostFacts{}, Log: log})
	deploy.RegisterEnvActions(reg, deploy.EnvDeps{DB: st, Box: box, Log: log})
	databases.Register(reg, databases.Deps{DB: st, Registry: reg})
	ops := &fakeOps{}
	g.ops, g.sched = ops, sched
	g.deps = &Deps{DB: st, Box: box, Ops: ops, Jobs: sched, Locks: &deploy.ServiceLocks{}, Refresh: refresher{}, Log: log, Now: clock}
	g.run = Register(reg, g.deps)
	g.run.SetInvoker(reg.SystemInvoker())
	g.run.openKeyFn = func(_ context.Context, _ target, key string) ([]byte, error) {
		for _, a := range ops.runs {
			if a.Key == key {
				w, _ := base64.StdEncoding.DecodeString(a.Wrapped)
				return box.Open("backups/"+key, w)
			}
		}
		return nil, errors.New("no such object")
	}
	return g
}

func (g *rig) call(a actions.Actor, name string, in any, confirm ...string) (any, error) {
	g.t.Helper()
	raw, _ := json.Marshal(in)
	opts := actions.Options{}
	if len(confirm) > 0 {
		opts.Confirm = confirm[0]
	}
	res, err := g.reg.Invoke(context.Background(), a, name, raw, opts)
	return res.Out, err
}

// database creates shop/db (postgres) and makes a live deploy whose snapshot names
// its env version, as a real first deploy would.
func (g *rig) database(engine string) {
	g.t.Helper()
	if _, err := g.call(admin(), "databases.create", map[string]any{"project": "shop", "name": "db", "engine": engine}); err != nil {
		g.t.Fatal(err)
	}
	var envID int64
	g.st.R.QueryRow(`SELECT env_version_id FROM services WHERE id = 1`).Scan(&envID)
	snap := deploy.Snapshot{ImageRef: "postgres:17.6-alpine", Health: deploy.SnapHealth{Kind: "running", TimeoutS: 60, Passes: 3}, Strategy: "stop_first", DrainS: 10, StopGraceS: 30,
		EnvVersion: 1, EnvVersionID: envID}
	raw, err := snap.Marshal()
	if err != nil {
		g.t.Fatal(err)
	}
	if _, err := g.st.W.Exec(`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, committed_at) VALUES (7, 1, 1, 'deploy', ?, 'succeeded', 'user', '1', 'x', 'x')`, string(raw)); err != nil {
		g.t.Fatal(err)
	}
	g.st.W.Exec(`UPDATE services SET active_deploy_id = 7 WHERE id = 1`)
	g.ops.deploy = "7"
}

// seedBucket puts an object in the fake bucket for every verified backup row that has
// none (the fake ops upload nothing), so the post-backup HEAD pass finds them.
func (g *rig) seedBucket(b *s3test.Fake) {
	g.t.Helper()
	rows, err := g.st.R.Query(`SELECT object_key FROM backups WHERE state = 'verified'`)
	if err != nil {
		g.t.Fatal(err)
	}
	defer rows.Close()
	b.Lock()
	defer b.Unlock()
	for rows.Next() {
		var k string
		rows.Scan(&k)
		if _, ok := b.Objects[k]; !ok {
			b.Objects[k] = []byte("x")
		}
	}
}

func (g *rig) target() {
	g.t.Helper()
	if _, err := g.call(admin(), "backups.target_set", map[string]any{"endpoint": "https://s3.example.com", "region": "eu-central-1", "bucket": "backups",
		"prefix": "web1/", "access_key": "AKIDEXAMPLE", "secret_key": secretSentinel}); err != nil {
		g.t.Fatal(err)
	}
}

// runJob picks the queued job of the given id and runs it through the runner.
func (g *rig) runJob(id int64) error { return g.runJobCtx(context.Background(), id) }

// runJobCtx is runJob with the job's own context.
func (g *rig) runJobCtx(ctx context.Context, id int64) error {
	g.t.Helper()
	j, err := g.sched.Store().Get(context.Background(), id)
	if err != nil {
		g.t.Fatal(err)
	}
	return g.run.Run(ctx, j)
}

func TestTargetIsSealedAndNeverReturned(t *testing.T) {
	g := newRig(t)
	g.target()
	out, err := g.call(admin(), "backups.target_get", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), secretSentinel) || !out.(TargetOut).HasSecret || out.(TargetOut).Bucket != "backups" {
		t.Fatalf("%s", raw)
	}
	// keep_secret keeps it; tokens cannot set it.
	if _, err := g.call(admin(), "backups.target_set", map[string]any{"endpoint": "https://s3.example.com", "region": "eu-central-1", "bucket": "other",
		"access_key": "AKIDEXAMPLE", "keep_secret": true}); err != nil {
		t.Fatal(err)
	}
	tg, err := g.deps.targetByID(context.Background(), 1)
	if s := tg.Args.S3.Get(); err != nil || s.SecretKey != secretSentinel || s.Bucket != "other" {
		t.Fatalf("%v %v", err, s.Bucket)
	}
	if _, err := g.call(actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin), "backups.target_set", map[string]any{"endpoint": "https://x.example.com", "region": "r", "bucket": "bbb", "access_key": "abc", "secret_key": "12345678"}); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("token: %v", err)
	}
	for _, bad := range []map[string]any{
		{"endpoint": "http://s3.example.com", "region": "r", "bucket": "bbb", "access_key": "abc", "secret_key": "12345678"},
		{"endpoint": "https://s3.example.com/path", "region": "r", "bucket": "bbb", "access_key": "abc", "secret_key": "12345678"},
		{"endpoint": "https://s3.example.com", "region": "r", "bucket": "B", "access_key": "abc", "secret_key": "12345678"},
		{"endpoint": "https://s3.example.com", "region": "r", "bucket": "bbb", "access_key": "abc", "secret_key": "short"},
	} {
		if _, err := g.call(admin(), "backups.target_set", bad); !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("%v: %v", bad, err)
		}
	}
	// B4: loopback and link-local endpoints are refused up front (the dialer would
	// refuse them at the test anyway), with a pointer to the bridge or LAN address.
	for _, ep := range []string{"http://127.0.0.1:9000", "http://localhost:9000", "http://[::1]:9000", "http://169.254.169.254", "http://minio.localhost:9000", "http://0.0.0.0:9000"} {
		_, err := g.call(admin(), "backups.target_set", map[string]any{"endpoint": ep, "region": "us-east-1", "bucket": "bbb", "access_key": "abc", "secret_key": "12345678",
			"allow_http": true, "allow_private": true})
		if !errors.Is(err, actions.ErrInvalidInput) || !strings.Contains(err.Error(), "bridge address") {
			t.Errorf("%s: %v", ep, err)
		}
	}
	if err := (TargetSetIn{Endpoint: "http://172.17.0.1:9000", Region: "us-east-1", Bucket: "bbb", AccessKey: "abc", SecretKey: "12345678", AllowHTTP: true, AllowPrivate: true}).Validate(); err != nil {
		t.Errorf("a bridge address was refused: %v", err)
	}
	// The secret is in no audit row and stored only as ciphertext.
	var args string
	g.st.R.QueryRow(`SELECT group_concat(args_json, '|') FROM audit_log`).Scan(&args)
	var plain int
	g.st.R.QueryRow(`SELECT count(*) FROM backup_targets WHERE instr(secret, ?) > 0`, secretSentinel).Scan(&plain)
	if strings.Contains(args, secretSentinel) || plain != 0 {
		t.Fatal("the secret key leaked")
	}
}

func TestScheduleQueuesOnTheSchedulerAndRequeues(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	g.target()
	out, err := g.call(admin(), "backups.schedule_set", map[string]any{"service": "shop/db", "schedule": "30 3 * * *", "timezone": "UTC", "keep": 3})
	if err != nil {
		t.Fatal(err)
	}
	if out.(ScheduleOut).NextRun != "2026-12-11T03:30:00.000Z" {
		t.Fatalf("%+v", out)
	}
	var id int64
	var kind, actor, runAfter string
	g.st.R.QueryRow(`SELECT id, kind, actor_kind, run_after FROM jobs WHERE state = 'queued'`).Scan(&id, &kind, &actor, &runAfter)
	if kind != jobs.KindBackupScheduled || actor != "system" || runAfter != "2026-12-11T03:30:00.000Z" {
		t.Fatalf("%s %s %s", kind, actor, runAfter)
	}
	// Setting it again moves the one queued run; it never queues a second.
	g.call(admin(), "backups.schedule_set", map[string]any{"service": "shop/db", "schedule": "0 4 * * *"})
	var n int
	g.st.R.QueryRow(`SELECT count(*) FROM jobs WHERE state = 'queued'`).Scan(&n)
	if n != 1 {
		t.Fatalf("%d queued", n)
	}
	// Running it backs up as the system and queues the next run.
	g.st.R.QueryRow(`SELECT id FROM jobs WHERE state = 'queued'`).Scan(&id)
	g.st.W.Exec(`UPDATE jobs SET state = 'running' WHERE id = ?`, id)
	g.now = time.Date(2026, 12, 11, 4, 0, 0, 0, time.UTC)
	if err := g.runJob(id); err != nil {
		t.Fatal(err)
	}
	var state, bkind string
	g.st.R.QueryRow(`SELECT state, kind FROM backups ORDER BY id DESC LIMIT 1`).Scan(&state, &bkind)
	if state != "verified" || bkind != "scheduled" {
		t.Fatalf("%s %s", state, bkind)
	}
	g.st.R.QueryRow(`SELECT run_after FROM jobs WHERE state = 'queued' AND kind = ?`, jobs.KindBackupScheduled).Scan(&runAfter)
	if runAfter != "2026-12-12T04:00:00.000Z" {
		t.Fatalf("next %q", runAfter)
	}
	// Clearing the schedule drops the queued run.
	g.call(admin(), "backups.schedule_set", map[string]any{"service": "shop/db", "schedule": ""})
	g.st.R.QueryRow(`SELECT count(*) FROM jobs WHERE state = 'queued'`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d queued after clearing", n)
	}
	if _, err := g.call(admin(), "backups.schedule_set", map[string]any{"service": "shop/db", "schedule": "0 0 31 2 *"}); !errors.Is(err, actions.ErrInvalidInput) {
		t.Fatalf("never: %v", err)
	}
}

func TestManualBackupRecordsAVerifiedBackup(t *testing.T) {
	g := newRig(t)
	g.database("mysql")
	if _, err := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"}); !errors.Is(err, actions.ErrConflict) {
		t.Fatalf("no target: %v", err)
	}
	g.target()
	out, err := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.runJob(out.(QueuedOut).Job); err != nil {
		t.Fatal(err)
	}
	a := g.ops.runs[0]
	// The dump is argv only; the root password goes in the exec environment.
	if strings.Join(a.Dump.Cmd, " ") != "mysqldump --loose-set-gtid-purged=OFF --loose-init-command=SET SESSION lock_wait_timeout=1800 --single-transaction --routines --triggers --events --no-tablespaces -uroot --databases app" ||
		len(a.Dump.Env) != 1 || !strings.HasPrefix(a.Dump.Env[0], "MYSQL_PWD=") || len(a.Dump.Env[0]) < 20 {
		t.Fatalf("%v %d", a.Dump.Cmd, len(a.Dump.Env))
	}
	if !strings.HasPrefix(a.Key, "web1/serverdock/shop-db/20261210T120000Z-manual-") || a.Target.S3.Get().SecretKey != secretSentinel {
		t.Fatalf("key %s", a.Key)
	}
	// The wrapped key in the header opens with the master key to the data key sent.
	wrapped, _ := base64.StdEncoding.DecodeString(a.Wrapped)
	dk, err := g.deps.Box.Open("backups/"+a.Key, wrapped)
	if err != nil || base64.StdEncoding.EncodeToString(dk) != a.DataKey {
		t.Fatalf("wrapped key: %v", err)
	}
	// The args never print a secret.
	if s := fmt.Sprintf("%v %+v %#v %s", a, a, a, a); strings.Contains(s, secretSentinel) || strings.Contains(s, a.DataKey) || strings.Contains(s, "MYSQL_PWD") {
		t.Fatalf("args print a secret: %s", s)
	}
	lo, _ := g.call(admin(), "backups.list", map[string]any{"service": "shop/db"})
	b := lo.(ListOut).Backups[0]
	if b.State != "verified" || b.Kind != "manual" || b.DumpBytes != 100 || g.ops.verifies != 1 {
		t.Fatalf("%+v", b)
	}
}

func TestFailedOrUnverifiedBackupIsRecordedFailedAndRedacted(t *testing.T) {
	g := newRig(t)
	g.database("redis")
	g.target()
	// An agent error that echoes the secret key is redacted before it is stored.
	g.ops.runErr = &agent.OpError{Code: agent.CodeDocker, Msg: "upload failed for key " + secretSentinel}
	out, _ := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
	if err := g.runJob(out.(QueuedOut).Job); err == nil {
		t.Fatal("no error")
	}
	var state, msg string
	g.st.R.QueryRow(`SELECT state, error FROM backups ORDER BY id DESC LIMIT 1`).Scan(&state, &msg)
	if state != "failed" || strings.Contains(msg, secretSentinel) || !strings.Contains(msg, "upload failed") {
		t.Fatalf("%s %q", state, msg)
	}
	// A backup that does not verify is failed (and its object deleted).
	g.ops.runErr = nil
	g.ops.verifyErr = &agent.OpError{Code: agent.CodeInvalid, Msg: "backup: the backup is damaged"}
	out, _ = g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
	g.runJob(out.(QueuedOut).Job)
	g.st.R.QueryRow(`SELECT state, error FROM backups ORDER BY id DESC LIMIT 1`).Scan(&state, &msg)
	if state != "failed" || !strings.Contains(msg, "did not verify") {
		t.Fatalf("%s %q", state, msg)
	}
	// Redis dumps with redis-cli --rdb - and the password in REDISCLI_AUTH.
	if strings.Join(g.ops.runs[0].Dump.Cmd, " ") != "redis-cli --no-auth-warning --rdb -" || !strings.HasPrefix(g.ops.runs[0].Dump.Env[0], "REDISCLI_AUTH=") {
		t.Fatalf("%v", g.ops.runs[0].Dump.Cmd)
	}
}

func TestRestoreNeedsConfirmationAndTakesAPreRestoreBackup(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	g.target()
	out, _ := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
	g.runJob(out.(QueuedOut).Job)
	in := map[string]any{"service": "shop/db", "backup": 1}
	// Destructive: the exact service as Confirm and fresh two-factor; tokens never.
	if _, err := g.call(admin(), "backups.restore", in); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("no confirm: %v", err)
	}
	if _, err := g.call(actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Minute)), "backups.restore", in, "shop/db"); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("stale 2FA: %v", err)
	}
	if _, err := g.call(actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin), "backups.restore", in, "shop/db"); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("token: %v", err)
	}
	if _, err := g.call(admin(), "backups.restore", map[string]any{"service": "shop/db", "backup": 99}, "shop/db"); !errors.Is(err, actions.ErrNotFound) {
		t.Fatalf("missing backup: %v", err)
	}
	q, err := g.call(admin(), "backups.restore", in, "shop/db")
	if err != nil {
		t.Fatal(err)
	}
	if err := g.runJob(q.(QueuedOut).Job); err != nil {
		t.Fatal(err)
	}
	lo, _ := g.call(admin(), "backups.list", map[string]any{"service": "shop/db"})
	l := lo.(ListOut)
	if len(l.Restores) != 1 || l.Restores[0].State != "succeeded" || l.Restores[0].PreBackup != 2 || l.Backups[0].Kind != "pre_restore" || l.Backups[0].State != "verified" {
		t.Fatalf("%+v", l)
	}
	r := g.ops.restores[0]
	if !slices.Contains(r.Dump.Env, "PGOPTIONS=-c statement_timeout=0") {
		t.Error("a time limit of the role can cut the restore's first statement")
	}
	if strings.Join(r.Dump.Cmd, " ") != "pg_restore --clean --if-exists --no-owner --single-transaction --exit-on-error -U app -d app" || r.RawBytes != 400 || len(r.DataKey) == 0 {
		t.Fatalf("%v", r.Dump.Cmd)
	}
}

func TestFailedPreRestoreBackupRestoresNothing(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	g.target()
	out, _ := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
	g.runJob(out.(QueuedOut).Job)
	g.ops.runErr = errors.New("disk full")
	q, _ := g.call(admin(), "backups.restore", map[string]any{"service": "shop/db", "backup": 1}, "shop/db")
	if err := g.runJob(q.(QueuedOut).Job); err == nil || !strings.Contains(err.Error(), "nothing was restored") {
		t.Fatalf("%v", err)
	}
	if len(g.ops.restores) != 0 {
		t.Fatal("restored without a pre-restore backup")
	}
}

func TestFailedRestoreFlagsTheService(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	g.target()
	out, _ := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
	g.runJob(out.(QueuedOut).Job)
	g.ops.restErr = &agent.OpError{Code: agent.CodeDocker, Msg: "the restore command failed"}
	q, _ := g.call(admin(), "backups.restore", map[string]any{"service": "shop/db", "backup": 1}, "shop/db")
	g.runJob(q.(QueuedOut).Job)
	lo, _ := g.call(admin(), "backups.list", map[string]any{"service": "shop/db"})
	if l := lo.(ListOut); l.Attention != deploy.AttentionRestoreInterrupted || !strings.Contains(l.Restores[0].Error, "partly restored") {
		t.Fatalf("%+v", l)
	}
}

// A copy that does not pass its check is never loaded: the database is not touched and the
// service is not flagged.
func TestACopyThatDoesNotCheckOutIsNotLoaded(t *testing.T) {
	g := newRig(t)
	g.database("mysql")
	g.target()
	out, _ := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
	g.runJob(out.(QueuedOut).Job)
	g.ops.verifyErr = &agent.OpError{Code: agent.CodeInvalid, Msg: "backup: the backup is damaged or was changed"}
	q, _ := g.call(admin(), "backups.restore", map[string]any{"service": "shop/db", "backup": 1}, "shop/db")
	if err := g.runJob(q.(QueuedOut).Job); err == nil || !strings.HasPrefix(err.Error(), "nothing was restored") {
		t.Fatalf("%v", err)
	}
	lo, _ := g.call(admin(), "backups.list", map[string]any{"service": "shop/db"})
	l := lo.(ListOut)
	// The check comes first: no backup of the database was taken for a copy that is not loaded.
	if len(g.ops.runs) != 1 {
		t.Fatalf("%d backups", len(g.ops.runs))
	}
	if len(g.ops.restores) != 0 || l.Attention != "" || l.Restores[0].State != "failed" || !strings.Contains(l.Restores[0].Error, "damaged") {
		t.Fatalf("%d restores, %+v", len(g.ops.restores), l)
	}
}

// The boot pass: a restore cut off by a restart is failed. It flags its service when the load
// may have begun, which it cannot have before the pre-restore backup is recorded.
func TestInterruptedRestoreIsFlaggedAtBoot(t *testing.T) {
	for name, c := range map[string]struct {
		pre             any
		attention, says string
	}{
		"while loading":    {pre: 1, attention: deploy.AttentionRestoreInterrupted, says: "may be half-restored"},
		"during the check": {pre: nil, says: "nothing was restored"},
	} {
		t.Run(name, func(t *testing.T) { interruptedRestore(t, c.pre, c.attention, c.says) })
	}
}

func interruptedRestore(t *testing.T, pre any, attention, says string) {
	g := newRig(t)
	g.database("postgres")
	g.target()
	out, _ := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
	g.runJob(out.(QueuedOut).Job)
	q, _ := g.call(admin(), "backups.restore", map[string]any{"service": "shop/db", "backup": 1}, "shop/db")
	job := q.(QueuedOut).Job
	g.st.W.Exec(`UPDATE jobs SET state = 'running', boot_id = 'old' WHERE id = ?`, job)
	g.st.W.Exec(`INSERT INTO restores(service_id, backup_id, state, job_id, started_at, pre_backup_id) VALUES (1, 1, 'running', ?, 'x', ?)`, job, pre)
	g.st.W.Exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, job_id, started_at) VALUES (1, 'shop/db', 'postgres', 'pre_restore', 'running', 'k-pre', ?, 'x')`, job)
	n, err := deploy.ResolveInterrupted(context.Background(), g.st, "new", time.Now(), nil)
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	var att, rstate, bstate, jerr, why string
	g.st.R.QueryRow(`SELECT COALESCE(needs_attention, '') FROM services WHERE id = 1`).Scan(&att)
	g.st.R.QueryRow(`SELECT state, error FROM restores WHERE job_id = ?`, job).Scan(&rstate, &why)
	g.st.R.QueryRow(`SELECT state FROM backups WHERE object_key = 'k-pre'`).Scan(&bstate)
	g.st.R.QueryRow(`SELECT error FROM jobs WHERE id = ?`, job).Scan(&jerr)
	if att != attention || !strings.Contains(why, says) || rstate != "failed" || bstate != "failed" || jerr != "interrupted by restart" {
		t.Fatalf("%q %q %q %q %q", att, why, rstate, bstate, jerr)
	}
}

// A restore has longer than a backup: check, backup, read-back and load.
func TestARestoreJobHasADayToFinish(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	g.target()
	out, _ := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
	g.runJob(out.(QueuedOut).Job)
	q, err := g.call(admin(), "backups.restore", map[string]any{"service": "shop/db", "backup": 1}, "shop/db")
	if err != nil {
		t.Fatal(err)
	}
	var s int
	if g.st.R.QueryRow(`SELECT timeout_s FROM jobs WHERE id = ?`, q.(QueuedOut).Job).Scan(&s); s != 86400 {
		t.Fatal(s)
	}
}

// A Redis that a cut restore left stopped takes the backup made before that restore: there is
// only half a file to back up. One that runs, and any other state, is backed up first.
func TestARedisLeftStoppedByACutRestoreCanBeRestored(t *testing.T) {
	g := newRig(t)
	g.database("redis")
	g.target()
	out, _ := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
	g.runJob(out.(QueuedOut).Job)
	restore := func(backup int64) error {
		q, err := g.call(admin(), "backups.restore", map[string]any{"service": "shop/db", "backup": backup}, "shop/db")
		if err != nil {
			t.Fatal(err)
		}
		return g.runJob(q.(QueuedOut).Job)
	}
	g.ops.restErr = &agent.OpError{Code: agent.CodeDocker, Msg: "the download broke off"}
	if err := restore(1); err == nil {
		t.Fatal("no error")
	}
	// Flagged and running: it may hold good data, so it is backed up.
	runs := len(g.ops.runs)
	if err := restore(2); err == nil || len(g.ops.runs) != runs+1 {
		t.Fatal(err, len(g.ops.runs))
	}
	var pre int64
	g.st.R.QueryRow(`SELECT pre_backup_id FROM restores ORDER BY id DESC LIMIT 1`).Scan(&pre)
	g.ops.stopped, g.ops.restErr, runs = true, nil, len(g.ops.runs)
	// Stopped by a person while the restore waited: it is not loaded, and so not started.
	q, err := g.call(admin(), "backups.restore", map[string]any{"service": "shop/db", "backup": pre}, "shop/db")
	if err != nil {
		t.Fatal(err)
	}
	g.st.W.Exec(`UPDATE services SET stopped_at = 'x', stop_job_id = 999999 WHERE id = 1`)
	loads := len(g.ops.restores)
	if err := g.runJob(q.(QueuedOut).Job); err == nil || len(g.ops.restores) != loads {
		t.Fatal("loaded into a stopped database:", err)
	}
	g.st.W.Exec(`UPDATE services SET stopped_at = NULL, stop_job_id = NULL WHERE id = 1`)
	if err := restore(pre); err != nil {
		t.Fatal(err)
	}
	var recorded int64
	g.st.R.QueryRow(`SELECT pre_backup_id FROM restores ORDER BY id DESC LIMIT 1`).Scan(&recorded)
	if len(g.ops.runs) != runs || recorded != pre {
		t.Fatal(len(g.ops.runs), runs, recorded, pre)
	}
}

// A load that failed before the Redis was stopped flags nothing, so a later restore of one
// that does not run takes no short way over its good file.
func TestARedisThatWasNeverStoppedIsNotFlagged(t *testing.T) {
	g := newRig(t)
	g.database("redis")
	g.target()
	out, _ := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
	g.runJob(out.(QueuedOut).Job)
	restore := func() error {
		q, err := g.call(admin(), "backups.restore", map[string]any{"service": "shop/db", "backup": 1}, "shop/db")
		if err != nil {
			t.Fatal(err)
		}
		return g.runJob(q.(QueuedOut).Job)
	}
	flag := func() (s string) {
		g.st.R.QueryRow(`SELECT COALESCE(needs_attention, '') FROM services WHERE id = 1`).Scan(&s)
		return s
	}
	g.ops.startedAt = "2026-12-10T10:00:00Z"
	g.ops.restErr = &agent.OpError{Code: agent.CodeUnavailable, Msg: "the storage did not answer"}
	if err := restore(); err == nil || !strings.HasPrefix(err.Error(), "nothing was restored") || flag() != "" {
		t.Fatal(err, flag())
	}
	g.ops.stopped, g.ops.restErr = true, nil
	loads, runs := len(g.ops.restores), len(g.ops.runs)
	if err := restore(); err == nil || !strings.HasPrefix(err.Error(), "nothing was restored") || len(g.ops.restores) != loads || len(g.ops.runs) != runs {
		t.Fatal("restored without a backup:", err)
	}
	// Flagged by mistake, as v0.2.1 did when it was killed during its backup, after a restore
	// that had succeeded: the older failed one does not count.
	g.ops.stopped = false
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	g.st.W.Exec(`UPDATE services SET needs_attention = ? WHERE id = 1`, deploy.AttentionRestoreInterrupted)
	g.ops.stopped = true
	loads = len(g.ops.restores)
	if err := restore(); err == nil || len(g.ops.restores) != loads {
		t.Fatal("an old restore was taken for a cut one:", err)
	}
}

// The backup that a flagged database is offered is kept, however old it is.
func TestTheBackupBeforeARestoreStaysWhileFlagged(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	g.bucketTarget()
	run := func() {
		out, err := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
		if err != nil {
			t.Fatal(err)
		}
		if err := g.runJob(out.(QueuedOut).Job); err != nil {
			t.Fatal(err)
		}
	}
	run()
	g.ops.restErr = &agent.OpError{Code: agent.CodeDocker, Msg: "the restore command failed"}
	q, _ := g.call(admin(), "backups.restore", map[string]any{"service": "shop/db", "backup": 1}, "shop/db")
	g.runJob(q.(QueuedOut).Job)
	state := func() (s string) {
		g.st.R.QueryRow(`SELECT state FROM backups WHERE kind = 'pre_restore'`).Scan(&s)
		return s
	}
	g.now = g.now.Add(8 * 24 * time.Hour)
	run()
	if s := state(); s != "verified" {
		t.Fatal("deleted while flagged:", s)
	}
	g.st.W.Exec(`UPDATE services SET needs_attention = NULL`)
	run()
	if s := state(); s != "deleted" {
		t.Fatal("kept after the flag:", s)
	}
}

func TestEnsureSchedulesQueuesMissingRuns(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	g.st.W.Exec(`UPDATE databases SET schedule_cron = '0 2 * * *' WHERE service_id = 1`)
	if err := g.deps.EnsureSchedules(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := g.deps.EnsureSchedules(context.Background()); err != nil { // idempotent
		t.Fatal(err)
	}
	var n int
	var at string
	g.st.R.QueryRow(`SELECT count(*), max(run_after) FROM jobs WHERE state = 'queued' AND kind = ?`, jobs.KindBackupScheduled).Scan(&n, &at)
	if n != 1 || at != "2026-12-11T02:00:00.000Z" {
		t.Fatalf("%d %s", n, at)
	}
}

// A scheduled backup the boot pass ended "interrupted by restart" raises its
// backup_failed alert, and the incomplete multipart upload it left is aborted.
func TestSettleInterruptedAlertsAndAbortsTheUpload(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	bucket := s3test.New()
	srv := httptest.NewServer(bucket)
	t.Cleanup(srv.Close)
	// target_set refuses loopback: name the endpoint by a host name and dial the test
	// server whatever it resolves to.
	g.deps.S3Dial = func(bool) stream.DialFunc {
		return func(ctx context.Context, n, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, n, srv.Listener.Addr().String())
		}
	}
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	if _, err := g.call(admin(), "backups.target_set", map[string]any{"endpoint": "http://minio.test:" + port, "region": "us-east-1", "bucket": "bkt",
		"access_key": "AKID", "secret_key": secretSentinel, "path_style": true, "allow_http": true, "allow_private": true}); err != nil {
		t.Fatal(err)
	}
	var alerts []string
	g.deps.OnFinished = func(service int64, scheduled, failed bool, _ int64) {
		alerts = append(alerts, fmt.Sprint(service, scheduled, failed))
	}
	// The cut-off upload: started in the bucket, never completed.
	s3, _ := stream.NewS3(stream.S3Config{Endpoint: srv.URL, Region: "us-east-1", Bucket: "bkt", AccessKey: "AK", SecretKey: "x", PathStyle: true, AllowHTTP: true}, g.deps.S3Dial(true))
	if _, err := s3.NewUpload(context.Background(), "serverdock/shop-db/cut.sdbk"); err != nil {
		t.Fatal(err)
	}
	other, _ := s3.NewUpload(context.Background(), "serverdock/other/keep.sdbk")
	_ = other
	job, _, err := g.sched.EnqueueScheduledBackup(context.Background(), 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	g.st.W.Exec(`UPDATE jobs SET state = 'running', boot_id = 'old' WHERE id = ?`, job)
	g.st.W.Exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, job_id, started_at) VALUES (1, 'shop/db', 'postgres', 'scheduled', 'running', 'serverdock/shop-db/cut.sdbk', ?, 'x')`, job)
	start := time.Now().Add(-time.Second)
	if n, err := deploy.ResolveInterrupted(context.Background(), g.st, "new", time.Now(), nil); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	g.deps.SettleInterrupted(context.Background(), start)
	if len(alerts) != 1 || alerts[0] != "1 true true" {
		t.Fatalf("alerts %v", alerts)
	}
	if bucket.Pending() != 1 {
		t.Fatalf("%d uploads pending, want only the other one", bucket.Pending())
	}
	// Run again: nothing new (the window is the start time; a later start sees none).
	alerts = nil
	g.deps.SettleInterrupted(context.Background(), time.Now().Add(time.Minute))
	if len(alerts) != 0 {
		t.Fatalf("settled twice: %v", alerts)
	}
}

// Plan 0021 D6: a pre_update backup is verified like any, has no job row, makes no
// retention pass, raises no backup_failed alert of its own, and restores like a verified
// backup (taking the usual pre_restore backup first).
func TestPreUpdateBackupAndRetention(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	bucket := s3test.New()
	srv := httptest.NewServer(bucket)
	t.Cleanup(srv.Close)
	g.deps.S3Dial = func(bool) stream.DialFunc {
		return func(ctx context.Context, n, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, n, srv.Listener.Addr().String())
		}
	}
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	if _, err := g.call(admin(), "backups.target_set", map[string]any{"endpoint": "http://minio.test:" + port, "region": "us-east-1", "bucket": "bkt",
		"access_key": "AKID", "secret_key": secretSentinel, "path_style": true, "allow_http": true, "allow_private": true}); err != nil {
		t.Fatal(err)
	}
	alerted := 0
	g.deps.OnFinished = func(int64, bool, bool, int64) { alerted++ }
	id, err := g.run.PreUpdate(context.Background(), 1)
	if err != nil || id < 1 {
		t.Fatalf("PreUpdate: %d %v", id, err)
	}
	if g.ops.verifies != 1 || alerted != 0 {
		t.Fatalf("verifies %d alerts %d", g.ops.verifies, alerted)
	}
	lo, _ := g.call(admin(), "backups.list", map[string]any{"service": "shop/db"})
	if b := lo.(ListOut).Backups[0]; b.Kind != "pre_update" || b.State != "verified" {
		t.Fatalf("%+v", b)
	}
	var job *int64
	if err := g.st.R.QueryRow(`SELECT job_id FROM backups WHERE id = ?`, id).Scan(&job); err != nil || job != nil {
		t.Fatalf("job_id %v (%v)", job, err)
	}

	// Retention: after a scheduled/manual run, pre_update backups older than 7 days go,
	// except the newest one of the database; a young one stays.
	old := func(n int) string { return g.now.Add(-time.Duration(n) * 24 * time.Hour).UTC().Format(timeLayout) }
	for i, d := range []int{30, 20, 10, 2} {
		if _, err := g.st.W.Exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, started_at) VALUES (1, 'shop/db', 'postgres', 'pre_update', 'verified', ?, ?)`, "old"+string(rune('a'+i)), old(d)); err != nil {
			t.Fatal(err)
		}
	}
	g.seedBucket(bucket) // the fake ops upload nothing: the copies must exist for the HEAD pass
	// A manual backup runs the retention pass.
	out, err := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.runJob(out.(QueuedOut).Job); err != nil {
		t.Fatal(err)
	}
	rows, _ := g.st.R.Query(`SELECT object_key, state FROM backups WHERE kind = 'pre_update' ORDER BY id`)
	got := map[string]string{}
	for rows.Next() {
		var k, s string
		rows.Scan(&k, &s)
		got[k] = s
	}
	rows.Close()
	// The newest pre_update backup by id is "oldd" (2 days old, young anyway): it stays; the
	// ones older than 7 days that are not the newest are deleted; the first (taken now) stays.
	deleted := 0
	for k, s := range got {
		if s == "deleted" {
			deleted++
			if k == "oldd" {
				t.Fatal("the newest pre_update backup was deleted")
			}
		}
	}
	if deleted != 3 {
		t.Fatalf("%d pre_update backups deleted, want 3 (the 30, 20 and 10 day old ones): %v", deleted, got)
	}
	if got["oldd"] != "verified" {
		t.Fatalf("young pre_update backup: %v", got)
	}

	// A pre_update backup restores like any verified one and takes the pre_restore first.
	in := map[string]any{"service": "shop/db", "backup": id}
	q, err := g.call(admin(), "backups.restore", in, "shop/db")
	if err != nil {
		t.Fatal(err)
	}
	if err := g.runJob(q.(QueuedOut).Job); err != nil {
		t.Fatal(err)
	}
	lo, _ = g.call(admin(), "backups.list", map[string]any{"service": "shop/db"})
	l := lo.(ListOut)
	if len(l.Restores) != 1 || l.Restores[0].State != "succeeded" || l.Restores[0].Backup != id {
		t.Fatalf("%+v", l.Restores)
	}
	pre := l.Restores[0].PreBackup
	for _, b := range l.Backups {
		if b.ID == pre && b.Kind != "pre_restore" {
			t.Fatalf("the backup taken before the restore is %q", b.Kind)
		}
	}
}

// A failed PreUpdate backup says so, records the failed row and raises no alert.
func TestPreUpdateFailureIsReportedNotAlerted(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	alerted := 0
	g.deps.OnFinished = func(int64, bool, bool, int64) { alerted++ }
	if _, err := g.run.PreUpdate(context.Background(), 1); err == nil { // no target
		t.Fatal("a backup with no target succeeded")
	}
	g.target()
	g.ops.runErr = errors.New("pg_dump broke")
	id, err := g.run.PreUpdate(context.Background(), 1)
	if err == nil || id < 1 || alerted != 0 {
		t.Fatalf("%d %v alerts %d", id, err, alerted)
	}
	var state string
	g.st.R.QueryRow(`SELECT state FROM backups WHERE id = ?`, id).Scan(&state)
	if state != "failed" {
		t.Fatalf("state %s", state)
	}
}

// Plan 0042: pre_upgrade backups do not count in keep. The newest stays while the upgrade's
// old volume is kept; older ones and, after that, the newest go like the other old copies.
func TestPreUpgradeRetention(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	bucket := s3test.New()
	srv := httptest.NewServer(bucket)
	t.Cleanup(srv.Close)
	g.deps.S3Dial = func(bool) stream.DialFunc {
		return func(ctx context.Context, n, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, n, srv.Listener.Addr().String())
		}
	}
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	if _, err := g.call(admin(), "backups.target_set", map[string]any{"endpoint": "http://minio.test:" + port, "region": "us-east-1", "bucket": "bkt",
		"access_key": "AKID", "secret_key": secretSentinel, "path_style": true, "allow_http": true, "allow_private": true}); err != nil {
		t.Fatal(err)
	}
	for i, days := range []int{40, 30} {
		if _, err := g.st.W.Exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, started_at) VALUES (1, 'shop/db', 'postgres', 'pre_upgrade', 'verified', ?, ?)`,
			"up"+string(rune('a'+i)), g.now.Add(-time.Duration(days)*24*time.Hour).UTC().Format(timeLayout)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.st.W.Exec(`INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, created_at, since) VALUES (1, 'data', '', 'kept', 'upgrade', '/var/lib/postgresql/data', 'x', 'x')`); err != nil {
		t.Fatal(err)
	}
	states := func() (s string) {
		g.seedBucket(bucket)
		g.run.prune(context.Background(), 1)
		if err := g.st.R.QueryRow(`SELECT group_concat(state, ',') FROM (SELECT state FROM backups WHERE kind = 'pre_upgrade' ORDER BY id)`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if got := states(); got != "deleted,verified" {
		t.Fatal("with the old volume kept:", got)
	}
	if _, err := g.st.W.Exec(`DELETE FROM spare_volumes`); err != nil {
		t.Fatal(err)
	}
	if got := states(); got != "deleted,deleted" {
		t.Fatal("after it was removed:", got)
	}
}

// A token's backups are kept apart, so they push out nobody else's; calls sent at once queue
// one; and a CI job may back up again as soon as its last backup is done.
func TestATokensBackups(t *testing.T) {
	g := newRig(t)
	g.database("redis")
	srv := httptest.NewServer(s3test.New()) // retention deletes for real
	t.Cleanup(srv.Close)
	g.deps.S3Dial = func(bool) stream.DialFunc {
		return func(ctx context.Context, n, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, n, srv.Listener.Addr().String())
		}
	}
	if _, err := g.call(admin(), "backups.target_set", map[string]any{"endpoint": "http://minio.test:9000", "region": "us-east-1", "bucket": "bkt",
		"access_key": "AKID", "secret_key": "S3-SECRET-sentinel", "path_style": true, "allow_http": true, "allow_private": true}); err != nil {
		t.Fatal(err)
	}
	token := actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin)
	in := map[string]any{"service": "shop/db"}
	run := func(a actions.Actor) {
		t.Helper()
		out, err := g.call(a, "backups.run", in)
		if err != nil {
			t.Fatal(err)
		}
		if err := g.runJob(out.(QueuedOut).Job); err != nil {
			t.Fatal(err)
		}
		if _, err := g.st.W.Exec(`UPDATE jobs SET state = 'succeeded'`); err != nil {
			t.Fatal(err)
		}
		g.now = g.now.Add(11 * time.Minute)
	}
	count := func(where string) (n int) {
		t.Helper()
		if err := g.st.R.QueryRow(`SELECT count(*) FROM backups WHERE state = 'verified' AND ` + where).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := g.st.W.Exec(`UPDATE databases SET keep = 3`); err != nil {
		t.Fatal(err)
	}
	run(admin())
	run(admin())
	if _, err := g.st.W.Exec(`UPDATE backups SET kind = 'scheduled' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	for range 9 { // more than are kept
		run(token)
	}
	if count(`kind IN ('scheduled', 'manual')`) != 2 || count(`kind = 'token'`) != 3 {
		t.Fatal(count(`kind IN ('scheduled', 'manual')`), count(`kind = 'token'`))
	}

	for round := range 20 { // the window between the look and the queuing is short
		if _, err := g.st.W.Exec(`UPDATE jobs SET state = 'succeeded'`); err != nil {
			t.Fatal(err)
		}
		g.now = g.now.Add(11 * time.Minute)
		var wg sync.WaitGroup
		var accepted atomic.Int32
		start := make(chan struct{})
		for range 24 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if _, err := g.call(token, "backups.run", in); err == nil {
					accepted.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		if accepted.Load() != 1 {
			t.Fatal(accepted.Load(), "backups were accepted at once in round", round)
		}
	}
}

// Ten minutes lie between two backups of tokens, a failed one counted.
func TestATokensBackupsAreTenMinutesApart(t *testing.T) {
	g := newRig(t)
	g.database("redis")
	g.target()
	token := actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin)
	in := map[string]any{"service": "shop/db"}
	if _, err := g.call(token, "backups.run", in); err != nil {
		t.Fatal(err)
	}
	if _, err := g.st.W.Exec(`UPDATE jobs SET state = 'failed'`); err != nil {
		t.Fatal(err)
	}
	g.now = g.now.Add(9 * time.Minute)
	if _, err := g.call(token, "backups.run", in); err == nil || !strings.Contains(err.Error(), "once in 10 minutes") {
		t.Fatal(err)
	}
	if _, err := g.call(admin(), "backups.run", in); err != nil {
		t.Fatal("a person is held by a token's gap: ", err)
	}
	g.now = g.now.Add(2 * time.Minute)
	if _, err := g.call(token, "backups.run", in); err != nil {
		t.Fatal(err)
	}
}

// A database open to the outside is held closed while its data is replaced; when it
// cannot be, nothing is restored (plan 0043, D).
func TestARestoreHoldsTheDatabaseClosed(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	g.target()
	out, _ := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
	g.runJob(out.(QueuedOut).Job)
	restore := func() error {
		q, err := g.call(admin(), "backups.restore", map[string]any{"service": "shop/db", "backup": 1}, "shop/db")
		if err != nil {
			t.Fatal(err)
		}
		return g.runJob(q.(QueuedOut).Job)
	}
	var during []string
	g.deps.HoldDatabase = func(context.Context, int64) (func(), error) {
		during = append(during, fmt.Sprint("held after ", len(g.ops.restores)))
		return func() { during = append(during, fmt.Sprint("released after ", len(g.ops.restores))) }, nil
	}
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(during, ", ") != "held after 0, released after 1" {
		t.Fatal(during)
	}
	// Plan 0044: told right before the data is replaced, and when the job has ended.
	during = nil
	g.deps.Replacing = func(context.Context, int64) error {
		during = append(during, fmt.Sprint("replacing after ", len(g.ops.restores)))
		return nil
	}
	g.deps.Restored = func(int64) { during = append(during, fmt.Sprint("ended after ", len(g.ops.restores))) }
	before := len(g.ops.restores)
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("held after %d, replacing after %d, released after %d, ended after %d", before, before, before+1, before+1); strings.Join(during, ", ") != want {
		t.Fatal(during)
	}
	g.deps.Replacing = func(context.Context, int64) error { return errors.New("the mark could not be written") }
	during = nil
	if err := restore(); err == nil || len(g.ops.restores) != before+1 || !strings.Contains(strings.Join(during, ", "), "ended") {
		t.Fatal(err, during)
	}
	g.deps.Replacing, g.deps.Restored = nil, nil
	g.deps.HoldDatabase = func(context.Context, int64) (func(), error) {
		return nil, errors.New("the port could not be closed")
	}
	if err := restore(); err == nil || !strings.Contains(err.Error(), "nothing was restored: the port could not be closed") || len(g.ops.restores) != before+1 {
		t.Fatal(err, len(g.ops.restores))
	}
}
