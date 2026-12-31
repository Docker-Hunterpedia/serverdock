package main

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/restore"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
)

// restoredOnce is a data directory after a restore that passed its trial.
func restoredOnce(t *testing.T) serverConfig {
	t.Helper()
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
	return cfg
}

func goBack(stdin, data string, args ...string) (int, string, string) {
	var out, errOut strings.Builder
	code := stateBack(append([]string{"--data", data}, args...), strings.NewReader(stdin), true, os.Geteuid(), &out, &errOut)
	return code, out.String(), errOut.String()
}

func restrict(t *testing.T, data, app string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(data, deploy.RestrictedFile), []byte(`["`+app+`"]`), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Going back opens what was restricted after the restore: it is asked, and --yes does not
// answer it.
func TestStateBackAsksAboutRestrictedApps(t *testing.T) {
	cfg := restoredOnce(t)
	restrict(t, cfg.Data, "shop/admin")
	code, out, errs := goBack("", cfg.Data, "--yes")
	if code != 1 || !strings.Contains(out, "shop/admin") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	if stateMark(t, cfg.Data) != "restored" {
		t.Fatal("something was changed")
	}
	code, out, errs = goBack("open\n", cfg.Data, "--yes")
	if code != 0 || !strings.Contains(out, "removed since") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
}

// A journal that cannot be read: no default is taken, the folder with the replaced keys is
// named, and state restore goes on after setting the journal aside.
func TestAnUnreadableJournalOnTheConsole(t *testing.T) {
	cfg := restoredOnce(t)
	half := filepath.Join(cfg.Data, "backups", "pre-restore-20300101T000000.000Z", "keys")
	if err := os.MkdirAll(half, 0o700); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(statebackup.RestoreDir(cfg.Data), "journal.json")
	if err := os.WriteFile(journal, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := goBack("back\n", cfg.Data, "--yes")
	if code == 0 || !strings.Contains(out+errs, "cannot be read") || !strings.Contains(out+errs, "pre-restore-20300101T000000.000Z") || !strings.Contains(out+errs, "incomplete") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	if stateMark(t, cfg.Data) != "restored" {
		t.Fatal("a default was taken")
	}

	archive := makeArchive(t)
	code, out, errs = runState(t, testPass+"\n", "restore", "--yes", "--data", cfg.Data, archive)
	if code != 0 || !strings.Contains(out+errs, "cannot be read") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	if _, err := os.Stat(half); err != nil {
		t.Error("a kept folder was touched:", err)
	}
}

func auditCount(t *testing.T, data, action string) (n int, args string) {
	t.Helper()
	ro, err := store.OpenReadOnly(data, readOnlyOptions(data))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ro.Close() }()
	if err := ro.DB.QueryRow(`SELECT count(*), ifnull(max(args_json), '') FROM audit_log WHERE action = ? AND phase = 'intent'`, action).Scan(&n, &args); err != nil {
		t.Fatal(err)
	}
	return n, args
}

// archiveFromServer is an archive with real key files.
func archiveFromServer(t *testing.T) string {
	t.Helper()
	cfg := baseCfg(t)
	_, stop := startServer(t, cfg)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), cfg.Data)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	k, mac, err := statebackup.NewKey(testPass, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := statebackup.Create(context.Background(), statebackup.CreateConfig{Data: cfg.Data, Pub: k, MACKey: mac, Version: "0.2.0", Snapshot: st.Snapshot})
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(cfg.Data, statebackup.StateDir, c.Name)
}

