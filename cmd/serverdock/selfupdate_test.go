package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
)

const (
	suOld = "0.1.0"
	suNew = "0.2.0"
)

var (
	oldBinary = []byte("#!old serverdock binary\n")
	newBinary = []byte("#!new serverdock binary, a little longer\n")
)

// relFixture is a release server with one signed release, the root key directory
// and the key set the running binary trusts.
type relFixture struct {
	srv      *httptest.Server
	rootKeys string
	keys     *release.KeySet
	key      releasetest.Key
	hits     atomic.Int32
}

func newRelFixture(t *testing.T, ver string, bin []byte, edit func(*release.Manifest)) *relFixture {
	t.Helper()
	f := &relFixture{key: releasetest.NewKey(t)}
	ks, err := release.NewKeySet(f.key.PublicPEM, []byte(release.PlaceholderMarker+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	f.keys = ks
	f.rootKeys = t.TempDir()
	if err := os.WriteFile(filepath.Join(f.rootKeys, ks.Keys[0].ID+".pem"), f.key.PublicPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	m := &release.Manifest{Version: ver, Floor: "0.1.0", Files: []release.File{{Name: release.BinaryName("linux", "amd64"), OS: "linux", Arch: "amd64", Size: int64(len(bin)), SHA256: release.SumHex(bin)}}}
	if edit != nil {
		edit(m)
	}
	mb, err := m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	sb := f.key.Sign(t, mb)
	mux := http.NewServeMux()
	serve := func(b []byte) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { f.hits.Add(1); w.Write(b) }
	}
	for _, prefix := range []string{"/latest/download/", "/download/v" + ver + "/"} {
		mux.Handle(prefix+manifestFileName, serve(mb))
		mux.Handle(prefix+sigFileName, serve(sb))
		mux.Handle(prefix+release.BinaryName("linux", "amd64"), serve(bin))
	}
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// suConfig is a server config for the self-update tests (no proxy, no Docker).
func suConfig(t *testing.T, data string, f *relFixture, ok func(context.Context, string) (versionInfo, error)) serverConfig {
	t.Helper()
	cfg := serverConfig{Data: data, ControlSocket: shortSock(t), ReleaseBaseURL: "http://" + f.srv.Listener.Addr().String()}
	cfg.update = updateHooks{HTTP: f.srv.Client(), Keys: func() (*release.KeySet, error) { return f.keys, nil }, RootKeys: f.rootKeys,
		SelfCheck: ok, GOOS: "linux", GOARCH: "amd64", Wait: 300 * time.Millisecond, Poll: 20 * time.Millisecond}
	cfg.tune.HealthDeadline = 2 * time.Second
	return cfg
}

func selfCheckOK(ver string) func(context.Context, string) (versionInfo, error) {
	return func(context.Context, string) (versionInfo, error) {
		return versionInfo{Version: ver, OS: "linux", Arch: "amd64"}, nil
	}
}

// withVersion runs the server code as version v (the package variable).
func withVersion(t *testing.T, v string) {
	t.Helper()
	old := version
	version = v
	t.Cleanup(func() { version = old })
}

// runUntilExit starts runServer and returns its ready addresses (or none) and a channel
// with its result.
func runUntilExit(t *testing.T, cfg serverConfig) (chan serverAddrs, chan error, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan serverAddrs, 1)
	done := make(chan error, 1)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		done <- runServer(ctx, cfg, quietLog(), func(a serverAddrs) { ready <- a })
	}()
	// The server is waited for: its last writes must not meet the removal of the test's folder.
	t.Cleanup(func() {
		cancel()
		select {
		case <-ended:
		case <-time.After(startWait):
			t.Error("server did not stop")
		}
	})
	return ready, done, cancel
}

func waitReady(t *testing.T, ready chan serverAddrs, done chan error) serverAddrs {
	t.Helper()
	select {
	case a := <-ready:
		return a
	case err := <-done:
		t.Fatalf("server exited early: %v", err)
	case <-time.After(startWait):
		t.Fatal("server not ready")
	}
	return serverAddrs{}
}

func waitExit(t *testing.T, done chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(startWait):
		t.Fatal("server did not exit")
	}
	return nil
}

