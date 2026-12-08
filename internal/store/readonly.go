package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// ReadOnlyOptions tunes OpenReadOnly.
type ReadOnlyOptions struct {
	// Immutable opens with immutable=1 even if a -wal file exists. Use it only
	// on a private copy nothing else is writing (rehearse restore).
	Immutable bool
	// RequireOwner makes OpenReadOnly refuse a database, -wal or lock file that is not
	// owned by OwnerUID. Root passes the owner of DATA: the service user can write
	// DATA, so what is in it is not trusted just because root reads it.
	RequireOwner bool
	OwnerUID     uint32
}

// ErrUnmergedWAL is returned (wrapped) by OpenReadOnly when the database has a
// non-empty write-ahead log and no server holds the lock: the last run did not close
// the database (a crash or a kill). Reading it would need a writable -shm.
var ErrUnmergedWAL = errors.New("store: the database has an unmerged write-ahead log and no server is running")

// IsUnmergedWAL reports whether err is that case.
func IsUnmergedWAL(err error) bool { return errors.Is(err, ErrUnmergedWAL) }

// plainFile Lstat-s a file of the database and requires a regular file (no link, no FIFO,
// no device), owned by opts.OwnerUID when that is required. It returns its size.
func plainFile(path string, opts ReadOnlyOptions) (os.FileInfo, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	return st, checkPlain(st, path, opts)
}

func checkPlain(st os.FileInfo, path string, opts ReadOnlyOptions) error {
	if !st.Mode().IsRegular() {
		return fmt.Errorf("store: %s is not a plain file (a link or another kind of file stands there)", filepath.Base(path))
	}
	if opts.RequireOwner {
		if sys, ok := st.Sys().(*syscall.Stat_t); !ok || sys.Uid != opts.OwnerUID {
			return fmt.Errorf("store: %s is not owned by the owner of the data directory", filepath.Base(path))
		}
	}
	return nil
}

// ReadOnly is a database opened for reading only.
type ReadOnly struct {
	DB *sql.DB
	// Schema is "v<N>", or "v1 (unadopted)" for a Phase 0 database that has
	// not been through a migrating start yet.
	Schema string
	// AutoImmutable is true when OpenReadOnly chose immutable=1 itself (no -wal,
	// or an empty one, and no server) rather than being told to. A server may
	// start between that check and the read, so a caller that reports corruption
	// should re-open once before believing it.
	AutoImmutable bool
}

// Close closes the handle.
func (r *ReadOnly) Close() error { return r.DB.Close() }

func roDSN(path string, immutable bool) string {
	q := url.Values{}
	q.Set("mode", "ro")
	if immutable {
		q.Set("immutable", "1")
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: q.Encode()}
	return u.String()
}

// serverRunning reports whether a server holds DATA/serverdock.lock. It only
// opens the lock file read-only (never creates it). The file is 0600, so as
// another user the open fails with a permission error; then the best evidence
// left is the write-ahead log: a non-empty -wal means a server may be running,
// and the caller reads with mode=ro&readonly_shm=1, which cannot write.
func serverRunning(dir string, walSize int64) (bool, error) {
	return serverRunningWith(dir, walSize, ReadOnlyOptions{})
}

