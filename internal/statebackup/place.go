package statebackup

// Placing the prepared state and returning the replaced one (plan 0054 D2). Both go by the
// journal's list of items per side, can be run again after a stop at any point, and never take
// a missing item for done. The database is placed last and returned last.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// hook is called, by a test, before each change of the disk and after the last one.
type hook func(point string) error

func (h hook) at(point string) error {
	if h == nil {
		return nil
	}
	return h(point)
}

// Place moves the live items into the kept folder and the prepared ones into DATA. It may be
// run again after a stop. An error means that the new state is not in place: run it again, or
// Return.
func Place(data string, j *Journal, at func(string) error) error {
	h := hook(at)
	kept := filepath.Join(data, "backups", j.Kept)
	if err := os.MkdirAll(kept, 0o700); err != nil {
		return err
	}
	if _, err := CheckKept(data, j.Kept); err != nil {
		return err
	}
	// Keys and certificates: the old one aside first.
	for _, n := range []string{ItemKeys, ItemPKI} {
		if !slices.Contains(j.Old, n) {
			continue
		}
		there, err := exists(filepath.Join(kept, n))
		if err != nil {
			return err
		}
		if !there {
			if err := h.at("keep " + n); err != nil {
				return err
			}
			if err := os.Rename(filepath.Join(data, n), filepath.Join(kept, n)); err != nil {
				return fmt.Errorf("statebackup: moving the current %s aside: %w", n, err)
			}
		}
	}
	if err := h.at(stepKeysMoved); err != nil {
		return err
	}
	for _, n := range []string{ItemKeys, ItemPKI} {
		live := filepath.Join(data, n)
		staged, err := exists(filepath.Join(NewDir(data), n))
		if err != nil {
			return err
		}
		there, err := exists(live)
		if err != nil {
			return err
		}
		switch {
		case !slices.Contains(j.New, n):
			if there {
				return fmt.Errorf("statebackup: %s is in DATA although the restored state has none", n)
			}
		case staged && !there:
			if err := h.at("place " + n); err != nil {
				return err
			}
			if err := os.Rename(filepath.Join(NewDir(data), n), live); err != nil {
				return fmt.Errorf("statebackup: putting the restored %s in place: %w", n, err)
			}
		case staged || !there:
			return fmt.Errorf("statebackup: the restored %s is not where it must be", n)
		}
	}
	if err := h.at(stepKeysPlaced); err != nil {
		return err
	}
	// The database last. Its old file gets a second name, which the rename then leaves alone.
	staged, err := exists(filepath.Join(NewDir(data), ItemDB))
	if err != nil {
		return err
	}
	if slices.Contains(j.Old, ItemDB) {
		there, err := exists(filepath.Join(kept, ItemDB))
		if err != nil {
			return err
		}
		switch {
		case there:
		case !staged:
			return errors.New("statebackup: the replaced database is missing from the kept folder")
		default:
			if err := h.at("keep database"); err != nil {
				return err
			}
			if err := linkOrRename(filepath.Join(data, ItemDB), filepath.Join(kept, ItemDB)); err != nil {
				return fmt.Errorf("statebackup: keeping the current database: %w", err)
			}
		}
	}
	if slices.Contains(j.Old, ItemWAL) {
		there, err := exists(filepath.Join(kept, ItemWAL))
		if err != nil {
			return err
		}
		if !there {
			if !staged {
				return errors.New("statebackup: the replaced database's -wal is missing from the kept folder")
			}
			if err := h.at("keep wal"); err != nil {
				return err
			}
			if err := os.Rename(filepath.Join(data, ItemWAL), filepath.Join(kept, ItemWAL)); err != nil {
				return fmt.Errorf("statebackup: keeping the current database's -wal: %w", err)
			}
		}
	}
	// The old database's other name must be on disk before the rename over it.
	for _, d := range []string{kept, filepath.Dir(kept), data} {
		if err := store.SyncDir(d); err != nil {
			return err
		}
	}
	if err := h.at(stepBeforeDatabase); err != nil {
		return err
	}
	if staged {
		if err := store.RestoreSnapshot(data, filepath.Join(NewDir(data), ItemDB)); err != nil {
			return err
		}
	} else if there, err := exists(filepath.Join(data, ItemDB)); err != nil || !there {
		return errors.Join(errors.New("statebackup: the restored database is not in DATA"), err)
	}
	return h.at(stepDone)
}

