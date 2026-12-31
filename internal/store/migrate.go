package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Migration is one forward-only schema step.
type Migration struct {
	Version int
	Name    string
	SQL     string
}

// Options tunes Open; the zero value is production behaviour. Tests inject the
// migration list, the free-space probe and the clock.
type Options struct {
	Migrations []Migration
	// FreeSpace returns the bytes available to us on the filesystem holding dir.
	FreeSpace func(dir string) (uint64, error)
	Now       func() time.Time

	// Status, if set, is told what the migration is doing ("backing up the
	// database", "migrating 2 of 3"), for the service manager's status line. It
	// runs on the migrating goroutine and must not block.
	Status func(string)

	// SkipPreMigrateBackup skips the pre-migrate VACUUM INTO. Only the M7b trial sets
	// it: the server sets it when DATA/update.json says phase "trial" and its "to" is
	// this very version, because the update's rollback snapshot was taken just before
	// the swap (plan 0002 M7b step 8). Nothing else may set it.
	SkipPreMigrateBackup bool

	// afterBackup is a test hook run on the finished backup before it is verified.
	afterBackup func(path string)
}

// RefusalError marks a failure that no restart can fix: the database is newer
// than this binary, a migration was edited, the history has gaps, a migration
// breaks a foreign key, or there is no room for the backup. The server exits with
// code 78 for it, so systemd does not restart it in a loop.
type RefusalError struct{ Err error }

func (e *RefusalError) Error() string { return e.Err.Error() }
func (e *RefusalError) Unwrap() error { return e.Err }

// IsRefusal reports whether err is (or wraps) a RefusalError.
func IsRefusal(err error) bool {
	var r *RefusalError
	return errors.As(err, &r)
}

func refuse(err error) error { return &RefusalError{Err: err} }

// MigrationCanceled is returned by Open when its context ended while the database
// was being brought up to date: the cap on migration time, or a stop request. Each
// migration commits in its own transaction, so the one that was running is rolled
// back and the ones before it in this start stay. The fields say exactly what the
// database looks like now, for an honest message.
type MigrationCanceled struct {
	// Version and Name are the migration that was running; Version is 0 when the
	// context ended before the first one started (reading, backing up).
	Version int
	Name    string
	// Applied is how many migrations this start committed before the cancel, and
	// Total how many it had to apply.
	Applied, Total int
	// Schema is the schema version the database is at now.
	Schema int
	// Backup is the pre-migrate backup made by this start, or "" if there is none.
	Backup string
	// Err is the context's error (context.DeadlineExceeded at the cap).
	Err error
}

func (e *MigrationCanceled) Error() string {
	if e.Version == 0 {
		return fmt.Sprintf("store: migrating was interrupted before the first migration (database at schema %d): %v", e.Schema, e.Err)
	}
	return fmt.Sprintf("store: migration %d (%s) was interrupted and rolled back (%d of %d applied, database at schema %d): %v", e.Version, e.Name, e.Applied, e.Total, e.Schema, e.Err)
}
func (e *MigrationCanceled) Unwrap() error { return e.Err }

// transientSQLite lists the primary result codes that a retry can fix: busy,
// locked, out of memory, read-only (a remounted file system), interrupted, I/O
// error, disk full, cannot open, protocol.
var transientSQLite = map[int]bool{5: true, 6: true, 7: true, 8: true, 9: true, 10: true, 13: true, 14: true, 15: true}

// classifyMigrationErr marks a failed migration statement as a refusal when it is
// deterministic: the same SQL on the same database fails the same way (a
// constraint, bad SQL), so a restart only repeats it, and each start would take
// another backup. Cancellation and transient SQLite codes stay ordinary errors.
// Only the migration's own SQL is classified: a failure in the bookkeeping around
// it (the schema_migrations insert, the foreign-key check) is taken as transient
// and exits 1, since those statements do not depend on the data.
func classifyMigrationErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return err
	}
	var se *sqlite.Error
	if errors.As(err, &se) && !transientSQLite[se.Code()&0xff] {
		return refuse(err)
	}
	return err
}