// serverRunningWith opens the lock without following a link and without blocking (a FIFO
// planted there would otherwise hang the open), and requires a plain file.
func serverRunningWith(dir string, walSize int64, opts ReadOnlyOptions) (bool, error) {
	lockPath := filepath.Join(dir, lockName)
	f, err := os.OpenFile(lockPath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if errors.Is(err, os.ErrPermission) {
		return walSize > 0, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	if st, serr := f.Stat(); serr != nil {
		return false, serr
	} else if cerr := checkPlain(st, lockPath, opts); cerr != nil {
		return false, cerr
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return true, nil
		}
		return false, err
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false, nil
}

// OpenReadOnly opens DATA/serverdock.db for reading without ever writing: no
// pragmas that write (in particular not journal_mode=WAL), no migrations, no
// flock, and it never creates a file (a -wal or -shm created by a different
// user would break the server's next start).
//
//   - a server is running (it holds the lock; -wal and -shm exist): mode=ro;
//   - no -wal file, or opts.Immutable: immutable=1 (nothing can be changing);
//   - a non-empty -wal and no server: refused, because reading it would need a
//     writable -shm. Start the server once, or copy the database to scratch.
//
// The schema must be one this version knows; a newer one is an error.
func OpenReadOnly(dir string, opts ReadOnlyOptions) (*ReadOnly, error) {
	return openReadOnly(dir, opts, builtin)
}

func openReadOnly(dir string, opts ReadOnlyOptions, ms []Migration) (*ReadOnly, error) {
	path, err := filepath.Abs(filepath.Join(dir, fileName))
	if err != nil {
		return nil, err
	}
	if _, err := plainFile(path, opts); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("store: %w", err)
		}
		return nil, err
	}
	immutable := opts.Immutable
	auto := false
	if !immutable {
		// The lock is looked at even when it would not be needed: a link or a FIFO there is
		// refused the same way as one at the database.
		if _, lerr := plainFile(filepath.Join(dir, lockName), opts); lerr != nil && !errors.Is(lerr, os.ErrNotExist) {
			return nil, lerr
		}
		// The -shm is looked at the same way (missing is fine): SQLite would open it, and a
		// FIFO or a link there must not be followed by root.
		if _, serr := plainFile(path+"-shm", opts); serr != nil && !errors.Is(serr, os.ErrNotExist) {
			return nil, serr
		}
		wal, werr := plainFile(path+"-wal", opts)
		switch {
		case errors.Is(werr, os.ErrNotExist):
			immutable, auto = true, true
		case werr != nil:
			return nil, werr
		default:
			running, err := serverRunningWith(dir, wal.Size(), opts)
			if err != nil {
				return nil, fmt.Errorf("store: cannot tell whether a server is running: %w", err)
			}
			switch {
			case running:
			case wal.Size() == 0:
				immutable, auto = true, true
			default:
				return nil, fmt.Errorf("%w; start the server once, or copy the database to a scratch directory and open that", ErrUnmergedWAL)
			}
		}
	}
	// trusted_schema(0): a database that a less trusted user wrote cannot make SQLite run its
	// views, triggers or generated columns' functions while root reads it.
	dsnRO := roDSN(path, immutable) + "&_pragma=query_only(1)&_pragma=trusted_schema(0)"
	if !immutable {
		// A live server owns the -shm; never try to initialise or write it.
		dsnRO += "&readonly_shm=1"
	}
	db, err := sql.Open("sqlite", dsnRO)
	if err != nil {
		return nil, fmt.Errorf("store: open read-only: %w", err)
	}
	db.SetMaxOpenConns(1)
	// Bounded: a hostile or damaged file must not hang a root command for ever.
	ctx, cancel := context.WithTimeout(context.Background(), readTimeout)
	defer cancel()
	schema, err := roSchema(ctx, db, ms)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &ReadOnly{DB: db, Schema: schema, AutoImmutable: auto}, nil
}

// readTimeout bounds the schema read of OpenReadOnly.
const readTimeout = 10 * time.Second

var errEmptySchema = errors.New("store: the database is empty (no schema)")

// CheckCompatible says whether the database in dir is one this binary may start on:
// the very check a start makes (verifyApplied over the recorded history), done
// read-only, with no migration, no lock and no file created. No database, or an
// empty one, is compatible. A newer schema, an edited migration or a gap is a
// RefusalError. It cannot read a database with an unmerged write-ahead log while
// no server runs (after a crash): that, and any other failure to read it, is
// returned wrapping ErrCompatibilityUnknown. It is not a verdict: callers say
// "unknown: start the server once to recover" and never treat it as a refusal or
// as compatible.
func CheckCompatible(dir string) error {
	return checkCompatible(dir, builtin)
}

// ErrCompatibilityUnknown wraps a CheckCompatible failure that is not a verdict.
var ErrCompatibilityUnknown = errors.New("store: cannot tell whether the database is compatible")

// IsUnknown reports whether err says the compatibility could not be determined.
func IsUnknown(err error) bool { return errors.Is(err, ErrCompatibilityUnknown) }

func checkCompatible(dir string, ms []Migration) error {
	if _, err := os.Stat(filepath.Join(dir, fileName)); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	ro, err := openReadOnly(dir, ReadOnlyOptions{}, ms)
	if errors.Is(err, errEmptySchema) {
		return nil
	}
	if IsRefusal(err) {
		return err
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCompatibilityUnknown, err)
	}
	return ro.Close()
}

func roSchema(ctx context.Context, db *sql.DB, ms []Migration) (string, error) {
	fresh, phase0, rows, err := schemaState(ctx, db)
	if err != nil {
		return "", fmt.Errorf("store: reading the schema: %w", err)
	}
	switch {
	case fresh:
		return "", errEmptySchema
	case phase0:
		return "v1 (unadopted)", nil
	}
	max, err := verifyApplied(ms, rows)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("v%d", max), nil
}
