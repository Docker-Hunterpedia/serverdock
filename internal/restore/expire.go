package restore

// The states that a restore from the dashboard replaced are kept for 7 days (plan 0054 D5).
// Before one is deleted its audit log is written to a file that stays.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// KeptFor is how long a replaced state stays.
const KeptFor = 7 * 24 * time.Hour

// markFile, in a kept folder, says that a restore from the dashboard made it and when. The
// folders of the console commands have none and are never deleted.
const markFile = "made-by-dashboard"

func markKept(data string, j *statebackup.Journal) error {
	dir, err := statebackup.CheckKept(data, j.Kept)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, markFile), []byte(j.Started.UTC().Format(time.RFC3339)+"\n"), 0o600)
}

// Expire deletes the dashboard's kept folders that are older than 7 days. One whose audit log
// cannot be written out stays.
func Expire(ctx context.Context, data string, now time.Time) error {
	j, err := statebackup.ReadJournal(data)
	if err != nil {
		return err // it is not known which folder is in use
	}
	kept, err := statebackup.ListKept(data)
	if err != nil {
		return err
	}
	var failed error
	for _, k := range kept {
		if j != nil && !j.Finished() && (k.Name == j.Kept || k.Name == j.PrevKept) {
			continue
		}
		dir, err := statebackup.CheckKept(data, k.Name)
		if err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, markFile))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		var made time.Time
		if err == nil {
			made, err = time.Parse(time.RFC3339+"\n", string(raw))
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("%s: %w", k.Name, err))
			continue
		}
		if now.Sub(made) < KeptFor {
			continue
		}
		if err := exportAudit(ctx, dir, filepath.Join(data, "backups", "audit-"+k.Name+".jsonl")); err != nil {
			failed = errors.Join(failed, fmt.Errorf("%s stays, its audit log could not be written out: %w", k.Name, err))
			continue
		}
		failed = errors.Join(failed, remove(data, dir))
	}
	return failed
}

// remove deletes a kept folder. It is first moved into DATA/restore, so that a stop in the
// middle leaves nothing under a name that is no longer listed: the next start deletes it.
func remove(data, dir string) error {
	trash := statebackup.RestoreDir(data)
	if err := os.MkdirAll(trash, 0o700); err != nil {
		return err
	}
	to := filepath.Join(trash, "expired-"+filepath.Base(dir))
	if err := os.Rename(dir, to); err != nil {
		return err
	}
	return os.RemoveAll(to)
}

// exportAudit writes every row of the audit log of the database in dir as one JSON object a
// line, 0600, and syncs it.
func exportAudit(ctx context.Context, dir, to string) error {
	ro, err := store.OpenReadOnly(dir, store.ReadOnlyOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = ro.Close() }()
	rows, err := ro.DB.QueryContext(ctx, `SELECT * FROM audit_log ORDER BY id`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(to), ".audit-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	defer func() { _ = f.Close() }()
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	values := make([]any, len(cols))
	refs := make([]any, len(cols))
	for i := range values {
		refs[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(refs...); err != nil {
			return err
		}
		row := map[string]any{}
		for i, c := range cols {
			row[c] = values[i]
		}
		if err := enc.Encode(row); err != nil {
			return err
		}
	}
	if err := errors.Join(rows.Err(), w.Flush(), f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), to); err != nil {
		return err
	}
	return store.SyncDir(filepath.Dir(to))
}
