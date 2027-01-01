package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func pragma(t *testing.T, c *sql.Conn, name string) string {
	t.Helper()
	var v string
	if err := c.QueryRowContext(context.Background(), "PRAGMA "+name).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return strings.ToLower(v)
}

func checkPragmas(t *testing.T, c *sql.Conn, label string) {
	t.Helper()
	want := map[string]string{
		"journal_mode": "wal",
		"busy_timeout": "5000",
		"synchronous":  "1",
		"foreign_keys": "1",
	}
	for k, v := range want {
		if got := pragma(t, c, k); got != v {
			t.Errorf("%s: PRAGMA %s = %q, want %q", label, k, got, v)
		}
	}
}

func TestPragmasOnEveryPooledConnection(t *testing.T) {
	s := open(t)
	ctx := context.Background()

	wc, err := s.W.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	checkPragmas(t, wc, "writer")
	wc.Close()

	// Hold both reader connections at once so they are distinct.
	var conns []*sql.Conn
	for i := 0; i < readerConns; i++ {
		c, err := s.R.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
		checkPragmas(t, c, "reader")
		if got := pragma(t, c, "query_only"); got != "1" {
			t.Errorf("reader query_only = %q", got)
		}
	}
	for _, c := range conns {
		c.Close()
	}
}

func TestWriterPoolIsSingleConnection(t *testing.T) {
	s := open(t)
	if got := s.W.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("writer MaxOpenConnections = %d", got)
	}
	if got := s.R.Stats().MaxOpenConnections; got != readerConns {
		t.Fatalf("reader MaxOpenConnections = %d", got)
	}
}

func TestMetaCreated(t *testing.T) {
	s := open(t)
	var v string
	if err := s.R.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&v); err != nil || v != "1" {
		t.Fatalf("schema_version = %q, %v", v, err)
	}
}

func TestReopenKeepsData(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.W.Exec(`INSERT INTO meta VALUES ('k','v')`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var v string
	if err := s.R.QueryRow(`SELECT value FROM meta WHERE key='k'`).Scan(&v); err != nil || v != "v" {
		t.Fatalf("got %q, %v", v, err)
	}
}

func TestReaderCannotWrite(t *testing.T) {
	s := open(t)
	if _, err := s.R.Exec(`INSERT INTO meta VALUES ('x','y')`); err == nil {
		t.Fatal("reader pool accepted a write")
	}
}

func TestConcurrentReadsDuringWrite(t *testing.T) {
	s := open(t)
	ctx := context.Background()

	tx, err := s.W.BeginTx(ctx, nil) // BEGIN IMMEDIATE via _txlock
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO meta VALUES ('pending','1')`); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			var n int
			if err := s.R.QueryRowContext(rctx, `SELECT count(*) FROM meta WHERE key='pending'`).Scan(&n); err != nil {
				errs <- err
				return
			}
			if n != 0 {
				errs <- sql.ErrNoRows // uncommitted data visible
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("reader during write: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.R.QueryRow(`SELECT count(*) FROM meta WHERE key='pending'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("after commit n=%d err=%v", n, err)
	}
}

func TestConcurrentWritersSerialize(t *testing.T) {
	s := open(t)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tx, err := s.W.Begin()
			if err != nil {
				t.Error(err)
				return
			}
			defer tx.Rollback()
			if _, err := tx.Exec(`INSERT INTO meta VALUES (?, 'x')`, "w"+string(rune('a'+i))); err != nil {
				t.Error(err)
				return
			}
			if err := tx.Commit(); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var n int
	// schema_version and install_id (migration 0004) plus the ten rows written here.
	if err := s.R.QueryRow(`SELECT count(*) FROM meta`).Scan(&n); err != nil || n != 12 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestDSNEscapesPath(t *testing.T) {
	d := dsn("/tmp/with space/db?x#.db", true)
	if !strings.Contains(d, "%20") || strings.Contains(d, "db?x") {
		t.Fatalf("path not escaped: %s", d)
	}
}

// Close waits for a connection still in use (rows not yet closed by another
// goroutine) before closing, so that connection is not the last one closed after the
// lock is released; the hook names the case.
func TestCloseWaitsForConnectionsInUse(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	var hooked int
	CloseHook = func(n int) { hooked = n }
	defer func() { CloseHook = nil }()
	rows, err := s.R.Query(`SELECT 1`)
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan time.Time, 1)
	go func() {
		time.Sleep(150 * time.Millisecond)
		released <- time.Now()
		rows.Close()
	}()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	closedAt := time.Now()
	if at := <-released; closedAt.Before(at) || hooked != 1 {
		t.Fatalf("Close returned before the rows were released (hook saw %d)", hooked)
	}
	s2, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	s2.Close()
}

