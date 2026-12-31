package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// stageCopy is what a running server leaves behind: a prepared state (here a copy of its own,
// with a mark that tells them apart) and the journal.
func stageCopy(t *testing.T, data, mark string, db []byte) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(statebackup.NewDir(data), 0o700); err != nil {
		t.Fatal(err)
	}
	newDB := filepath.Join(statebackup.NewDir(data), store.FileName)
	if db == nil {
		if _, err := st.W.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES('test_state', ?)`, mark); err != nil {
			t.Fatal(err)
		}
		if _, err := st.W.ExecContext(ctx, `VACUUM INTO ?`, newDB); err != nil {
			t.Fatal(err)
		}
		if _, err := st.W.ExecContext(ctx, `DELETE FROM meta WHERE key = 'test_state'`); err != nil {
			t.Fatal(err)
		}
	} else if err := os.WriteFile(newDB, db, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	keys := filepath.Join(statebackup.NewDir(data), "keys")
	if err := os.Mkdir(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(data, "keys"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(data, "keys", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(keys, e.Name()), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	j, err := statebackup.NewJournal(data, statebackup.KindRestore, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := statebackup.WriteJournal(data, j); err != nil {
		t.Fatal(err)
	}
}

func stateMark(t *testing.T, data string) string {
	t.Helper()
	ro, err := store.OpenReadOnly(data, readOnlyOptions(data))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ro.Close() }()
	var v string
	_ = ro.DB.QueryRow(`SELECT value FROM meta WHERE key = 'test_state'`).Scan(&v)
	return v
}

func journalOf(t *testing.T, data string) *statebackup.Journal {
	t.Helper()
	j, err := statebackup.ReadJournal(data)
	if err != nil || j == nil {
		t.Fatal(j, err)
	}
	return j
}

// The real start places a prepared state, and it stays once the server is up.
func TestStartFinishesARestore(t *testing.T) {
	cfg := baseCfg(t)
	_, stop := startServer(t, cfg)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	stageCopy(t, cfg.Data, "restored", nil)
	_, stop = startServer(t, cfg)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if j := journalOf(t, cfg.Data); j.Phase != statebackup.PhaseDone || j.Attempts != 1 {
		t.Fatalf("journal %+v", j)
	}
	if got := stateMark(t, cfg.Data); got != "restored" {
		t.Errorf("state %q", got)
	}
}

// A restored state on which the server does not start is undone by itself.
func TestStartReturnsAStateThatDoesNotStart(t *testing.T) {
	cfg := baseCfg(t)
	_, stop := startServer(t, cfg)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	garbage := make([]byte, 8192)
	copy(garbage, "this is not a database")
	stageCopy(t, cfg.Data, "", garbage)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	// The service manager starts again after each failure.
	for try := 1; ; try++ {
		if try > 3 {
			t.Fatal("still not started", journalOf(t, cfg.Data))
		}
		ctx, cancel := context.WithCancel(context.Background())
		started := false
		err := runServer(ctx, cfg, log, func(serverAddrs) { started = true; cancel() })
		cancel()
		if started {
			break
		}
		t.Log("start", try, err)
	}
	j := journalOf(t, cfg.Data)
	if j.Phase != statebackup.PhaseReturned || j.Error == "" {
		t.Fatalf("journal %+v", j)
	}
	if got := stateMark(t, cfg.Data); got != "" {
		t.Errorf("state %q", got)
	}
}

// While a restore is between two states the console commands change nothing; "state back"
// returns to what there was.
func TestConsoleDuringAnUnfinishedRestore(t *testing.T) {
	cfg := baseCfg(t)
	_, stop := startServer(t, cfg)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	stageCopy(t, cfg.Data, "restored", nil)
	var out, errOut strings.Builder
	if code := adminMain([]string{"reset", "--data", cfg.Data}, strings.NewReader(""), &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "not finished") {
		t.Errorf("admin reset: %d %s", code, errOut.String())
	}
	errOut.Reset()
	if code := stateBack([]string{"--data", cfg.Data}, strings.NewReader("no\n"), true, os.Geteuid(), &out, &errOut); code != 1 {
		t.Errorf("unconfirmed: %d %s", code, errOut.String())
	}
	if j := journalOf(t, cfg.Data); j.Finished() {
		t.Fatal("an unconfirmed go-back finished the restore")
	}
	if code := stateBack([]string{"--data", cfg.Data}, strings.NewReader("back\n"), true, os.Geteuid(), &out, &errOut); code != 0 {
		t.Fatalf("state back: %d %s", code, errOut.String())
	}
	if j := journalOf(t, cfg.Data); !j.Finished() || stateMark(t, cfg.Data) != "" {
		t.Errorf("journal %+v", j)
	}
}

// A failed try of a restore does not wait for space: the next start is what returns the old
// state, and every wait keeps it away for 10 minutes (plan 0054).
func TestRestoreTrialOnAFullDiskDoesNotWait(t *testing.T) {
	cfg := baseCfg(t)
	_, stop := startServer(t, cfg)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	stageCopy(t, cfg.Data, "restored", nil)
	cfg.hooks.Health = func(context.Context) error { return errors.New("disk I/O error") }
	cfg.tune.HealthDeadline = 50 * time.Millisecond
	cfg.tune.DiskPause = 10 * time.Millisecond
	cfg.tune.DiskRetry = startWait
	cfg.update.FreeSpace = func(string) (uint64, error) { return 0, nil }
	ctx, cancel := context.WithTimeout(context.Background(), startWait/2)
	defer cancel()
	err := runServer(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), func(serverAddrs) { t.Error("ready") })
	if err == nil || ctx.Err() != nil {
		t.Fatalf("it waited for space: %v", err)
	}
}
