package statebackup

// The states that restores replaced, and going back to one (plan 0054 D5).

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// SourceConsole is the journal's source of a restore made with a console command.
const SourceConsole = "console"

// Kept is a replaced state that can be gone back to.
type Kept struct {
	Name string    `json:"name"`
	At   time.Time `json:"at"`
}

// ListKept lists the replaced states in DATA/backups that hold a database, newest first.
func ListKept(data string) ([]Kept, error) {
	entries, err := os.ReadDir(filepath.Join(data, "backups"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Kept
	for _, e := range entries {
		if !e.IsDir() || !keptName(e.Name()) {
			continue
		}
		if there, err := exists(filepath.Join(data, "backups", e.Name(), ItemDB)); err != nil || !there {
			continue
		}
		at, _ := time.Parse(nameTime, strings.TrimPrefix(e.Name(), keptPrefix))
		out = append(out, Kept{Name: e.Name(), At: at})
	}
	slices.SortFunc(out, func(a, b Kept) int { return b.At.Compare(a.At) })
	return out, nil
}

// StageKept prepares DATA/restore/new from a kept state, which stays as it is: the same
// changes to the database as a restore makes, with the live state as the one that is replaced.
func StageKept(ctx context.Context, cfg RestoreConfig, name string) (Restored, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	kept, err := CheckKept(cfg.Data, name)
	if err != nil {
		return Restored{}, err
	}
	if err := spaceForKept(cfg.Data, kept, cfg.FreeSpace); err != nil {
		return Restored{}, err
	}
	if err := sameFileSystem(cfg.Data); err != nil {
		return Restored{}, err
	}
	src := NewDir(cfg.Data)
	if err := os.RemoveAll(src); err != nil {
		return Restored{}, err
	}
	if err := os.MkdirAll(src, 0o700); err != nil {
		return Restored{}, err
	}
	for _, item := range []string{ItemKeys, ItemPKI, ItemDB, ItemWAL} {
		if err := copyTree(filepath.Join(kept, item), filepath.Join(src, item)); err != nil {
			return Restored{}, fmt.Errorf("statebackup: copying the kept %s: %w", item, err)
		}
	}
	if there, err := exists(filepath.Join(src, ItemDB)); err != nil || !there {
		return Restored{}, errors.Join(errors.New("statebackup: the kept state has no database"), err)
	}
	if err := MergeWAL(ctx, src); err != nil {
		return Restored{}, err
	}
	at, _ := time.Parse(nameTime, strings.TrimPrefix(name, keptPrefix))
	// The same two checks as of an archive: the kept state is often the broken one that was
	// the reason for the restore, and the console has no trial.
	facts, err := keptFacts(ctx, src, at)
	if errors.Is(err, store.ErrNewer) {
		return Restored{}, fmt.Errorf("%w: %w", ErrNewerSchema, err)
	}
	if err != nil {
		return Restored{}, fmt.Errorf("statebackup: the kept database: %w; nothing was changed", err)
	}
	if facts.Schema > cfg.KnownSchema {
		return Restored{}, fmt.Errorf("%w (kept schema %d, this ServerDock knows %d)", ErrNewerSchema, facts.Schema, cfg.KnownSchema)
	}
	// The counters go on from the database's own and the live one's: a time of zero adds nothing.
	cfg.Archive = kept
	out, err := prepareStaged(ctx, cfg, src, time.Unix(0, 0), facts)
	if err != nil {
		return out, fmt.Errorf("statebackup: preparing the kept database: %w; nothing was changed", err)
	}
	return out, nil
}

// spaceForKept checks there is room to copy a kept state, as spaceFor does for an archive.
func spaceForKept(data, kept string, free func(string) (uint64, error)) error {
	var size int64
	if err := filepath.WalkDir(kept, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		fi, err := d.Info()
		if err == nil {
			size += fi.Size()
		}
		return err
	}); err != nil {
		return err
	}
	_, err := spaceFor(data, size, free)
	return err
}

// Back puts a kept state in place again, from the console: the same path as a restore. What it
// replaces is kept in turn.
func Back(ctx context.Context, cfg RestoreConfig, name string) (Restored, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	out, err := StageKept(ctx, cfg, name)
	if err != nil {
		_ = os.RemoveAll(NewDir(cfg.Data))
		return out, err
	}
	return apply(ctx, cfg, out, KindBack)
}

// copyTree copies a file or a folder of plain files and folders; a missing one is nothing.
func copyTree(from, to string) error {
	if there, err := exists(from); err != nil || !there {
		return err
	}
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.Mkdir(filepath.Join(to, rel), 0o700)
		case d.Type().IsRegular():
			return copyFile(p, filepath.Join(to, rel))
		}
		return fmt.Errorf("%s is not a plain file", rel)
	})
}

// keptFacts is what an archive says about itself, read from a kept database instead.
func keptFacts(ctx context.Context, dir string, at time.Time) (Facts, error) {
	ro, err := store.OpenReadOnly(dir, store.ReadOnlyOptions{})
	if err != nil {
		return Facts{}, err
	}
	defer func() { _ = ro.Close() }()
	var qc string
	if err := ro.DB.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&qc); err != nil || qc != "ok" {
		return Facts{}, fmt.Errorf("it failed its integrity check (%s %v)", qc, err)
	}
	f := Facts{Created: at}
	if err := ro.DB.QueryRowContext(ctx, `SELECT ifnull(max(version), 0) FROM schema_migrations`).Scan(&f.Schema); err != nil {
		return Facts{}, err
	}
	if head, err := audit.ReadHead(ctx, ro.DB); err == nil {
		f.AuditHead, f.AuditRows = head.HashHex(), head.Count
	}
	return f, nil
}

// ListIncomplete names the kept folders that hold no database.
func ListIncomplete(data string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(data, "backups"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() || !keptName(e.Name()) {
			continue
		}
		if there, err := exists(filepath.Join(data, "backups", e.Name(), ItemDB)); err == nil && !there {
			out = append(out, e.Name())
		}
	}
	return out, nil
}