// When the wait runs out, Close says how many connections were still in use.
func TestCloseWarnsWhenTheWaitRunsOut(t *testing.T) {
	s, err := Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	old := CloseWait
	CloseWait = 50 * time.Millisecond
	defer func() { CloseWait = old }()
	rows, err := s.R.Query(`SELECT 1`)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	rows.Close()
	if !strings.Contains(buf.String(), "connections still in use") || !strings.Contains(buf.String(), "in_use=1") {
		t.Fatalf("log: %q", buf.String())
	}
}

func TestWriteTxDurableSetsFullForTheTransactionAndRestoresIt(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	var inTx int
	err := s.WriteTxDurable(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&inTx); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES ('durable-test', '1')`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if inTx != 2 {
		t.Fatalf("synchronous inside the durable transaction = %d, want 2 (FULL)", inTx)
	}
	checkSync := func(label string) {
		wc, err := s.W.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer wc.Close()
		if got := pragma(t, wc, "synchronous"); got != "1" {
			t.Fatalf("synchronous %s = %q, want 1 (NORMAL restored)", label, got)
		}
	}
	checkSync("after")
	var v string
	if err := s.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='durable-test'`).Scan(&v); err != nil || v != "1" {
		t.Fatalf("the write was not committed: %q %v", v, err)
	}
	// A failing function rolls back and still restores the setting.
	boom := errors.New("boom")
	if err := s.WriteTxDurable(ctx, func(tx *sql.Tx) error {
		_, _ = tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES ('durable-test2', '1')`)
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	checkSync("after a rollback")
	if err := s.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='durable-test2'`).Scan(&v); err == nil {
		t.Fatal("a rolled-back write is visible")
	}
}

// A restore of the pragma that fails after the commit does not turn the commit into an error, and
// the connection that is still at FULL is not reused.
func TestWriteTxDurableRestoreFailureKeepsTheCommitAndDropsTheConnection(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	durableRestoreFault = func() error { return errors.New("injected") }
	defer func() { durableRestoreFault = nil }()
	err := s.WriteTxDurable(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES ('durable-fault', '1')`)
		return err
	})
	if err != nil {
		t.Fatalf("a restore failure became an error: %v", err)
	}
	durableRestoreFault = nil
	var v string
	if err := s.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='durable-fault'`).Scan(&v); err != nil || v != "1" {
		t.Fatalf("the commit is lost: %q %v", v, err)
	}
	wc, err := s.W.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer wc.Close()
	if got := pragma(t, wc, "synchronous"); got != "1" {
		t.Fatalf("the writer connection is still at synchronous=%s", got)
	}
}

// A stop that cuts off a write and a read at the same time still merges the write-ahead log:
// the commands that only read refuse a database with an unmerged one.
func TestCloseMergesAfterInterruptedQueries(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.W.Exec(`INSERT INTO meta(key, value) VALUES('x', 'y')`); err != nil {
		t.Fatal(err)
	}
	for name, db := range map[string]*sql.DB{"write": st.W, "read": st.R} {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		_, err := db.ExecContext(ctx, `WITH RECURSIVE c(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM c WHERE n < 1000000000) SELECT max(n) FROM c`)
		cancel()
		if err == nil {
			t.Fatalf("control: the query of the %s side was not cut off", name)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenReadOnly(dir, ReadOnlyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_ = ro.Close()
}