// Return puts the kept state back, byte for byte, and takes away what the old side did not
// have. It may be run again after a stop. It works from any point of Place.
func Return(data string, j *Journal, at func(string) error) error {
	h := hook(at)
	kept := filepath.Join(data, "backups", j.Kept)
	for _, n := range []string{ItemKeys, ItemPKI} {
		live := filepath.Join(data, n)
		if slices.Contains(j.Old, n) {
			there, err := exists(filepath.Join(kept, n))
			if err != nil {
				return err
			}
			if !there {
				// Never moved away, or returned already.
				if ok, err := exists(live); err != nil || !ok {
					return errors.Join(fmt.Errorf("statebackup: %s is neither in DATA nor in the kept folder", n), err)
				}
				continue
			}
		}
		if err := h.at("drop " + n); err != nil {
			return err
		}
		if err := os.RemoveAll(live); err != nil {
			return err
		}
		if !slices.Contains(j.Old, n) {
			continue
		}
		if err := h.at("return " + n); err != nil {
			return err
		}
		if err := os.Rename(filepath.Join(kept, n), live); err != nil {
			return fmt.Errorf("statebackup: putting the kept %s back: %w", n, err)
		}
	}
	db, keptDB := filepath.Join(data, ItemDB), filepath.Join(kept, ItemDB)
	if !slices.Contains(j.Old, ItemDB) {
		if err := h.at("drop database"); err != nil {
			return err
		}
		for _, p := range []string{db, db + "-wal", db + "-shm"} {
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return h.at("returned")
	}
	old, err := os.Lstat(keptDB)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// Never replaced, or returned already.
		if ok, err := exists(db); err != nil || !ok {
			return errors.Join(errors.New("statebackup: the database is neither in DATA nor in the kept folder"), err)
		}
	case err != nil:
		return err
	default:
		if live, err := os.Lstat(db); err == nil && os.SameFile(live, old) {
			// Only linked, never replaced: its -wal, if still in DATA, must stay.
			if err := h.at("unkeep database"); err != nil {
				return err
			}
			if err := os.Remove(keptDB); err != nil {
				return err
			}
		} else {
			if err := h.at("return database"); err != nil {
				return err
			}
			if err := store.RestoreSnapshot(data, keptDB); err != nil {
				return err
			}
		}
	}
	if slices.Contains(j.Old, ItemWAL) {
		keptWAL := filepath.Join(kept, ItemWAL)
		there, err := exists(keptWAL)
		if err != nil {
			return err
		}
		if there {
			// After the database, which removed any -wal that was in DATA.
			if err := h.at("return wal"); err != nil {
				return err
			}
			if err := os.Rename(keptWAL, db+"-wal"); err != nil {
				return err
			}
		}
	}
	if err := store.SyncDir(data); err != nil {
		return err
	}
	return h.at("returned")
}

// linkOrRename gives from a second name; a file system without hard links gets the rename.
func linkOrRename(from, to string) error {
	if os.Link(from, to) == nil {
		return nil
	}
	return os.Rename(from, to)
}

// MergeWAL writes the live database's -wal into its file, so that the database that is kept
// is one file. The database must not be open anywhere.
func MergeWAL(ctx context.Context, data string) error {
	p := filepath.Join(data, ItemDB)
	if there, err := exists(p + "-wal"); err != nil || !there {
		return err
	}
	q := url.Values{"_pragma": {"busy_timeout(5000)", "synchronous(FULL)"}}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: p, RawQuery: q.Encode()}).String())
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	if cerr := db.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("statebackup: merging the database's -wal: %w", err)
	}
	if there, err := exists(p + "-wal"); err != nil || there {
		return errors.Join(errors.New("statebackup: the database's -wal could not be merged"), err)
	}
	return nil
}
