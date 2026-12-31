// Package store opens the SQLite database (pure Go, WAL) as one writer pool
// and one small reader pool, applies forward-only migrations, and offers a
// read-only open for tools that must never write. Pragmas are set through the
// DSN so that every pooled connection gets them.
package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

const (
	fileName    = "serverdock.db"
	lockName    = "serverdock.lock"
	backupDir   = "backups"
	readerConns = 2
)

// Store holds the writer and reader pools.
type Store struct {
	// W has MaxOpenConns(1) and BEGIN IMMEDIATE transactions.
	W *sql.DB
	// R is a small read-only pool.
	R *sql.DB
	// Dir is the data directory.
	Dir string

	lock *os.File // flock on DATA/serverdock.lock, held until Close
}

var commonPragmas = []string{
	"journal_mode(WAL)",
	"busy_timeout(5000)",
	"synchronous(NORMAL)",
	"foreign_keys(1)",
	// Freed pages are overwritten, so a replaced or deleted sealed key (uploaded
	// certificate keys, env versions, registry secrets) is not left readable in the file.
	// The cost is a zero-fill of the freed bytes, on a database of a few MB at most.
	"secure_delete(ON)",
}

// dsn builds a file: URI for path with the shared pragmas plus extras.
func dsn(path string, txImmediate bool, extra ...string) string {
	q := url.Values{}
	for _, p := range append(append([]string{}, commonPragmas...), extra...) {
		q.Add("_pragma", p)
	}
	if txImmediate {
		q.Set("_txlock", "immediate")
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: q.Encode()}
	return u.String()
}

// Open opens (creating if needed) DATA/serverdock.db, takes the one-server
// lock, wipes leftovers from a crashed run, and applies pending migrations
// (see migrate.go). dir must exist.
func Open(ctx context.Context, dir string) (*Store, error) {
	return openWith(ctx, dir, Options{})
}

// OpenWith is Open with options: a status callback for the service manager, and
// (in tests) an injected migration list or free-space probe. Cancelling ctx during
// a migration interrupts SQLite, rolls the transaction back and removes the
// unfinished backup.
func OpenWith(ctx context.Context, dir string, opts Options) (*Store, error) {
	return openWith(ctx, dir, opts)
}

// BuiltinMigrations returns a copy of the embedded migration list. Tests that
// inject an extra migration through Options.Migrations start from it.
func BuiltinMigrations() []Migration { return append([]Migration(nil), builtin...) }

// KnownSchema is the highest migration this binary knows.
func KnownSchema() int { return len(builtin) }

func openWith(ctx context.Context, dir string, opts Options) (*Store, error) {
	opts.defaults()
	path, err := filepath.Abs(filepath.Join(dir, fileName))
	if err != nil {
		return nil, err
	}
	lock, err := lockDir(dir)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			unlock(lock)
		}
	}()
	if err := wipeLeftovers(dir); err != nil {
		return nil, err
	}
	w, err := sql.Open("sqlite", dsn(path, true))
	if err != nil {
		return nil, fmt.Errorf("store: open writer: %w", err)
	}
	w.SetMaxOpenConns(1)
	if err := migrate(ctx, w, dir, opts); err != nil {
		w.Close()
		return nil, err
	}
	r, err := sql.Open("sqlite", dsn(path, false, "query_only(1)"))
	if err != nil {
		w.Close()
		return nil, fmt.Errorf("store: open reader: %w", err)
	}
	r.SetMaxOpenConns(readerConns)
	// The ping is not part of the migration: if ctx (the cap) ended just as the last
	// migration committed, the database is migrated and must not be reported as cut
	// short. It drops the caller's deadline and its stop request alike, and is
	// bounded by its own 10 s instead.
	pingCtx, cancelPing := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancelPing()
	if err := r.PingContext(pingCtx); err != nil {
		w.Close()
		r.Close()
		return nil, fmt.Errorf("store: ping reader: %w", err)
	}
	ok = true
	return &Store{W: w, R: r, Dir: dir, lock: lock}, nil
}

// lockDir takes an exclusive flock on DATA/serverdock.lock. The file is 0600
// and owned by the service user (an existing one is tightened here): if other
// users could open it, any of them could hold a shared lock and keep the server
// from starting. A read-only tool running as another user therefore cannot probe
// it and falls back to the -wal heuristic in OpenReadOnly.
func lockDir(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, lockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("store: lock file: %w", err)
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return nil, fmt.Errorf("store: lock file mode: %w", err)
	}
	// A read-only probe (audit verify from cron) holds a shared lock for a moment;
	// wait it out instead of failing a starting server.
	deadline := time.Now().Add(lockWait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, fmt.Errorf("store: lock %s: %w", dir, err)
		}
		if !time.Now().Before(deadline) {
			f.Close()
			return nil, fmt.Errorf("%w: %s", ErrLocked, dir)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// ErrLocked is returned by Open when another ServerDock process (the server, or
// `admin reset`) holds the data-directory lock.
var ErrLocked = errors.New("store: another ServerDock process is already using the data directory")

// lockWait is how long lockDir waits on a contended lock (a variable for tests).
var lockWait = time.Second

func unlock(f *os.File) {
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}

// wipeLeftovers removes what a crashed run can leave behind: half-written
// backups (backups/*.tmp) and the scratch directory DATA/tmp.
func wipeLeftovers(dir string) error {
	tmps, err := filepath.Glob(filepath.Join(dir, backupDir, "*.tmp"))
	if err != nil {
		return err
	}
	// M7b: a half-written state archive (backups/state/*.tmp) never counts as one.
	stateTmps, err := filepath.Glob(filepath.Join(dir, backupDir, "state", "*.tmp"))
	if err != nil {
		return err
	}
	tmps = append(tmps, stateTmps...)
	for _, p := range tmps {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("store: wipe %s: %w", p, err)
		}
	}
	if err := os.RemoveAll(filepath.Join(dir, "tmp")); err != nil {
		return fmt.Errorf("store: wipe tmp: %w", err)
	}
	return nil
}