// A restore that is in place is recorded: the row is in the database before it is placed, so
// no stop between the two loses it.
func TestARestoreIsRecordedBeforeItIsPlaced(t *testing.T) {
	cfg := baseCfg(t)
	_, stop := startServer(t, cfg)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	archive := archiveFromServer(t)
	// The log that is replaced has a row, so that its head can be recorded.
	st, err := store.Open(context.Background(), cfg.Data)
	if err != nil {
		t.Fatal(err)
	}
	log, err := audit.New(st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := log.Append(context.Background(), audit.Entry{ActorKind: "system", ActorID: "system", Action: "test.row", Risk: "read", Phase: audit.PhaseIntent, Result: audit.ResultPending}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	// The restore itself, and nothing of what the command does after it.
	if _, err := statebackup.Restore(context.Background(), statebackup.RestoreConfig{Data: cfg.Data, Archive: archive, Passphrase: testPass, KnownSchema: store.KnownSchema()}); err != nil {
		t.Fatal(err)
	}
	_, stop = startServer(t, cfg)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	n, args := auditCount(t, cfg.Data, actStateRestored)
	if n != 1 || !strings.Contains(args, "replaced_audit_head") || !strings.Contains(args, filepath.Base(archive)) {
		t.Fatalf("%d rows: %s", n, args)
	}
}

// runOnce is one start as the service manager makes it: until ready, or until it fails.
func runOnce(cfg serverConfig) (started bool, err error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err = runServer(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), func(serverAddrs) { started = true; cancel() })
	return started, err
}

// A start that would be refused during a trial (exit 78, which the service manager does not
// repeat) asks to be started again and returns the old state.
func TestARefusedStartDuringARestoreTrialReturns(t *testing.T) {
	cfg := baseCfg(t)
	_, stop := startServer(t, cfg)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := store.Open(ctx, cfg.Data)
	if err != nil {
		t.Fatal(err)
	}
	newer := filepath.Join(t.TempDir(), "newer.db")
	if _, err := st.W.ExecContext(ctx, `VACUUM INTO ?`, newer); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", newer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO schema_migrations(version, name, sha256, applied_at) SELECT max(version) + 1, 'newer', 'x', '' FROM schema_migrations`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(newer)
	if err != nil {
		t.Fatal(err)
	}
	stageCopy(t, cfg.Data, "", raw)
	started, err := runOnce(cfg)
	if started || serverExitCode(err) != exitRollback {
		t.Fatalf("started %v, exit %d: %v", started, serverExitCode(err), err)
	}
	if j := journalOf(t, cfg.Data); j.Phase != statebackup.PhaseReturning {
		t.Fatalf("journal %+v", j)
	}
	if started, err := runOnce(cfg); !started {
		t.Fatal(err)
	}
	if j := journalOf(t, cfg.Data); j.Phase != statebackup.PhaseReturned {
		t.Fatalf("journal %+v", j)
	}
}

// When "done" cannot be written, nothing opens: no write, no scheduler. The next starts try
// again and then return the old state.
func TestDoneThatCannotBeWrittenOpensNothing(t *testing.T) {
	cfg := baseCfg(t)
	_, stop := startServer(t, cfg)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	stageCopy(t, cfg.Data, "restored", nil)
	statebackup.JournalFault = func(_ string, j *statebackup.Journal) error {
		if j.Phase == statebackup.PhaseDone {
			return syscall.ENOSPC
		}
		return nil
	}
	t.Cleanup(func() { statebackup.JournalFault = nil })
	var acted atomic.Bool
	cfg.hooks.Trial = func(e string) {
		if e == "scheduler-start" || e == "reconciler-start" {
			acted.Store(true)
		}
	}
	for try := 1; try <= restore.Tries; try++ {
		started, err := runOnce(cfg)
		if started || err == nil || serverExitCode(err) == exitConfig {
			t.Fatalf("start %d: started %v, exit %d: %v", try, started, serverExitCode(err), err)
		}
		if acted.Load() {
			t.Fatal("something acted although done is not written")
		}
	}
	cfg.hooks.Trial = nil
	if started, err := runOnce(cfg); !started {
		t.Fatal(err)
	}
	if j := journalOf(t, cfg.Data); j.Phase != statebackup.PhaseReturned || stateMark(t, cfg.Data) != "" {
		t.Fatalf("journal %+v", j)
	}
}

// Every console command that opens or replaces the database or the program changes nothing
// while a restore is unfinished, also with a journal that cannot be read.
func TestConsoleCommandsRefuseAnUnfinishedRestore(t *testing.T) {
	cfg := baseCfg(t)
	_, stop := startServer(t, cfg)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	stageCopy(t, cfg.Data, "restored", nil)
	journal := filepath.Join(statebackup.RestoreDir(cfg.Data), "journal.json")
	for _, what := range []string{"staged", "unreadable"} {
		if what == "unreadable" {
			if err := os.WriteFile(journal, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for _, name := range []string{"admin reset", "admin rekey-master", "servers", "shield", "access reset", "upgrade"} {
			var out strings.Builder
			if !refuseUnfinishedRestore(name, cfg.Data, &out) || !strings.Contains(out.String(), "nothing was changed") {
				t.Errorf("%s, %s: %q", what, name, out.String())
			}
		}
	}
}

// An update that is not over would put its snapshot over the restored database.
func TestStateCommandsRefuseDuringAnUpdate(t *testing.T) {
	cfg := restoredOnce(t)
	if err := update.Write(cfg.Data, &update.State{Format: 1, From: "0.1.0", To: "0.2.0", Phase: update.PhaseTrial, Snapshot: "update-snapshot-x.db", StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	code, out, errs := goBack("back\n", cfg.Data, "--yes")
	if code != 1 || !strings.Contains(errs, "update") {
		t.Errorf("state back: %d %s %s", code, out, errs)
	}
	code, out, errs = runState(t, testPass+"\n", "restore", "--yes", "--data", cfg.Data, makeArchive(t))
	if code != 1 || !strings.Contains(errs, "update") {
		t.Errorf("state restore: %d %s %s", code, out, errs)
	}
	if stateMark(t, cfg.Data) != "restored" {
		t.Error("something was changed")
	}
}

// The way out that the messages name works when the replaced state cannot be put back.
func TestStateRestoreGoesOnWhenTheReturnIsStuck(t *testing.T) {
	cfg := baseCfg(t)
	_, stop := startServer(t, cfg)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	stageCopy(t, cfg.Data, "restored", nil)
	j := journalOf(t, cfg.Data)
	// An item of the old side that is nowhere.
	if err := os.RemoveAll(filepath.Join(cfg.Data, "keys")); err != nil {
		t.Fatal(err)
	}
	j.Phase = statebackup.PhaseTrial
	if err := statebackup.WriteJournal(cfg.Data, j); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runState(t, testPass+"\n", "restore", "--yes", "--data", cfg.Data, archiveFromServer(t))
	if code != 0 || !strings.Contains(errs, "cannot be undone") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
}

// The 7 days hold also when the daily state backup is switched off.
func TestOldStatesGoWithTheBackupTaskOff(t *testing.T) {
	cfg := restoredOnce(t)
	dir := filepath.Join(cfg.Data, "backups", journalOf(t, cfg.Data).Kept)
	if err := os.WriteFile(filepath.Join(dir, "made-by-dashboard"), []byte("2020-01-01T00:00:00Z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), cfg.Data)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := housekeeping.SetEnabled(context.Background(), st.W, housekeeping.TaskStateBackup, false); err != nil {
		t.Fatal(err)
	}
	m := &maintenance{data: cfg.Data, st: st, jobs: jobs.NewStore(st, nil), log: slog.New(slog.DiscardHandler), now: time.Now}
	_ = m.runHousekeeping(context.Background())
	if _, err := os.Stat(dir); err == nil {
		t.Error("the old state stayed")
	}
}

// A login reset on a state that a restore will replace would be undone by the next start,
// which brings the old login back (security review of plan 0054).
func TestResetLoginRefusedWhileARestoreIsUnfinished(t *testing.T) {
	cfg, name := stoppedServer(t)
	journal := func(phase string) {
		t.Helper()
		if err := statebackup.WriteJournal(cfg.Data, &statebackup.Journal{Format: statebackup.JournalFormat, ID: "0123456789abcdef", Kind: statebackup.KindRestore,
			Phase: phase, Source: "server", Kept: "pre-restore-20260101T000000.000Z", Started: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	for _, phase := range []string{statebackup.PhaseStaged, statebackup.PhaseTrial, statebackup.PhaseReturning} {
		journal(phase)
		if code, out, errOut := resetLogin(resetEnv(name), name, "--data", cfg.Data); code != 1 || strings.Contains(out, auth.ResetCodePrefix) || !strings.Contains(errOut, "restore of ServerDock is not finished") {
			t.Errorf("%s: %d %s %s", phase, code, out, errOut)
		}
	}
	// One that begins while the command waits for the name.
	journal(statebackup.PhaseDone)
	env := resetEnv(name)
	env.in = &atPrompt{answer: strings.NewReader(name + "\n"), do: func() { journal(statebackup.PhaseStaged) }}
	if code, out, errOut := resetLogin(env, name, "--data", cfg.Data); code != 1 || strings.Contains(out, auth.ResetCodePrefix) || !strings.Contains(errOut, "not finished") {
		t.Errorf("after the prompt: %d %s %s", code, out, errOut)
	}
}