func installedData(t *testing.T) string {
	t.Helper()
	d := newData(t)
	bin := filepath.Join(d, update.BinDir)
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, update.Binary), oldBinary, 0o755); err != nil {
		t.Fatal(err)
	}
	return d
}

func readBin(t *testing.T, data, name string) []byte {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(data, update.BinDir, name))
	return b
}

func jobRow(t *testing.T, data string, id int64) (state, msg string) {
	t.Helper()
	ro, err := store.OpenReadOnly(data, store.ReadOnlyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	var e *string
	if err := ro.DB.QueryRow(`SELECT state, error FROM jobs WHERE id = ?`, id).Scan(&state, &e); err != nil {
		t.Fatal(err)
	}
	if e != nil {
		msg = *e
	}
	return state, msg
}

// queueUpdate queues the update job as system.update would.
func queueUpdate(t *testing.T, a serverAddrs) int64 {
	t.Helper()
	// Without Docker the reconciler never opens the scheduler's gate; the tests open it.
	a.sched.OpenGate()
	id, ins, err := a.sched.EnqueueUpdate(context.Background(), json.RawMessage(`{}`))
	if err != nil || !ins {
		t.Fatal(id, ins, err)
	}
	return id
}

// A good update: the old process verifies, swaps and exits; the candidate's trial
// passes; the job ends succeeded; the snapshot and update.json are cleaned up; the
// new manifest pair is in place.
func TestGoodSelfUpdate(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	data := installedData(t)
	withVersion(t, suOld)
	ready, done, _ := runUntilExit(t, suConfig(t, data, f, selfCheckOK(suNew)))
	a := waitReady(t, ready, done)
	id := queueUpdate(t, a)
	if err := waitExit(t, done); err != nil {
		t.Fatalf("the old process should stop cleanly (exit 0) after the swap: %v", err)
	}
	if !bytes.Equal(readBin(t, data, update.Binary), newBinary) || !bytes.Equal(readBin(t, data, update.Prev), oldBinary) {
		t.Fatal("the binaries were not swapped")
	}
	s, err := update.Read(data)
	if err != nil || s == nil || s.Phase != update.PhaseTrial || s.To != suNew || s.JobID != id {
		t.Fatalf("update.json %+v %v", s, err)
	}
	if _, err := os.Stat(filepath.Join(data, "backups", s.Snapshot)); err != nil {
		t.Fatalf("no rollback snapshot: %v", err)
	}
	if b := readBin(t, data, "serverdock-release-"+suNew+".txt"); len(b) == 0 {
		t.Fatal("the new manifest pair was not written before the swap")
	}
	if st, _ := jobRow(t, data, id); st != jobs.StateRunning {
		t.Fatalf("the job must stay running for the next boot, it is %s", st)
	}

	// The candidate.
	withVersion(t, suNew)
	cfg := suConfig(t, data, f, selfCheckOK(suNew))
	var inTrial atomic.Bool
	cfg.hooks.Trial = func(e string) {
		if e == "trial-ready" {
			inTrial.Store(true)
		}
	}
	ready, done, cancel := runUntilExit(t, cfg)
	a = waitReady(t, ready, done)
	if !inTrial.Load() {
		t.Fatal("the candidate did not run a trial")
	}
	if s, _ := update.Read(data); s != nil {
		t.Fatalf("update.json not archived: %+v", s)
	}
	if st, _ := jobRow(t, data, id); st != jobs.StateSucceeded {
		t.Fatalf("job %s, want succeeded", st)
	}
	if arch, _ := update.FindArchived(data, id); arch == nil || arch.Phase != update.PhaseDone {
		t.Fatalf("archived %+v", arch)
	}
	if _, err := os.Stat(filepath.Join(data, "backups", s.Snapshot)); err == nil {
		t.Fatal("the rollback snapshot was kept after done")
	}
	_ = a
	cancel()
	waitExit(t, done)
}

// A failing trial with a migration: three starts, then the rollback restores the
// binary and the database (the migration's table and the trial's writes are gone),
// the old version starts normally, writes the rollback audit row once, settles the
// job "rolled back", archives update.json and does not roll back again.
func TestFailedTrialWithAMigrationRollsBack(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	data := installedData(t)
	withVersion(t, suOld)
	ready, done, _ := runUntilExit(t, suConfig(t, data, f, selfCheckOK(suNew)))
	a := waitReady(t, ready, done)
	id := queueUpdate(t, a)
	if err := waitExit(t, done); err != nil {
		t.Fatal(err)
	}
	// The candidate: one more migration, and a health check that never passes.
	withVersion(t, suNew)
	extra := store.Migration{Version: store.KnownSchema() + 1, Name: "9999_m7b_trial", SQL: `CREATE TABLE m7b_trial (a INTEGER) STRICT; INSERT INTO m7b_trial VALUES (1);`}
	for attempt := 1; attempt <= 2; attempt++ {
		cfg := suConfig(t, data, f, selfCheckOK(suNew))
		cfg.storeOpts.Migrations = append(store.BuiltinMigrations(), extra)
		cfg.hooks.Health = func(context.Context) error { return errors.New("not healthy") }
		cfg.tune.HealthDeadline = 200 * time.Millisecond
		_, done, _ := runUntilExit(t, cfg)
		err := waitExit(t, done)
		if err == nil || serverExitCode(err) == exitConfig {
			t.Fatalf("attempt %d: %v (exit %d); a failed trial must exit for a retry, never 78", attempt, err, serverExitCode(err))
		}
		if s, _ := update.Read(data); s == nil || s.Attempts != attempt {
			t.Fatalf("attempt %d: %+v", attempt, s)
		}
		// The trial's own start skipped the pre-migrate backup (the snapshot replaces it).
		if bs, _ := filepath.Glob(filepath.Join(data, "backups", "pre-migrate-*.db")); len(bs) != 0 {
			t.Fatalf("pre-migrate backups during the trial: %v", bs)
		}
	}
	cfg := suConfig(t, data, f, selfCheckOK(suNew))
	cfg.storeOpts.Migrations = append(store.BuiltinMigrations(), extra)
	_, done, _ = runUntilExit(t, cfg)
	if err := waitExit(t, done); serverExitCode(err) != exitRollback {
		t.Fatalf("third start: %v (exit %d), want %d", err, serverExitCode(err), exitRollback)
	}
	if !bytes.Equal(readBin(t, data, update.Binary), oldBinary) {
		t.Fatal("the old binary is not back")
	}
	// The old version, twice.
	withVersion(t, suOld)
	for range 2 {
		ready, done, cancel := runUntilExit(t, suConfig(t, data, f, selfCheckOK(suNew)))
		waitReady(t, ready, done)
		cancel()
		if err := waitExit(t, done); err != nil {
			t.Fatal(err)
		}
	}
	if s, _ := update.Read(data); s != nil {
		t.Fatalf("update.json not archived: %+v", s)
	}
	st, msg := jobRow(t, data, id)
	if st != jobs.StateFailed || !strings.Contains(msg, "rolled back") || !strings.Contains(msg, "audit row") {
		t.Fatalf("job %s %q", st, msg)
	}
	ro, err := store.OpenReadOnly(data, store.ReadOnlyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	var n int
	ro.DB.QueryRow(`SELECT count(*) FROM audit_log WHERE action = ? AND phase = 'intent'`, actRecordRollbk).Scan(&n)
	if n != 1 {
		t.Fatalf("%d rollback audit rows, want exactly 1", n)
	}
	if err := ro.DB.QueryRow(`SELECT count(*) FROM m7b_trial`).Scan(&n); err == nil {
		t.Fatal("the trial's migration survived the rollback")
	}
	if b := readBin(t, data, "serverdock-release-"+suNew+".txt"); len(b) != 0 {
		t.Error("the candidate's manifest pair was kept after the rollback")
	}
}

// A candidate whose migration is refused (foreign_key_check) rolls back at once and
// exits 75, never 78: the old binary is back and the old version starts.
func TestRefusedTrialMigrationRollsBack(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	data := installedData(t)
	withVersion(t, suOld)
	ready, done, _ := runUntilExit(t, suConfig(t, data, f, selfCheckOK(suNew)))
	a := waitReady(t, ready, done)
	queueUpdate(t, a)
	if err := waitExit(t, done); err != nil {
		t.Fatal(err)
	}
	withVersion(t, suNew)
	bad := store.Migration{Version: store.KnownSchema() + 1, Name: "9999_bad_fk", SQL: `CREATE TABLE fk_p (id INTEGER PRIMARY KEY) STRICT;
CREATE TABLE fk_c (id INTEGER PRIMARY KEY, pid INTEGER NOT NULL REFERENCES fk_p (id)) STRICT;
INSERT INTO fk_c (id, pid) VALUES (1, 424242);`}
	cfg := suConfig(t, data, f, selfCheckOK(suNew))
	cfg.storeOpts.Migrations = append(store.BuiltinMigrations(), bad)
	_, done, _ = runUntilExit(t, cfg)
	if err := waitExit(t, done); serverExitCode(err) != exitRollback {
		t.Fatalf("refused trial: %v (exit %d), want %d", err, serverExitCode(err), exitRollback)
	}
	if !bytes.Equal(readBin(t, data, update.Binary), oldBinary) {
		t.Fatal("the old binary is not back")
	}
	if s, _ := update.Read(data); s == nil || s.Phase != update.PhaseRolledBack {
		t.Fatalf("update.json %+v", s)
	}
	withVersion(t, suOld)
	ready, done, cancel := runUntilExit(t, suConfig(t, data, f, selfCheckOK(suNew)))
	waitReady(t, ready, done)
	cancel()
	if err := waitExit(t, done); err != nil {
		t.Fatal(err)
	}
}

// A new binary that fails its self-check is never swapped; the job fails with the
// reason, writes are open again and the scheduler runs on.
func TestSelfCheckFailureMeansNoSwap(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	data := installedData(t)
	withVersion(t, suOld)
	// The download and the self-check run before the scheduler is paused (a refusal
	// pauses nothing, and deploys are not held up by a slow download).
	var sched atomic.Pointer[jobs.Scheduler]
	var pausedAtCheck atomic.Bool
	bad := func(context.Context, string) (versionInfo, error) {
		if s := sched.Load(); s != nil && s.Paused() {
			pausedAtCheck.Store(true)
		}
		return versionInfo{}, errors.New("exec format error")
	}
	addrs, stop := startServer(t, suConfig(t, data, f, bad))
	defer stop()
	sched.Store(addrs.sched)
	id := queueUpdate(t, addrs)
	waitFor(t, "the job", func() bool { st, _ := jobRow(t, data, id); return st == jobs.StateFailed })
	_, msg := jobRow(t, data, id)
	if !strings.Contains(msg, "self-check") {
		t.Errorf("message %q", msg)
	}
	if pausedAtCheck.Load() {
		t.Error("the scheduler was paused during the self-check")
	}
	if !bytes.Equal(readBin(t, data, update.Binary), oldBinary) {
		t.Fatal("swapped after a failed self-check")
	}
	if _, err := os.Stat(filepath.Join(data, update.BinDir, update.New)); err == nil {
		t.Error("serverdock.new left behind")
	}
	if s, _ := update.Read(data); s != nil {
		t.Errorf("update.json written: %+v", s)
	}
	// Writes are open again: a mutate action runs.
	if _, err := addrs.reg.Invoke(context.Background(), actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour)), "housekeeping.set_task", json.RawMessage(`{"task":"update_check","on":true}`), actions.Options{}); err != nil {
		t.Fatalf("writes still closed: %v", err)
	}
}

