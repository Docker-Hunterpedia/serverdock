package backup

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

// Restore tests (plan 0038 G): a backup is restored into a throwaway container of the
// database's own image, read back, and the container is removed. It never touches the live
// database, takes no lock of its service and runs as a job of its own.

const (
	// RestoreTestLimit is how long one test may take, its clean-up aside.
	RestoreTestLimit = 30 * time.Minute
	// MaxRestoreTestDays is the longest interval of the tests.
	MaxRestoreTestDays = 90
	// restoreTestSlack lets a test start a little early: the backup that starts it ends at
	// another minute each time, and a weekly test must not slip to every second week for it.
	restoreTestSlack = 2 * time.Hour
	// restoreTestMemReserveMB is what a test leaves free beside its own memory limit.
	restoreTestMemReserveMB = 256
	// keepRestoreTests is how many tests of a database stay on record.
	keepRestoreTests = 50
	// restoreTestEndTimeout bounds the removal of a test's container.
	restoreTestEndTimeout = 2 * time.Minute
)

// restoreTestLimit is RestoreTestLimit (a variable so a test can shorten it).
var restoreTestLimit = RestoreTestLimit

const tryLimit = agent.BackupOpTimeout

// RestoreTestOut is one restore test.
type RestoreTestOut struct {
	ID         int64  `json:"id"`
	Backup     int64  `json:"backup,omitempty" doc:"the backup that was tested; absent when its record is gone"`
	State      string `json:"state" doc:"running, passed, failed or not_run (it could not start or was cut off, so it says nothing about the backup)"`
	Detail     string `json:"detail,omitempty" doc:"what was read back, such as 42 tables, or why the test failed. Never what the database printed"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at,omitempty"`
}

// TestRestoreIn is the input of backups.test_restore.
type TestRestoreIn struct {
	Service string `json:"service" doc:"<project>/<service> of a database"`
	Backup  int64  `json:"backup,omitempty" doc:"the id of a verified backup of this database; left out: the newest one"`
}

// Validate implements actions.Validator.
func (in TestRestoreIn) Validate() error {
	if !strings.Contains(in.Service, "/") {
		return errors.New("service must look like <project>/<service>")
	}
	if in.Backup < 0 {
		return errors.New("backup must be a backup id")
	}
	return nil
}

type testOut struct {
	Test  int64  `json:"test"`
	State string `json:"state"`
}

