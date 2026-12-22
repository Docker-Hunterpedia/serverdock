package main

import (
	"context"
	"database/sql"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/sdnotify"
	"github.com/Docker-Hunterpedia/serverdock/internal/sdnotify/sdnotifytest"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// eventLog records the start-up hook events with their times.
type eventLog struct {
	mu sync.Mutex
	ev []struct {
		name string
		at   time.Time
	}
}

func (l *eventLog) add(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ev = append(l.ev, struct {
		name string
		at   time.Time
	}{name, time.Now()})
}

func (l *eventLog) names() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, e := range l.ev {
		out = append(out, e.name)
	}
	return out
}

func (l *eventLog) at(name string) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range l.ev {
		if e.name == name {
			return e.at
		}
	}
	return time.Time{}
}

// running is a server started in the background with a notification socket.
type running struct {
	cancel context.CancelFunc
	done   chan struct{} // closed when runServer has returned
	err    error         // its result, valid once done is closed
	up     chan struct{} // closed when the start has finished: after READY and the end of the heartbeat
}

func (r *running) stop(t *testing.T) error {
	t.Helper()
	r.cancel()
	return r.wait(t, 15*time.Second)
}

func (r *running) wait(t *testing.T, d time.Duration) error {
	t.Helper()
	select {
	case <-r.done:
		return r.err
	case <-time.After(d):
		t.Fatal("the server did not stop")
		return nil
	}
}

func startNotified(t *testing.T, cfg serverConfig, sock *sdnotifytest.Socket) *running {
	t.Helper()
	n, err := sdnotify.New(sock.Path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.notify = n
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{cancel: cancel, done: make(chan struct{}), up: make(chan struct{})}
	go func() {
		r.err = runServer(ctx, cfg, quietLog(), func(serverAddrs) { close(r.up) })
		close(r.done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.done:
		case <-time.After(15 * time.Second):
		}
	})
	return r
}

func baseCfg(t *testing.T) serverConfig {
	t.Helper()
	return serverConfig{Data: newData(t), ControlSocket: shortSock(t)}
}

func TestReadyOnlyAfterResolveMigrationsAndHealth(t *testing.T) {
	for _, proxy := range []bool{false, true} {
		name := "control socket"
		if proxy {
			name = "proxy"
		}
		t.Run(name, func(t *testing.T) {
			sock := sdnotifytest.New(t)
			var ev eventLog
			cfg := baseCfg(t)
			cfg.hooks = startHooks{Event: ev.add}
			if proxy {
				cfg.Proxy, cfg.Listen, cfg.HTTPSListen = true, testbinFree(t), testbinFree(t)
			}
			r := startNotified(t, cfg, sock)
			m, ok := sock.WaitFor("READY=1", 20*time.Second)
			if !ok {
				t.Fatalf("no READY=1; got %q", sock.Texts())
			}
			want := "migrated login-split resolved panel-up db-ping health-ok"
			if got := strings.Join(ev.names(), " "); got != want {
				t.Fatalf("start-up steps %q, want %q", got, want)
			}
			if h := ev.at("health-ok"); m.At.Before(h) {
				t.Fatalf("READY (%v) arrived before the health request succeeded (%v)", m.At, h)
			}
			if err := r.stop(t); err != nil {
				t.Fatal(err)
			}
			// STATUS lines tell the story, and STOPPING=1 comes at shutdown, after READY.
			texts := strings.Join(sock.Texts(), "|")
			for _, want := range []string{"STATUS=starting", "STATUS=checking the panel", "READY=1", "STATUS=ready", "STOPPING=1"} {
				if !strings.Contains(texts, want) {
					t.Errorf("missing %q in %q", want, texts)
				}
			}
			if strings.Index(texts, "STOPPING=1") < strings.Index(texts, "READY=1") {
				t.Errorf("STOPPING before READY: %q", texts)
			}
		})
	}
}