// Writes are closed (refused by the registry) before the snapshot is taken; too little
// free space refuses before the snapshot.
func TestWritesAreClosedBeforeTheSnapshotAndSpaceIsChecked(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	data := installedData(t)
	withVersion(t, suOld)
	cfg := suConfig(t, data, f, selfCheckOK(suNew))
	var refused atomic.Bool
	var reg atomic.Pointer[actions.Registry]
	cfg.update.BeforeSnapshot = func() {
		_, err := reg.Load().Invoke(context.Background(), actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Time{}), "housekeeping.set_task", json.RawMessage(`{"task":"update_check","on":false}`), actions.Options{})
		refused.Store(err != nil && strings.Contains(err.Error(), "updating"))
	}
	// First run: no space for the snapshot.
	cfg.update.FreeSpace = func(p string) (uint64, error) {
		if p == data {
			return 1 << 20, nil
		}
		return 1 << 40, nil
	}
	addrs, stop := startServer(t, cfg)
	reg.Store(addrs.reg)
	id := queueUpdate(t, addrs)
	waitFor(t, "the job", func() bool { st, _ := jobRow(t, data, id); return st == jobs.StateFailed })
	if _, msg := jobRow(t, data, id); !strings.Contains(msg, "free space") {
		t.Fatalf("message %q", msg)
	}
	if snaps, _ := filepath.Glob(filepath.Join(data, "backups", "update-snapshot-*")); len(snaps) != 0 {
		t.Fatalf("a snapshot was taken without space: %v", snaps)
	}
	stop()
	// Second run: room, and the hook sees writes closed.
	cfg.update.FreeSpace = nil
	ready, done, _ := runUntilExit(t, cfg)
	addrs = waitReady(t, ready, done)
	reg.Store(addrs.reg)
	queueUpdate(t, addrs)
	if err := waitExit(t, done); err != nil {
		t.Fatal(err)
	}
	if !refused.Load() {
		t.Fatal("a write was not refused before the snapshot")
	}
}