// WriteTx runs fn in a BEGIN IMMEDIATE transaction on the single writer,
// committing if fn returns nil and rolling back on an error or a panic.
func (s *Store) WriteTx(ctx context.Context, fn func(*sql.Tx) error) (err error) {
	tx, err := s.W.BeginTx(ctx, nil) // _txlock=immediate
	if err != nil {
		return err
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
	}()
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// WriteTxDurable is WriteTx with PRAGMA synchronous=FULL for this one transaction: the commit
// is on disk (WAL synced) when it returns, which the default NORMAL does not promise. It is for
// the few writes that something outside the database is told about at once (a certificate
// promotion, an issued certificate): after a power loss the database must not be behind what the
// agent was told. The setting is put back to what it was before the writer is given back.
func (s *Store) WriteTxDurable(ctx context.Context, fn func(*sql.Tx) error) (err error) {
	conn, err := s.W.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var prev int
	if err := conn.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&prev); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA synchronous=FULL`); err != nil {
		return err
	}
	defer func() {
		// A failed restore never turns a commit into an error. The connection must not go back to the
		// pool at FULL, so it is discarded (the next write opens a fresh one at NORMAL).
		rerr := error(nil)
		if durableRestoreFault != nil {
			rerr = durableRestoreFault()
		}
		if rerr == nil {
			_, rerr = conn.ExecContext(context.WithoutCancel(ctx), fmt.Sprintf("PRAGMA synchronous=%d", prev))
		}
		if rerr != nil {
			slog.Error("store: the writer's synchronous setting could not be restored; the connection is discarded", "err", rerr.Error())
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	tx, err := conn.BeginTx(ctx, nil) // _txlock=immediate
	if err != nil {
		return err
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
	}()
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// durableRestoreFault, set by tests, makes the restore after WriteTxDurable fail.
var durableRestoreFault func() error

// CloseWait bounds how long Close waits for connections still in use.
var CloseWait = 5 * time.Second

// CloseHook, when set (tests only), is called by Close when connections are still in
// use as it starts: some goroutine is still in a query or holds rows or a
// transaction, i.e. outlived the work that should have ended before the close.
var CloseHook func(inUse int)

// Close closes both pools and releases the one-server lock. database/sql's Close
// does not wait for connections in use: one returned after it would be the last to
// close, after the lock is released, and its close could not merge the write-ahead
// log while the next opener writes (SQLITE_BUSY). So Close first waits, at most
// CloseWait in 5 ms steps (only at shutdown), until none is in use.
func (s *Store) Close() error {
	inUse := func() int { return s.R.Stats().InUse + s.W.Stats().InUse }
	if n := inUse(); n > 0 {
		if CloseHook != nil {
			CloseHook(n)
		}
		for deadline := time.Now().Add(CloseWait); inUse() > 0 && time.Now().Before(deadline); {
			time.Sleep(5 * time.Millisecond)
		}
		if n := inUse(); n > 0 {
			slog.Warn("store: closing with connections still in use after the wait; the write-ahead log may stay unmerged until the next start", "in_use", n, "waited", CloseWait.String())
		}
	}
	rerr := s.R.Close()
	// The last connection to close merges the write-ahead log, but not one whose last query was
	// interrupted, and the driver closes each of those at once: a stop that cut off both a write
	// and a read left the log unmerged. So the last one to close is one that has just read.
	if s.W.Stats().InUse == 0 {
		ctx, cancel := context.WithTimeout(context.Background(), CloseWait)
		if _, err := s.W.ExecContext(ctx, `SELECT 1 FROM sqlite_schema LIMIT 1`); err != nil {
			slog.Warn("store: the write-ahead log may stay unmerged until the next start", "err", err.Error())
		}
		cancel()
	}
	werr := s.W.Close()
	if s.lock != nil {
		unlock(s.lock)
		s.lock = nil
	}
	if werr != nil {
		return werr
	}
	return rerr
}

// VolumeWasFilling marks the spare row (its error column) of a volume that was being filled
// when the state it is in was saved (plan 0042): it may hold half the data, and no switch goes
// to it.
const VolumeWasFilling = "was being filled"

// VolumeBeingRemoved marks the spare row of a volume that is being removed: no switch or undo
// goes to it. It stays after a crash, and removing the volume again is still allowed.
const VolumeBeingRemoved = "being removed"

// The notes put before the reason of a failed data deploy whose container was started: what
// was written to it then is only in the volume it ran on. Fixed words, which an alert repeats.
const (
	NewDataNote = "the new version may have run: what was written to it then is in its kept volume, not in the database that runs now"
	// LockWaitNote starts the reason of a backup that gave up on a locked table (plan 0067).
	LockWaitNote  = "the dump waited 30 minutes for a locked table and gave up."
	OtherDataNote = "the volume switched to may have been started on: what was written to it then is only there, not in what runs now"
)