func TestStoppingSentAtShutdown(t *testing.T) {
	sock := sdnotifytest.New(t)
	r := startNotified(t, baseCfg(t), sock)
	if _, ok := sock.WaitFor("READY=1", 20*time.Second); !ok {
		t.Fatal("no READY")
	}
	for _, s := range sock.Texts() {
		if s == "STOPPING=1" {
			t.Fatal("STOPPING sent before the stop")
		}
	}
	if err := r.stop(t); err != nil {
		t.Fatal(err)
	}
	if _, ok := sock.WaitFor("STOPPING=1", 2*time.Second); !ok {
		t.Fatalf("no STOPPING=1: %q", sock.Texts())
	}
}

func TestNoReadyWhenHealthFailsExit1(t *testing.T) {
	sock := sdnotifytest.New(t)
	cfg := baseCfg(t)
	cfg.tune.HealthDeadline = 300 * time.Millisecond
	cfg.hooks.Health = func(context.Context) error { return http.ErrServerClosed }
	r := startNotified(t, cfg, sock)
	err := r.wait(t, 15*time.Second)
	if err == nil || serverExitCode(err) != 1 {
		t.Fatalf("want an ordinary failure (exit 1, systemd may retry), got %v (exit %d)", err, serverExitCode(err))
	}
	for _, s := range sock.Texts() {
		if s == "READY=1" {
			t.Fatal("READY sent although the health request failed")
		}
	}
}

func TestReadyNotHeldByDockerDown(t *testing.T) {
	sock := sdnotifytest.New(t)
	cfg := baseCfg(t)
	cfg.DockerSocket = filepath.Join(t.TempDir(), "no-docker.sock")
	r := startNotified(t, cfg, sock)
	start := time.Now()
	if _, ok := sock.WaitFor("READY=1", 20*time.Second); !ok {
		t.Fatalf("no READY with Docker down; got %q", sock.Texts())
	}
	if took := time.Since(start); took > 12*time.Second {
		t.Fatalf("READY took %v with Docker down", took)
	}
	if err := r.stop(t); err != nil {
		t.Fatal(err)
	}
}