// registerRestoreTests registers the actions of the restore tests.
func registerRestoreTests(r *actions.Registry, d *Deps, run *Runner) {
	actions.Register(r, actions.Def[TestRestoreIn, QueuedOut]{
		Name: "backups.test_restore", Summary: "Queue a restore test of one of a database's verified backups: it is restored into a throwaway container without a network, read back, and the container is removed. The live database is not touched. Poll backups.list.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in TestRestoreIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in TestRestoreIn) (QueuedOut, error) {
			return d.queueTest(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[jobIn, testOut]{
		Name: "jobs.run_restore_test", Summary: "Run a queued restore test (only the job runner can invoke this, as the actor that queued it).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, JobOnly: true, Target: func(in jobIn) string { return fmt.Sprintf("job:%d", in.Job) },
		Execute: func(ctx context.Context, _ actions.Call, in jobIn) (testOut, error) { return run.runTest(ctx, in.Job) },
	})
	actions.Register(r, actions.Def[jobIn, testOut]{
		Name: "backups.run_scheduled_test", Summary: "Run the restore test a scheduled backup queued (only the job scheduler runs this, as the system).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true,
		System:  "a database's restore_test_days runs it unattended after a scheduled backup; it only reads the backup target and works in a throwaway container that it removes",
		Target:  func(in jobIn) string { return fmt.Sprintf("job:%d", in.Job) },
		Execute: func(ctx context.Context, _ actions.Call, in jobIn) (testOut, error) { return run.runTest(ctx, in.Job) },
	})
}

// testPending reports whether a test of the database is queued or running.
func (d *Deps) testPending(ctx context.Context, service int64) (bool, error) {
	js, ok := d.Jobs.(interface{ Store() *jobs.Store })
	if !ok {
		return false, nil
	}
	return js.Store().RestoreTestPending(ctx, service)
}

func (d *Deps) queueTest(ctx context.Context, c actions.Call, in TestRestoreIn) (QueuedOut, error) {
	info, err := d.db(ctx, in.Service)
	if err != nil {
		return QueuedOut{}, err
	}
	if err := d.needTarget(ctx, info.ServiceID); err != nil {
		return QueuedOut{}, err
	}
	id := in.Backup
	if id == 0 {
		err := d.DB.R.QueryRowContext(ctx, `SELECT id FROM backups WHERE service_id = ? AND state = 'verified' AND missing_at IS NULL ORDER BY id DESC LIMIT 1`, info.ServiceID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return QueuedOut{}, actions.Conflict("%s has no verified backup to test: back it up first", in.Service)
		}
		if err != nil {
			return QueuedOut{}, err
		}
	} else {
		var state string
		var svc sql.NullInt64
		err := d.DB.R.QueryRowContext(ctx, `SELECT CASE WHEN missing_at IS NOT NULL THEN 'missing' ELSE state END, service_id FROM backups WHERE id = ?`, id).Scan(&state, &svc)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && svc.Int64 != info.ServiceID) {
			return QueuedOut{}, actions.NotFound("backup %d is not a backup of %s", id, in.Service)
		}
		if err != nil {
			return QueuedOut{}, err
		}
		if state != "verified" {
			return QueuedOut{}, actions.Conflict("backup %d is %s: only a verified backup can be tested", id, state)
		}
	}
	if pending, err := d.testPending(ctx, info.ServiceID); err != nil {
		return QueuedOut{}, err
	} else if pending {
		return QueuedOut{}, actions.Conflict("a restore test of %s is already queued or running", in.Service)
	}
	payload, _ := json.Marshal(jobs.RestoreTestPayload{Service: info.ServiceID, Backup: id})
	job, err := d.Jobs.Enqueue(ctx, jobs.NewJob{Kind: jobs.KindRestoreTest, LockKey: jobs.RestoreTestLockKey, Actor: jobs.ActorOf(c.Actor),
		Payload: payload, TimeoutS: jobs.RestoreTestJobTimeoutS})
	if err != nil {
		return QueuedOut{}, err
	}
	return QueuedOut{Service: in.Service, Job: job, Status: "queued"}, nil
}

// queueDueTest queues a test of the scheduled backup that was just verified, when the
// database's last test, passed or failed, is old enough. The caller is the backup's own job:
// the test is a long job like it, so it starts only once that job has ended and released its
// service's lock.
func (r *Runner) queueDueTest(ctx context.Context, service, backup int64) {
	d := r.d
	info, err := databases.Lookup(ctx, d.DB.R, service)
	if err != nil || info.RestoreTestDays < 1 {
		return
	}
	var last sql.NullString
	if err := d.DB.R.QueryRowContext(ctx, `SELECT max(started_at) FROM restore_tests WHERE service_id = ? AND state <> 'not_run' AND engine_version IS NULL`, service).Scan(&last); err != nil {
		d.Log.Warn("the last restore test could not be read", "service", service, "err", err.Error())
		return
	}
	if t, err := time.Parse(timeLayout, last.String); err == nil && d.Now().Sub(t) < time.Duration(info.RestoreTestDays)*24*time.Hour-restoreTestSlack {
		return
	}
	if _, _, err := d.Jobs.EnqueueScheduledRestoreTest(ctx, jobs.RestoreTestPayload{Service: service, Backup: backup}); err != nil {
		d.Log.Warn("a restore test could not be queued", "service", service, "err", err.Error())
	}
}

// runTest is one restore test: its row, the test itself, and what became of it. The row says
// "running" for as long as the test runs; a test cut off by a stop of ServerDock keeps it,
// and the next start ends it (deploy.ResolveInterrupted).
func (r *Runner) runTest(ctx context.Context, job int64) (testOut, error) {
	d := r.d
	var raw string
	var p jobs.RestoreTestPayload
	if err := d.DB.R.QueryRowContext(ctx, `SELECT payload_json FROM jobs WHERE id = ?`, job).Scan(&raw); err != nil {
		return testOut{}, errors.New("the job cannot be read")
	}
	if err := json.Unmarshal([]byte(raw), &p); err != nil || p.Service < 1 || p.Backup < 1 {
		return testOut{}, errors.New("the job has no backup to test")
	}
	r.testMu.Lock()
	defer r.testMu.Unlock()
	r.settleStale(ctx)
	info, err := databases.Lookup(ctx, d.DB.R, p.Service)
	if err != nil {
		return testOut{}, errors.New("the database no longer exists")
	}
	_, _ = d.DB.W.ExecContext(ctx, `DELETE FROM restore_tests WHERE service_id = ? AND state <> 'running'
		AND id NOT IN (SELECT id FROM restore_tests WHERE service_id = ? ORDER BY id DESC LIMIT ?)`, p.Service, p.Service, keepRestoreTests-1)
	res, err := d.DB.W.ExecContext(ctx, `INSERT INTO restore_tests(service_id, backup_id, state, job_id, started_at, engine_version)
		VALUES (?, (SELECT id FROM backups WHERE id = ?), 'running', ?, ?, NULLIF(?, ''))`, p.Service, p.Backup, job, d.Now().UTC().Format(timeLayout), p.Version)
	if err != nil {
		return testOut{}, err
	}
	id, _ := res.LastInsertId()
	limit, shown := restoreTestLimit, RestoreTestLimit
	if p.Version != "" { // a try of an upgrade must be able to pass for any database that can be upgraded
		limit, shown = tryLimit, tryLimit
	}
	tctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	detail, err := r.testRestore(tctx, id, p, info)
	switch {
	case err == nil:
	case errors.Is(context.Cause(ctx), jobs.ErrShutdown):
		return testOut{Test: id, State: "running"}, context.Cause(ctx)
	case ctx.Err() != nil:
		detail, err = "it was cancelled", notRun{context.Cause(ctx)}
		if cc := (jobs.CancelCause{}); errors.As(err, &cc) && cc.Reason == jobs.ReasonGaveWay {
			detail = cc.Reason
		}
	case tctx.Err() != nil:
		detail = fmt.Sprintf("it took longer than %d minutes", int(shown.Minutes()))
		err = errors.New(detail)
	default:
		detail = err.Error()
	}
	state := "passed"
	if err != nil {
		state = "failed"
	}
	if errors.As(err, &notRun{}) {
		state = TestNotRun
	}
	detail = agent.CleanText(detail, 500)
	if _, werr := d.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE restore_tests SET state = ?, detail = ?, finished_at = ? WHERE id = ?`,
		state, detail, d.Now().UTC().Format(timeLayout), id); werr != nil {
		d.Log.Error("the end of a restore test could not be recorded; the next test or the next start settles it", "test", id, "err", werr.Error())
		if err == nil {
			return testOut{Test: id}, werr
		}
	}
	if d.OnTested != nil && ctx.Err() == nil && p.Version == "" { // a try of an upgrade says nothing about the backups // a cancelled test says nothing about the backup
		d.OnTested(p.Service, state, detail)
	}
	return testOut{Test: id, State: state}, err
}

// TestNotRun is the state of a test that says nothing about the backup: it could not start,
// or was cut off. It does not count for restore_test_days, so the next scheduled backup is
// tested again.
const TestNotRun = "not_run"

// notRun marks the errors that end a test in TestNotRun.
type notRun struct{ error }

func (e notRun) Unwrap() error { return e.error }

// noStorage starts with a whole sentence: an alert shows what stands before the colon.
const noStorage = "the backup storage did not answer: %s"

func notRunf(format string, args ...any) error { return notRun{fmt.Errorf(format, args...)} }

// settleStale ends the rows that say "running" with no test behind them: the process stopped,
// or the end of a test could not be written. The caller holds testMu, so none of them runs.
func (r *Runner) settleStale(ctx context.Context) {
	if _, err := r.d.DB.W.ExecContext(ctx, `UPDATE restore_tests SET state = 'not_run', detail = ?, finished_at = ? WHERE state = 'running'`,
		deploy.RestoreTestInterrupted, r.d.Now().UTC().Format(timeLayout)); err != nil {
		r.d.Log.Warn("the interrupted restore tests could not be settled", "err", err.Error())
	}
}

// testRestore restores one backup into a throwaway container and reads it back. It returns
// what it counted, or an error in ServerDock's own words.
func (r *Runner) testRestore(ctx context.Context, id int64, p jobs.RestoreTestPayload, info databases.Info) (string, error) {
	d := r.d
	if d.Ops == nil {
		return "", notRunf("the local agent is not available")
	}
	// A container an earlier test left behind (a crash) goes first; only one test runs at a time.
	if _, err := d.Ops.RestoreTestEnd(ctx, 0); err != nil {
		return "", notRunf("the container of an earlier test could not be removed")
	}
	var b struct {
		key, sha, state string
		dump, raw       int64
	}
	if err := d.DB.R.QueryRowContext(ctx, `SELECT object_key, COALESCE(dump_sha256, ''), CASE WHEN missing_at IS NOT NULL THEN 'missing' ELSE state END, COALESCE(dump_bytes, 0), COALESCE(raw_bytes, 0) FROM backups WHERE id = ? AND service_id = ?`,
		p.Backup, p.Service).Scan(&b.key, &b.sha, &b.state, &b.dump, &b.raw); err != nil {
		return "", errors.New("the backup no longer exists")
	}
	if b.state != "verified" {
		return "", fmt.Errorf("backup %d is %s: only a verified backup can be tested", p.Backup, b.state)
	}
	var image, imageRef sql.NullString
	var limitMB sql.NullInt64
	if err := d.DB.R.QueryRowContext(ctx, `SELECT d.image_id, json_extract(d.snapshot_json, '$.image_ref'), s.memory_mb
		FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, p.Service).Scan(&image, &imageRef, &limitMB); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", notRunf("the database's image cannot be read")
	}
	if image.String == "" {
		return "", notRunf("the database has no live version: deploy it first")
	}
	if p.Version != "" { // the try of an upgrade runs the new version's image
		id, ref, err := d.tryImage(ctx, info.Engine, p.Version)
		if err != nil {
			return "", err
		}
		image.String, imageRef.String = id, ref
	}
	if info.Engine == databases.MongoDB {
		if err := databases.CheckImage(info.Engine, imageRef.String); err != nil {
			return "", notRunf("%s", err)
		}
		release := kernelRelease()
		if v, _ := databases.ImageVersion(info.Engine, imageRef.String); v != "7.0" && checks.MongoDBKernel(release) == checks.MongoKernelBroken {
			return "", notRunf("%s", checks.MongoDBKernelText(release))
		}
	}
	mem := testMemoryMB(info.Engine, b.raw)
	if info.Engine == databases.ClickHouse {
		// A raised limit is what its data was loaded under.
		mem = max(mem, int(limitMB.Int64)+256)
	}
	if p.Version != "" && limitMB.Int64 > 0 {
		// The upgrade loads under the service's own limit: a try must not have more.
		mem = min(mem, int(limitMB.Int64))
	}
	if d.MemAvailable == nil {
		return "", memUnknown()
	}
	if free, ok := d.MemAvailable(); !ok {
		return "", memUnknown()
	} else if need := uint64(mem) + restoreTestMemReserveMB; free>>20 < need {
		hint := ""
		if p.Version != "" && info.Engine == databases.MySQL {
			hint = ". On a 1 GB server a MySQL try beside the running database usually cannot start: upgrade with skip_try"
		}
		return "", notRunf("not enough free memory: the test needs %d MB (%d MB of them stay free for everything else) and %d MB are free%s", need, restoreTestMemReserveMB, free>>20, hint)
	}
	t, err := d.targetOf(ctx, p.Backup)
	if err != nil {
		return "", notRunf("the backup's target cannot be used: %s", agent.CleanText(err.Error(), 200))
	}
	var rnd [24]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", notRunf("no randomness for the test's password")
	}
	pw := base64.RawURLEncoding.EncodeToString(rnd[:])
	tpl, _ := databases.TemplateFor(info.Engine)
	pp := prepared{info: info, target: t, env: map[string]string{tpl.PassVar: pw, tpl.RootVar: pw}, rd: redact.New(t.secret(), pw)}
	open := r.openKey
	if r.openKeyFn != nil {
		open = r.openKeyFn
	}
	dataKey, err := open(ctx, t, b.key)
	var se *stream.StatusError
	if errors.Is(err, fs.ErrNotExist) || errors.As(err, &se) && se.Status == http.StatusNotFound {
		if r.sinceTarget(ctx, p.Backup) {
			r.markMissing(ctx, p.Backup)
		}
		return "", errors.New(MissingNotice)
	}
	if se != nil && (se.Status == http.StatusUnauthorized || se.Status == http.StatusForbidden) {
		// A real restore would be refused too: that is a finding, not an outage.
		return "", errors.New("the backup storage refused to hand out the backup: " + r.clean(pp, err))
	}
	if err != nil && !errors.Is(err, errWrongKey) && !errors.Is(err, stream.ErrFormat) {
		return "", notRunf(noStorage, r.clean(pp, err))
	}
	if err != nil {
		return "", errors.New(r.clean(pp, err))
	}
	spec, err := dumpSpec(pp, true)
	if err != nil {
		return "", err
	}
	if info.Engine == databases.Postgres {
		spec.Cmd = agentops.PostgresEmptyLoadCmd(info.User, info.DBName)
	}
	db := agentops.RestoreTestDB{Test: id, Engine: info.Engine, User: info.User, DBName: info.DBName, Password: pw}
	defer func() {
		ectx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreTestEndTimeout)
		defer cancel()
		if _, err := d.Ops.RestoreTestEnd(ectx, id); err != nil {
			d.Log.Warn("a restore test's container could not be removed; it is removed before the next test or at the next start", "test", id, "err", r.clean(pp, err))
		}
	}()
	cid, err := d.Ops.RestoreTestStart(ctx, agentops.RestoreTestStartArgs{DB: db, ImageID: image.String, MemoryMB: mem, RawBytes: b.raw})
	if err != nil {
		return "", notRunf("%s", r.clean(pp, err))
	}
	if err := d.Ops.RestoreTestLoad(ctx, agentops.RestoreTestLoadArgs{DB: db, Backup: agentops.BackupArgs{Container: cid, Service: p.Service, Target: t.Args, Key: b.key,
		DataKey: base64.StdEncoding.EncodeToString(dataKey), Dump: spec, DumpBytes: b.dump, DumpSHA256: b.sha, RawBytes: b.raw}}); err != nil {
		// The test met a limit, or the storage did not answer; the backup may be whole.
		if agentops.IsCode(err, agent.CodeUnavailable) {
			return "", notRunf(noStorage, r.clean(pp, err))
		}
		if agentops.IsCode(err, agent.CodeDiskFull) || agentops.IsCode(err, agent.CodeOutOfMemory) {
			return "", notRunf("%s", r.clean(pp, err))
		}
		return "", errors.New(r.clean(pp, err))
	}
	n, err := d.Ops.RestoreTestCheck(ctx, agentops.RestoreTestCheckArgs{DB: db, ID: cid})
	if err != nil {
		return "", errors.New(r.clean(pp, err))
	}
	what := "table"
	switch info.Engine {
	case databases.Redis:
		what = "key"
	case databases.MongoDB:
		what = "collection"
	}
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what), nil
}