func (o *Options) status(s string) {
	if o.Status != nil {
		o.Status(s)
	}
}

func (o *Options) defaults() {
	if o.Migrations == nil {
		o.Migrations = builtin
	}
	if o.FreeSpace == nil {
		o.FreeSpace = freeSpace
	}
	if o.Now == nil {
		o.Now = time.Now
	}
}

// builtin is the embedded migration list (migrations/NNNN_name.sql).
var builtin = mustLoad(migrationFS)

func mustLoad(fsys embed.FS) []Migration {
	ents, err := fsys.ReadDir("migrations")
	if err != nil {
		panic(err)
	}
	var out []Migration
	for _, e := range ents {
		name := strings.TrimSuffix(e.Name(), ".sql")
		num, rest, ok := strings.Cut(name, "_")
		v, err := strconv.Atoi(num)
		if !ok || err != nil || len(num) != 4 || rest == "" {
			panic("store: bad migration file name " + e.Name())
		}
		b, err := fsys.ReadFile("migrations/" + e.Name())
		if err != nil {
			panic(err)
		}
		out = append(out, Migration{Version: v, Name: name, SQL: string(b)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	if err := checkList(out); err != nil {
		panic(err)
	}
	return out
}

// checkList requires versions 1..n with no gaps or repeats.
func checkList(ms []Migration) error {
	for i, m := range ms {
		if m.Version != i+1 {
			return fmt.Errorf("store: migration list must be 1..n without gaps (found %d at position %d)", m.Version, i+1)
		}
	}
	return nil
}

func sum(m Migration) string {
	h := sha256.Sum256([]byte(m.SQL))
	return hex.EncodeToString(h[:])
}

type applied struct {
	version int
	sha     string
}

// schemaState inspects the database: fresh, a Phase 0 database (meta only), or
// one with schema_migrations.
func schemaState(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (fresh, phase0 bool, rows []applied, err error) {
	tr, err := q.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		return false, false, nil, err
	}
	tables := map[string]bool{}
	for tr.Next() {
		var n string
		if err := tr.Scan(&n); err != nil {
			tr.Close()
			return false, false, nil, err
		}
		tables[n] = true
	}
	if err := tr.Close(); err != nil {
		return false, false, nil, err
	}
	switch {
	case tables["schema_migrations"]:
		ar, err := q.QueryContext(ctx, `SELECT version, sha256 FROM schema_migrations ORDER BY version`)
		if err != nil {
			return false, false, nil, err
		}
		defer ar.Close()
		for ar.Next() {
			var a applied
			if err := ar.Scan(&a.version, &a.sha); err != nil {
				return false, false, nil, err
			}
			rows = append(rows, a)
		}
		return false, false, rows, ar.Err()
	case tables["meta"]:
		var v string
		if err := q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='schema_version'`).Scan(&v); err != nil || v != "1" {
			return false, false, nil, refuse(errors.New("store: meta table without schema_version 1: not a ServerDock database this version understands"))
		}
		return false, true, nil, nil
	case len(tables) == 0:
		return true, false, nil, nil
	}
	return false, false, nil, refuse(errors.New("store: the database has tables but no meta or schema_migrations: not a ServerDock database"))
}

// ErrNewer is a database that a newer ServerDock wrote.
var ErrNewer = errors.New("written by a newer version")

// verifyApplied refuses an applied version we do not know (a newer ServerDock
// wrote it) and any checksum mismatch (an edited migration).
func verifyApplied(ms []Migration, rows []applied) (max int, err error) {
	for _, a := range rows {
		if a.version < 1 || a.version > len(ms) {
			return 0, refuse(fmt.Errorf("store: the database has migration %d applied, but this ServerDock only knows up to %d: it was %w; refusing to start", a.version, len(ms), ErrNewer))
		}
		if want := sum(ms[a.version-1]); a.sha != want {
			return 0, refuse(fmt.Errorf("store: migration %d (%s) was changed after it was applied (checksum mismatch); refusing to start", a.version, ms[a.version-1].Name))
		}
		max = max2(max, a.version)
	}
	// Versions are distinct and all >= 1, so len(rows) == max means exactly 1..max.
	if len(rows) != max {
		return 0, refuse(fmt.Errorf("store: the migration history has gaps (%d rows recorded, highest version %d); refusing to start", len(rows), max))
	}
	return max, nil
}

func max2(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// migrate brings the database to the newest version. It pins one writer
// connection, because foreign keys must be switched off on that very
// connection and PRAGMA foreign_keys cannot change inside a transaction.
func migrate(ctx context.Context, db *sql.DB, dir string, opts Options) (err error) {
	ms := opts.Migrations
	// Where we are, for the error when the context ends.
	var cur, applied0, schemaNow int
	var backup string
	var running *Migration
	defer func() {
		if err == nil || ctx.Err() == nil || IsRefusal(err) {
			return
		}
		mc := &MigrationCanceled{Applied: applied0, Total: len(ms) - cur, Schema: schemaNow, Backup: backup, Err: ctx.Err()}
		if running != nil {
			mc.Version, mc.Name = running.Version, running.Name
		}
		err = mc
	}()
	if err := checkList(ms); err != nil {
		return err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("store: migrate: %w", err)
	}
	defer conn.Close()

	fresh, phase0, rows, err := schemaState(ctx, conn)
	if err != nil {
		return err
	}
	switch {
	case fresh:
	case phase0:
		cur = 1
	default:
		if cur, err = verifyApplied(ms, rows); err != nil {
			return err
		}
	}
	schemaNow = cur
	// A database that has data is backed up before anything (adoption
	// included) touches it, but only when a migration is actually pending; a
	// new one has nothing to lose.
	if !fresh && cur < len(ms) && !opts.SkipPreMigrateBackup {
		opts.status("backing up the database before migrating")
		if backup, err = backupBeforeMigrating(ctx, conn, dir, cur, len(ms), opts); err != nil {
			backup = ""
			return err
		}
	}
	if phase0 {
		if err := adopt(ctx, conn, ms[0], opts.Now()); err != nil {
			return err
		}
	}
	for i, m := range ms[cur:] {
		opts.status(fmt.Sprintf("migrating %d of %d", i+1, len(ms)-cur))
		running = &ms[cur+i]
		if err := applyOne(ctx, conn, m, opts.Now()); err != nil {
			return err
		}
		running = nil
		applied0++
		schemaNow = m.Version
	}
	return nil
}

const schemaMigrationsDDL = `CREATE TABLE IF NOT EXISTS schema_migrations (
	version INTEGER PRIMARY KEY, name TEXT NOT NULL, sha256 TEXT NOT NULL, applied_at TEXT NOT NULL) STRICT`

// adopt records a Phase 0 database as v1 without running 0001 (its tables exist).
func adopt(ctx context.Context, conn *sql.Conn, m Migration, now time.Time) error {
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("store: adopt: %w", err)
	}
	fail := func(err error) error {
		_, _ = conn.ExecContext(ctx, "ROLLBACK")
		return fmt.Errorf("store: adopt: %w", err)
	}
	if _, err := conn.ExecContext(ctx, schemaMigrationsDDL); err != nil {
		return fail(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO schema_migrations (version, name, sha256, applied_at) VALUES (?, ?, ?, ?)`,
		m.Version, m.Name, sum(m), now.UTC().Format(time.RFC3339)); err != nil {
		return fail(err)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fail(err)
	}
	return nil
}

// applyOne runs one migration with foreign keys off, checks them before the
// commit, and always turns them back on. A table rebuild (create new, copy,
// drop old, rename) would otherwise cascade-delete child rows under foreign_keys=1.
func applyOne(ctx context.Context, conn *sql.Conn, m Migration, now time.Time) (err error) {
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
		return fmt.Errorf("store: migration %d: %w", m.Version, err)
	}
	defer func() {
		if _, ferr := conn.ExecContext(context.WithoutCancel(ctx), "PRAGMA foreign_keys=ON"); ferr != nil {
			// Never hand a connection with FK checks off back to the pool.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			if err == nil {
				err = fmt.Errorf("store: migration %d: re-enabling foreign keys: %w", m.Version, ferr)
			}
		}
	}()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("store: migration %d: %w", m.Version, err)
	}
	rollback := func(err error) error {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK")
		return fmt.Errorf("store: migration %d (%s): %w", m.Version, m.Name, err)
	}
	if _, err := conn.ExecContext(ctx, schemaMigrationsDDL); err != nil {
		return rollback(err)
	}
	if _, err := conn.ExecContext(ctx, m.SQL); err != nil {
		return rollback(classifyMigrationErr(ctx, err))
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO schema_migrations (version, name, sha256, applied_at) VALUES (?, ?, ?, ?)`,
		m.Version, m.Name, sum(m), now.UTC().Format(time.RFC3339)); err != nil {
		return rollback(err)
	}
	fk, err := conn.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return rollback(err)
	}
	bad := fk.Next()
	_ = fk.Close()
	if bad {
		return rollback(refuse(errors.New("foreign_key_check found violations; the migration was rolled back and ServerDock will not start")))
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return rollback(err)
	}
	return nil
}

// backupMargin is added to 2.2x the database size when checking free space.
const backupMargin = 64 << 20

// backupBeforeMigrating returns the path of the finished backup.
func backupBeforeMigrating(ctx context.Context, conn *sql.Conn, dir string, from, to int, opts Options) (string, error) {
	size := fileSize(filepath.Join(dir, fileName)) + fileSize(filepath.Join(dir, fileName+"-wal"))
	need := uint64(float64(size)*2.2) + backupMargin
	free, err := opts.FreeSpace(dir)
	if err != nil {
		return "", fmt.Errorf("store: checking free space: %w", err)
	}
	if free < need {
		return "", refuse(fmt.Errorf("store: not enough free disk space to back up the database before migrating (%d MiB free, need %d MiB); free some space, then run: sudo serverdock start. The database was not touched", free>>20, need>>20))
	}
	bdir := filepath.Join(dir, backupDir)
	if err := os.MkdirAll(bdir, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(bdir, 0o700); err != nil {
		return "", err
	}
	// The timestamp comes first and the versions are zero-padded, so names sort
	// by time: pruning keeps the newest even after a restore sends `from`
	// backwards, or once versions pass 9.
	name := fmt.Sprintf("pre-migrate-%s-v%04d-v%04d.db", opts.Now().UTC().Format("20060102T150405.000Z"), from, to)
	final := filepath.Join(bdir, name)
	tmp := final + ".tmp"
	_ = os.Remove(tmp)
	if _, err := conn.ExecContext(ctx, "VACUUM INTO '"+strings.ReplaceAll(tmp, "'", "''")+"'"); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("store: pre-migrate backup: %w", err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return "", err
	}
	if err := syncFile(tmp); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, final); err != nil {
		return "", err
	}
	if err := syncDir(bdir); err != nil {
		return "", err
	}
	if opts.afterBackup != nil {
		opts.afterBackup(final)
	}
	if err := quickCheck(ctx, final); err != nil {
		_ = os.Remove(final)
		return "", fmt.Errorf("store: the pre-migrate backup failed its integrity check, so the migration was not started: %w", err)
	}
	return final, pruneBackups(bdir, 3)
}

func quickCheck(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", roDSN(path, true))
	if err != nil {
		return err
	}
	defer db.Close()
	var res string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&res); err != nil {
		return err
	}
	if res != "ok" {
		return fmt.Errorf("quick_check: %s", res)
	}
	return nil
}

// pruneBackups keeps the newest `keep` pre-migrate backups (the timestamp is
// the first part of the name, so a name sort is a time sort).
func pruneBackups(bdir string, keep int) error {
	files, err := filepath.Glob(filepath.Join(bdir, "pre-migrate-*.db"))
	if err != nil {
		return err
	}
	sort.Strings(files)
	for len(files) > keep {
		if err := os.Remove(files[0]); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		files = files[1:]
	}
	return nil
}

func fileSize(p string) uint64 {
	if st, err := os.Stat(p); err == nil {
		return uint64(st.Size())
	}
	return 0
}

func freeSpace(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

func syncFile(p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func syncDir(p string) error { return syncFile(p) }