func TestOneMoreExtendAfterRunnerAndUntilReady(t *testing.T) {
	quick := store.Migration{Version: len(store.BuiltinMigrations()) + 1, Name: "9999_quick", SQL: `CREATE TABLE step2_quick (a INTEGER) STRICT;`}
	migs := append(store.BuiltinMigrations(), quick)

	t.Run("one more extension when the runner returns", func(t *testing.T) {
		sock := sdnotifytest.New(t)
		cfg := baseCfg(t)
		cfg.storeOpts.Migrations = migs
		// No tick can fire: the only messages are the first and the runner-returned one.
		cfg.tune = startTuning{Interval: time.Hour, Window: 100 * time.Millisecond}
		r := startNotified(t, cfg, sock)
		if _, ok := sock.WaitFor("READY=1", 20*time.Second); !ok {
			t.Fatal("no READY")
		}
		if n := len(sock.Extends()); n != 2 {
			t.Fatalf("want 2 extensions (start, runner returned), got %d", n)
		}
		_ = r.stop(t)
	})

	t.Run("extensions continue until READY and the cap counts migration time only", func(t *testing.T) {
		sock := sdnotifytest.New(t)
		var ev eventLog
		// The built-in migrations are applied first, so that only the quick one runs under
		// the cap (under -race at full load, 7 migrations on a new database can take longer
		// than any short cap).
		cfg := serverConfig{Data: migratedOnce(t), ControlSocket: shortSock(t)}
		cfg.storeOpts.Migrations = migs
		// The cap (1.5 s) is shorter than the steps after the migration (2.2 s): they are
		// not counted. The heartbeat's own end (cap + tail) is later than READY.
		cfg.tune = startTuning{MigrationCap: 1500 * time.Millisecond, Tail: 10 * time.Second, Interval: 20 * time.Millisecond, Window: 100 * time.Millisecond, HealthDeadline: 10 * time.Second}
		cfg.hooks = startHooks{Event: ev.add, Health: func(ctx context.Context) error {
			select {
			case <-time.After(2200 * time.Millisecond):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}}
		r := startNotified(t, cfg, sock)
		ready, ok := sock.WaitFor("READY=1", 20*time.Second)
		if !ok {
			t.Fatalf("no READY; got %q", sock.Texts())
		}
		migrated := ev.at("migrated")
		between := 0
		for _, e := range sock.Extends() {
			if e.At.After(migrated) && e.At.Before(ready.At) {
				between++
			}
		}
		if between < 10 {
			t.Fatalf("only %d extensions between the end of the migration and READY (2.2 s at 20 ms; far more than 10 even when loaded)", between)
		}
		// Nothing runs in the background once the start has finished: the heartbeat is joined right after
		// READY is sent (one last beat may fall between the two).
		select {
		case <-r.up:
		case <-time.After(10 * time.Second):
			t.Fatal("the start did not finish after READY")
		}
		sock.Sync(t)
		n := len(sock.Extends())
		time.Sleep(150 * time.Millisecond)
		sock.Sync(t)
		if got := len(sock.Extends()); got != n {
			t.Fatalf("extensions kept coming after READY: %d then %d", n, got)
		}
		_ = r.stop(t)
	})
}

// A start that hangs after the migrations (the panel never comes up) is not extended
// until the cap + tail: the heartbeat's end moves to the window + the health deadline
// after the runner returned, so systemd times the start out near TimeoutStartSec.
func TestHeartbeatEndsNearTimeoutWhenPanelNeverComesUp(t *testing.T) {
	sock := sdnotifytest.New(t)
	var ev eventLog
	cfg := baseCfg(t)
	cfg.tune = startTuning{MigrationCap: time.Hour, Tail: time.Hour, Interval: 10 * time.Millisecond, Window: 200 * time.Millisecond, HealthDeadline: 500 * time.Millisecond}
	release := make(chan struct{})
	cfg.hooks = startHooks{Event: ev.add, Health: func(context.Context) error { <-release; return nil }} // ignores its context: a hang
	startNotified(t, cfg, sock)
	t.Cleanup(func() { close(release) }) // runs before the server's own cleanup, which waits for it
	migrated := time.Time{}
	for i := 0; i < 400 && migrated.IsZero(); i++ {
		time.Sleep(25 * time.Millisecond)
		migrated = ev.at("migrated")
	}
	if migrated.IsZero() {
		t.Fatal("the migration did not finish")
	}
	time.Sleep(2500 * time.Millisecond) // well past window + health deadline (700 ms), far before cap + tail
	sock.Sync(t)
	ext := sock.Extends()
	last := ext[len(ext)-1].At
	if d := last.Sub(migrated); d > 700*time.Millisecond+500*time.Millisecond {
		t.Fatalf("extensions went on %v after the migration; the end should be about 700 ms", d)
	}
	for _, s := range sock.Texts() {
		if s == "READY=1" {
			t.Fatal("READY sent")
		}
	}
}

// slowMigration blocks inside SQLite (a recursive query that would run for minutes), so
// only SQLite's interrupt can end it.
func slowMigration() store.Migration { return slowMigrationAt(len(store.BuiltinMigrations()) + 1) }

func slowMigrationAt(version int) store.Migration {
	return store.Migration{Version: version, Name: "9999_slow", SQL: `CREATE TABLE step2_slow (a INTEGER) STRICT;
WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < 4000000000) INSERT INTO step2_slow SELECT max(x) FROM c;`}
}

// migratedOnce starts and stops a normal server on a new DATA, so the next start
// finds a database with data (and makes a pre-migrate backup).
func migratedOnce(t *testing.T) string {
	t.Helper()
	data := newData(t)
	_, stop := startServer(t, serverConfig{Data: data, ControlSocket: shortSock(t)})
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	return data
}

func schemaVersions(t *testing.T, data string) (n int, tmps []string, tables int) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(data, "serverdock.db")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name LIKE 'step2_%'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	tmps, _ = filepath.Glob(filepath.Join(data, "backups", "*.tmp"))
	return n, tmps, tables
}