func memUnknown() error {
	return notRunf("the server's free memory cannot be read, so nothing was restored")
}

// kernelRelease is this server's, asked when a MongoDB is to be tested.
var kernelRelease = func() string { return databases.ThisHost().Kernel }

// testMemoryMB is the memory limit of a test's container: what the engine needs to start and
// load a dump with its default settings, and for Redis, which keeps everything in memory, the
// data as well.
func testMemoryMB(engine string, raw int64) int {
	switch engine {
	case databases.MySQL:
		return 768
	case databases.Redis:
		return 128 + int(3*raw>>20)
	case databases.MongoDB:
		return 768
	case databases.ClickHouse:
		return databases.MemoryLimitMB(databases.ClickHouse) + 256
	}
	return 256
}

// EngineMemoryMB is what an engine needs to start and load a dump of raw bytes; a preview's
// database gets no less (plan 0045).
func EngineMemoryMB(engine string, raw int64) int { return testMemoryMB(engine, raw) }

// SweepRestoreTests removes what a test left behind when ServerDock stopped in the middle of
// it. It runs once after a start; a test that is already running has swept by itself.
func (r *Runner) SweepRestoreTests(ctx context.Context) {
	if r.d.Ops == nil || !r.testMu.TryLock() {
		return
	}
	defer r.testMu.Unlock()
	r.settleStale(ctx)
	ctx, cancel := context.WithTimeout(ctx, restoreTestEndTimeout)
	defer cancel()
	n, err := r.d.Ops.RestoreTestEnd(ctx, 0)
	if err != nil {
		r.d.Log.Warn("the containers of interrupted restore tests could not be removed; the next test tries again", "err", r.clean(prepared{}, err))
	} else if n > 0 {
		r.d.Log.Info("removed the containers of interrupted restore tests", "containers", n)
	}
}