// The quiesce check is generic: a running job of a test-only kind defers the update
// past the bound; the job ends deferred naming the blocker, and "needs attention"
// says so. An orphaned job of an older boot does not block.
func TestUpdateDefersOnARunningJobButNotOnAnOrphan(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	data := installedData(t)
	withVersion(t, suOld)
	// The self-check passes (it runs before the quiesce); the snapshot's space check,
	// which comes after it, stops the update here.
	cfg := suConfig(t, data, f, selfCheckOK(suNew))
	cfg.update.FreeSpace = func(p string) (uint64, error) {
		if p == data {
			return 1 << 20, nil
		}
		return 1 << 40, nil
	}
	addrs, stop := startServer(t, cfg)
	defer stop()
	ins := func(boot string) int64 {
		res, err := addrs.db.W.Exec(`INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at, boot_id)
			VALUES ('test_only_kind', 'test:1', 'running', 'system', 'system', 'system', 'x', '{}', 'x', 60, 'x', ?)`, boot)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	blocker := ins(addrs.sched.BootID())
	id := queueUpdate(t, addrs)
	waitFor(t, "the job", func() bool { st, _ := jobRow(t, data, id); return st == jobs.StateDeferred })
	if _, msg := jobRow(t, data, id); !strings.Contains(msg, "test_only_kind job") {
		t.Fatalf("message %q", msg)
	}
	res, err := addrs.reg.Invoke(context.Background(), actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Time{}), "system.maintenance", json.RawMessage(`{}`), actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	out := res.Out.(housekeeping.MaintenanceOut)
	found := false
	for _, it := range out.Attention {
		if it.Code == "update_deferred" && strings.Contains(it.Text, "blocked by test_only_kind") {
			found = true
		}
	}
	if !found {
		t.Fatalf("attention %+v", out.Attention)
	}
	// The blocker becomes an orphan of an older boot: it no longer blocks (the update
	// now passes the quiesce and reaches the snapshot's space check, which this test
	// makes fail).
	addrs.db.W.Exec(`UPDATE jobs SET boot_id = 'older' WHERE id = ?`, blocker)
	id2 := queueUpdate(t, addrs)
	waitFor(t, "the job", func() bool { st, _ := jobRow(t, data, id2); return st == jobs.StateFailed })
	if _, msg := jobRow(t, data, id2); !strings.Contains(msg, "rollback snapshot") {
		t.Fatalf("message %q", msg)
	}
}

// An adoption in a working state defers the update; its next deploy must be able to run
// (plan 0044). One that waits for a person does not.
func TestUpdateDefersWhileAnAdoptionIsUnderWay(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	data := installedData(t)
	withVersion(t, suOld)
	cfg := suConfig(t, data, f, selfCheckOK(suNew))
	cfg.update.FreeSpace = func(p string) (uint64, error) {
		if p == data {
			return 1 << 20, nil
		}
		return 1 << 40, nil
	}
	addrs, stop := startServer(t, cfg)
	defer stop()
	if _, err := addrs.db.W.Exec(`INSERT INTO adoptions(project_name, source_name, digest, choices_json, state, created_at) VALUES ('p', 'shop', 'd', '{}', 'returning', 'x')`); err != nil {
		t.Fatal(err)
	}
	id := queueUpdate(t, addrs)
	waitFor(t, "the job", func() bool { st, _ := jobRow(t, data, id); return st == jobs.StateDeferred })
	if _, msg := jobRow(t, data, id); !strings.Contains(msg, "adoption") {
		t.Fatalf("message %q", msg)
	}
	if _, err := addrs.db.W.Exec(`UPDATE adoptions SET state = 'attention'`); err != nil {
		t.Fatal(err)
	}
	// Past the wait: it gets to the snapshot's space check, which this test makes fail.
	id2 := queueUpdate(t, addrs)
	waitFor(t, "the job", func() bool { st, _ := jobRow(t, data, id2); return st == jobs.StateFailed })
}

// Tampered, downgrade, same-version, wrong-arch and unknown-root-key manifests are
// refused before anything is downloaded beyond the manifest.
func TestUpdateVerifyRefusals(t *testing.T) {
	good := newRelFixture(t, suNew, newBinary, nil)
	mk := func(f *relFixture) *updater {
		return &updater{Version: suOld, Floor: "0.1.0", Keys: func() (*release.KeySet, error) { return f.keys, nil }, RootKeys: f.rootKeys, GOOS: "linux", GOARCH: "amd64"}
	}
	man := func(f *relFixture, ver string, arch string) ([]byte, []byte) {
		m := &release.Manifest{Version: ver, Floor: "0.0.1", Files: []release.File{{Name: release.BinaryName("linux", arch), OS: "linux", Arch: arch, Size: 3, SHA256: release.SumHex([]byte("abc"))}}}
		mb, _ := m.Marshal()
		return mb, f.key.Sign(t, mb)
	}
	mb, sb := man(good, suNew, "amd64")
	if _, err := mk(good).verify(mb, sb, ""); err != nil {
		t.Fatalf("good: %v", err)
	}
	tampered := bytes.Replace(mb, []byte("0.2.0"), []byte("0.2.1"), 1)
	if _, err := mk(good).verify(tampered, sb, ""); err == nil {
		t.Error("tampered accepted")
	}
	for _, v := range []string{suOld, "0.0.9"} {
		mb, sb := man(good, v, "amd64")
		if _, err := mk(good).verify(mb, sb, ""); !errors.Is(err, errNotNewer) {
			t.Errorf("%s: %v", v, err)
		}
	}
	mb, sb = man(good, suNew, "arm64")
	if m, err := mk(good).verify(mb, sb, ""); err == nil {
		if _, ok := m.FindBinary("linux", "amd64"); ok {
			t.Error("a wrong-arch manifest offered this arch")
		}
	}
	// Signed by a key the binary trusts but root does not.
	other := newRelFixture(t, suNew, newBinary, nil)
	u := mk(good)
	u.RootKeys = other.rootKeys
	mb, sb = man(good, suNew, "amd64")
	if _, err := u.verify(mb, sb, ""); err == nil || !strings.Contains(err.Error(), "serverdock upgrade") {
		t.Errorf("unknown root key: %v", err)
	}
	// A retired key.
	os.WriteFile(filepath.Join(good.rootKeys, "retired"), []byte(good.keys.Keys[0].ID+"\n"), 0o644)
	if _, err := mk(good).verify(mb, sb, ""); err == nil || !strings.Contains(err.Error(), "retired") {
		t.Errorf("retired: %v", err)
	}
}

// During the trial no job runs and nothing calls Docker: a job queued before the candidate starts stays queued
// until the trial passed.
func TestNoJobRunsDuringTheTrial(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	data := installedData(t)
	withVersion(t, suOld)
	ready, done, _ := runUntilExit(t, suConfig(t, data, f, selfCheckOK(suNew)))
	a := waitReady(t, ready, done)
	queueUpdate(t, a)
	waitExit(t, done)
	// Queue a housekeeping job due now, as the old version could have left one.
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	js := jobs.NewStore(st, nil)
	hk, _, err := js.EnqueueSystem(context.Background(), jobs.KindHousekeeping, time.Now())
	st.Close()
	if err != nil {
		t.Fatal(err)
	}
	withVersion(t, suNew)
	cfg := suConfig(t, data, f, selfCheckOK(suNew))
	var stateInTrial atomic.Value
	var mu sync.Mutex
	var order []string
	cfg.hooks.Trial = func(e string) {
		switch e {
		case "trial-ready":
			s, _ := jobRow(t, data, hk)
			stateInTrial.Store(s)
			fallthrough
		case "scheduler-start", "reconciler-start", "buildkit-sweep":
			mu.Lock()
			order = append(order, e)
			mu.Unlock()
		}
	}
	ready, done, cancel := runUntilExit(t, cfg)
	waitReady(t, ready, done)
	if got, _ := stateInTrial.Load().(string); got != jobs.StateQueued {
		t.Fatalf("the housekeeping job was %q during the trial, want queued", got)
	}
	// The BuildKit sweep (a Docker call) is among them: nothing touches Docker before
	// the trial passed.
	waitFor(t, "the scheduler, the BuildKit sweep and the reconciler", func() bool { mu.Lock(); defer mu.Unlock(); return len(order) == 4 })
	mu.Lock()
	if order[0] != "trial-ready" {
		t.Fatalf("started before the trial passed: %v", order)
	}
	mu.Unlock()
	cancel()
	waitExit(t, done)
}

// During the trial writes are closed (plan 0010 D7, M2): a webhook, POST /mcp and a
// mutate action get 503 while the API stays readable; after the trial writes open.
func TestTrialClosesWrites(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	data := installedData(t)
	withVersion(t, suOld)
	ready, done, _ := runUntilExit(t, suConfig(t, data, f, selfCheckOK(suNew)))
	a := waitReady(t, ready, done)
	queueUpdate(t, a)
	waitExit(t, done)

	withVersion(t, suNew)
	cfg := suConfig(t, data, f, selfCheckOK(suNew))
	var reg atomic.Pointer[actions.Registry]
	cfg.hooks.Registry = func(r *actions.Registry) { reg.Store(r) }
	invoke := func() error {
		_, err := reg.Load().Invoke(context.Background(), actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour)), "housekeeping.set_task", json.RawMessage(`{"task":"update_check","on":false}`), actions.Options{})
		return err
	}
	post := func(path string) int {
		resp, err := cpClient(cfg.ControlSocket).Post("http://127.0.0.1"+path, "application/json", strings.NewReader(`{}`))
		if err != nil {
			return -1
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	var problems []string
	cfg.hooks.Trial = func(e string) {
		if e != "trial-ready" {
			return
		}
		for _, p := range []string{"/api/v1/hooks/abcdefghijklmnop", "/api/v1/hooks/github", "/mcp"} {
			if got := post(p); got != http.StatusServiceUnavailable {
				problems = append(problems, fmt.Sprintf("POST %s: %d, want 503", p, got))
			}
		}
		if err := invoke(); err == nil || !strings.Contains(err.Error(), "updating") {
			problems = append(problems, fmt.Sprintf("action during the trial: %v", err))
		}
		if resp, err := cpGet(cfg.ControlSocket, "/api/v1/setup/status"); err != nil || resp.StatusCode != http.StatusOK {
			problems = append(problems, fmt.Sprintf("GET during the trial: %v %v", resp, err))
		} else {
			resp.Body.Close()
		}
	}
	ready, done, cancel := runUntilExit(t, cfg)
	waitReady(t, ready, done)
	for _, p := range problems {
		t.Error(p)
	}
	if err := invoke(); err != nil && strings.Contains(err.Error(), "updating") {
		t.Errorf("writes still closed after the trial: %v", err)
	}
	cancel()
	waitExit(t, done)
}