func TestMigrationCapAbortsRollsBackExit78(t *testing.T) {
	data := migratedOnce(t)
	before, _, _ := schemaVersions(t, data)
	sock := sdnotifytest.New(t)
	cfg := serverConfig{Data: data, ControlSocket: shortSock(t)}
	cfg.storeOpts.Migrations = append(store.BuiltinMigrations(), slowMigration())
	cfg.tune = startTuning{MigrationCap: 500 * time.Millisecond, Tail: 300 * time.Millisecond, Interval: 20 * time.Millisecond, Window: 200 * time.Millisecond}
	r := startNotified(t, cfg, sock)
	err := r.wait(t, 30*time.Second)
	if got := serverExitCode(err); got != 78 {
		t.Fatalf("exit %d (%v), want 78", got, err)
	}
	// The message states what is true: this migration was rolled back, none before it
	// in this start, the schema the database is at, and the backup that exists.
	known := store.KnownSchema()
	backups, _ := filepath.Glob(filepath.Join(data, "backups", "pre-migrate-*.db"))
	if len(backups) == 0 {
		t.Fatal("no pre-migrate backup was made")
	}
	for _, want := range []string{"did not finish", "migration 1 of 1 (9999_slow) was rolled back", "0 earlier migrations in this start were kept", "the database is at schema " + strconv.Itoa(known), "a backup from before this start is at " + backups[len(backups)-1]} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the message lacks %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("the message claims nothing was changed: %v", err)
	}
	for _, s := range sock.Texts() {
		if s == "READY=1" {
			t.Fatal("READY sent after the cap")
		}
	}
	after, tmps, tables := schemaVersions(t, data)
	if after != before || tables != 0 {
		t.Fatalf("the database changed: %d -> %d migrations, %d new tables", before, after, tables)
	}
	if len(tmps) != 0 {
		t.Fatalf("backup temp files left: %v", tmps)
	}
	// The heartbeat is gone with the start.
	sock.Sync(t)
	n := len(sock.Extends())
	time.Sleep(150 * time.Millisecond)
	sock.Sync(t)
	if len(sock.Extends()) != n {
		t.Fatal("the heartbeat outlived the start")
	}
}

// Each migration commits on its own: one that finished before the cap stays, and the
// message says so (it must not claim the database is unchanged).
func TestMigrationCapKeepsEarlierMigrationsAndSaysSo(t *testing.T) {
	data := migratedOnce(t)
	before, _, _ := schemaVersions(t, data)
	quick := store.Migration{Version: store.KnownSchema() + 1, Name: "9998_quick", SQL: `CREATE TABLE step2_quick (a INTEGER) STRICT;`}
	cfg := serverConfig{Data: data, ControlSocket: shortSock(t)}
	cfg.storeOpts.Migrations = append(store.BuiltinMigrations(), quick, slowMigrationAt(quick.Version+1))
	cfg.tune = startTuning{MigrationCap: 2 * time.Second, Tail: 300 * time.Millisecond, Interval: 20 * time.Millisecond, Window: 200 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	err := runServer(ctx, cfg, quietLog(), nil)
	if serverExitCode(err) != 78 {
		t.Fatalf("exit %d (%v), want 78", serverExitCode(err), err)
	}
	for _, want := range []string{"migration 2 of 2 (9999_slow) was rolled back", "1 earlier migration in this start was kept", "the database is at schema " + strconv.Itoa(quick.Version), "a backup from before this start is at "} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the message lacks %q: %v", want, err)
		}
	}
	after, tmps, _ := schemaVersions(t, data)
	if after != before+1 || len(tmps) != 0 {
		t.Fatalf("the quick migration should have stayed: %d -> %d migrations, temp files %v", before, after, tmps)
	}
}

func TestStopDuringMigrationRollsBack(t *testing.T) {
	data := migratedOnce(t)
	before, _, _ := schemaVersions(t, data)
	sock := sdnotifytest.New(t)
	cfg := serverConfig{Data: data, ControlSocket: shortSock(t)}
	cfg.storeOpts.Migrations = append(store.BuiltinMigrations(), slowMigration())
	r := startNotified(t, cfg, sock)
	if _, ok := sock.WaitFor("STATUS=migrating 1 of 1", 20*time.Second); !ok {
		t.Fatalf("the migration did not start: %q", sock.Texts())
	}
	time.Sleep(200 * time.Millisecond) // inside SQLite now
	start := time.Now()
	err := r.stop(t)
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("the stop took %v", took)
	}
	if err != nil {
		t.Fatalf("a stop during the migration is a clean exit, got %v", err)
	}
	after, tmps, tables := schemaVersions(t, data)
	if after != before || tables != 0 || len(tmps) != 0 {
		t.Fatalf("not rolled back: %d -> %d migrations, %d new tables, temp files %v", before, after, tables, tmps)
	}
}

