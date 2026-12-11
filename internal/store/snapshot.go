package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// M7b (plan 0010): the online snapshot used by the update's rollback and by state
// archives, the restore order shared by rollback and `state restore`, and the
// data-directory lock for tools that must hold it without opening the database.

// FileName is the database's file name inside DATA.
const FileName = fileName

// Lock takes the data-directory lock that a running server holds (ErrLocked when
// another process has it) and returns the function that releases it. It opens no
// database: the rollback and `state restore` replace the file under it.
func Lock(dir string) (unlockFn func(), err error) {
	f, err := lockDir(dir)
	if err != nil {
		return nil, err
	}
	return func() { unlock(f) }, nil
}

// Snapshot writes an online copy of the open database to path with VACUUM INTO:
// written as path.tmp (mode 0600), fsynced, renamed, its directory fsynced, then
// checked with PRAGMA quick_check. A copy that fails the check is removed.
func (s *Store) Snapshot(ctx context.Context, path string) error {
	tmp := path + ".tmp"
	_ = os.Remove(tmp)
	if _, err := s.W.ExecContext(ctx, "VACUUM INTO '"+strings.ReplaceAll(tmp, "'", "''")+"'"); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("store: snapshot: %w", err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := syncFile(tmp); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
		return err
	}
	if err := quickCheck(ctx, path); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("store: the snapshot failed its integrity check: %w", err)
	}
	return nil
}

// QuickCheck runs PRAGMA quick_check on a database file opened read-only and immutable.
func QuickCheck(ctx context.Context, path string) error { return quickCheck(ctx, path) }

// DBSize is the size of serverdock.db plus its -wal in dir (0 for a missing file).
func DBSize(dir string) uint64 {
	return fileSize(filepath.Join(dir, fileName)) + fileSize(filepath.Join(dir, fileName+"-wal"))
}

// SnapshotSpace is the free space a copy of the database needs: 2.2 times its size
// plus 64 MiB, the rule of the pre-migrate backup (plan 0002).
func SnapshotSpace(dir string) uint64 {
	return uint64(float64(DBSize(dir))*2.2) + backupMargin
}

// FreeSpace is the space available to this user on the file system holding dir.
func FreeSpace(dir string) (uint64, error) { return freeSpace(dir) }

// RestoreSnapshot puts the database file src in place of DATA/serverdock.db, in the
// order plan 0002 fixes (M7b step 6): the database must already be closed and the
// caller must hold the lock; the -wal and -shm files are deleted, src is renamed into
// place, and the directory is fsynced. src must be on the same file system as dir.
//
// It is safe to repeat: when src is gone the rename already happened, and ErrNotExist
// is returned for the caller to treat as "already restored" when its own record says
// the restore was under way.
func RestoreSnapshot(dir, src string) error {
	if _, err := os.Lstat(src); err != nil {
		return err
	}
	for _, sfx := range []string{"-wal", "-shm"} {
		if err := os.Remove(filepath.Join(dir, fileName+sfx)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("store: restore: %w", err)
		}
	}
	if err := os.Rename(src, filepath.Join(dir, fileName)); err != nil {
		return fmt.Errorf("store: restore: %w", err)
	}
	return syncDir(dir)
}

// SyncDir fsyncs a directory (after a rename in it).
func SyncDir(dir string) error { return syncDir(dir) }