// settleTests raises the alert of each restore test the boot pass ended.
func (d *Deps) settleTests(ctx context.Context, since time.Time) {
	if d.OnTested == nil {
		return
	}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT service_id FROM restore_tests WHERE state = 'not_run' AND detail = ? AND finished_at >= ?`,
		deploy.RestoreTestInterrupted, since.UTC().Format(timeLayout))
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var service int64
		if rows.Scan(&service) == nil {
			d.OnTested(service, TestNotRun, deploy.RestoreTestInterrupted)
		}
	}
}

// lastTest is the newest restore test of a database, nil when there was none. A try of an
// upgrade is not one: upgrade_check reports it.
func (d *Deps) lastTest(ctx context.Context, service int64) (*RestoreTestOut, error) {
	return d.newestTest(ctx, `engine_version IS NULL`, service)
}

func (d *Deps) newestTest(ctx context.Context, where string, service int64, args ...any) (*RestoreTestOut, error) {
	var t RestoreTestOut
	err := d.DB.R.QueryRowContext(ctx, `SELECT id, COALESCE(backup_id, 0), state, COALESCE(detail, ''), started_at, COALESCE(finished_at, '')
		FROM restore_tests WHERE service_id = ? AND `+where+` ORDER BY id DESC LIMIT 1`, append([]any{service}, args...)...).Scan(&t.ID, &t.Backup, &t.State, &t.Detail, &t.StartedAt, &t.FinishedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &t, err
}