// ---- idle goroutines (footprint) ----

// stableGoroutines waits until the count stops changing.
func stableGoroutines() int {
	last, same := -1, 0
	for i := 0; i < 100; i++ {
		runtime.GC()
		n := runtime.NumGoroutine()
		if n == last {
			if same++; same >= 4 {
				return n
			}
		} else {
			last, same = n, 0
		}
		time.Sleep(50 * time.Millisecond)
	}
	return last
}

func TestGoroutineCountAfterReadyEqualsM4aIdle(t *testing.T) {
	idle := func(withNotify bool) (delta int, dump string) {
		before := stableGoroutines()
		cfg := baseCfg(t)
		if withNotify {
			sock := sdnotifytest.New(t)
			r := startNotified(t, cfg, sock)
			if _, ok := sock.WaitFor("READY=1", 20*time.Second); !ok {
				t.Fatal("no READY")
			}
			// the fake socket's own reader is a test goroutine, not ours
			defer r.stop(t)
			delta = stableGoroutines() - before - 1
		} else {
			_, stop := startServer(t, cfg)
			defer stop()
			delta = stableGoroutines() - before
		}
		var sb strings.Builder
		_ = pprof.Lookup("goroutine").WriteTo(&sb, 2)
		return delta, sb.String()
	}
	m4a, _ := idle(false)
	got, dump := idle(true)
	if got != m4a {
		t.Fatalf("goroutines after READY: %d, the M4a idle shape (no notifier) has %d", got, m4a)
	}
	for _, bad := range []string{"sdnotify.(*Heartbeat)", "waitHealthy", "signalReady"} {
		if strings.Contains(dump, bad) {
			t.Errorf("a start-up goroutine is still alive after READY: %s", bad)
		}
	}
}

// ---- the health client ----

func TestHealthClientNoKeepAliveAndDeadline(t *testing.T) {
	sock := shortSock(t)
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	conns, status := 0, http.StatusOK
	var hosts, xffs []string
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hosts = append(hosts, r.Host)
		xffs = append(xffs, strings.Join(r.Header.Values("X-Forwarded-For"), ","))
		st := status
		mu.Unlock()
		if st == http.StatusPermanentRedirect {
			w.Header().Set("Location", "https://panel.example.com/healthz")
		}
		w.WriteHeader(st)
	}), ConnState: func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			mu.Lock()
			conns++
			mu.Unlock()
		}
	}}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	check, closeIdle, err := healthChecker(serverConfig{ControlSocket: sock}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer closeIdle()
	for i := 0; i < 3; i++ {
		if err := check(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	if conns != 3 {
		t.Errorf("%d connections for 3 requests: keep-alives must be off", conns)
	}
	for i := range hosts {
		if hosts[i] != "127.0.0.1" || xffs[i] != "127.0.0.1" {
			t.Errorf("request %d: Host %q, X-Forwarded-For %q; want one 127.0.0.1 each", i, hosts[i], xffs[i])
		}
	}
	status = http.StatusPermanentRedirect
	mu.Unlock()
	if err := check(context.Background()); err == nil || !strings.Contains(err.Error(), "308") {
		t.Errorf("a redirect must fail the check, not be followed: %v", err)
	}

	// The deadline is time-based: it keeps trying until then, and says what failed last.
	start := time.Now()
	const deadline = 2 * time.Second // wide enough for -race at full load
	err = waitHealthy(context.Background(), deadline, 20*time.Millisecond, check)
	took := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "308") || took < deadline-50*time.Millisecond || took > 20*time.Second {
		t.Fatalf("waitHealthy: %v after %v", err, took)
	}
	mu.Lock()
	tries := len(hosts)
	mu.Unlock()
	if tries < 10 {
		t.Errorf("only %d attempts in 2 s at 20 ms: the retry is not time-based", tries)
	}
	// It stops at once when the server is told to stop.
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	start = time.Now()
	if err := waitHealthy(ctx, time.Minute, 20*time.Millisecond, check); err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("waitHealthy ignored the stop: %v", err)
	}
}
