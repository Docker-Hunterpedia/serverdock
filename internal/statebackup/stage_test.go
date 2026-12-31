package statebackup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func archived(t *testing.T) (data string, cfg RestoreConfig) {
	t.Helper()
	data, st := liveData(t)
	c, err := create(t, data, st, testKey(t), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return data, RestoreConfig{Data: data, Archive: filepath.Join(data, StateDir, c.Name), Passphrase: pass, KnownSchema: store.KnownSchema(), FreeSpace: noLimit}
}

// A wrong backup and then the right one: the state from before the first restore stays.
func TestASecondRestoreKeepsTheOriginalState(t *testing.T) {
	data, cfg := archived(t)
	mark := filepath.Join(data, "keys", "original")
	if err := os.WriteFile(mark, []byte("only here"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := Restore(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Restore(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if at := "pre-restore-" + time.Now().UTC().Format("2006"); !strings.Contains(first.Kept, at) {
		t.Error("the kept folder's name has no real time:", first.Kept)
	}
	if first.Kept == second.Kept {
		t.Fatal("both restores used one folder")
	}
	if b, err := os.ReadFile(filepath.Join(first.Kept, "keys", "original")); err != nil || string(b) != "only here" {
		t.Errorf("the original state is gone: %v", err)
	}
	if j := reread(t, data); j.Phase != PhaseDone {
		t.Errorf("journal %+v", j)
	}
}

// A restore that was cut off is undone before the next one, which then keeps the original.
func TestARestoreAfterAKilledOneKeepsTheOriginalState(t *testing.T) {
	data, cfg := archived(t)
	mark := filepath.Join(data, "keys", "original")
	if err := os.WriteFile(mark, []byte("only here"), 0o600); err != nil {
		t.Fatal(err)
	}
	killed := cfg
	killed.atStep = func(step string) error {
		if step == stepKeysPlaced {
			return errKilled
		}
		return nil
	}
	if _, err := Restore(context.Background(), killed); err == nil {
		t.Fatal("not killed")
	}
	out, err := Restore(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(out.Kept, "keys", "original")); err != nil || string(b) != "only here" {
		t.Errorf("the original state is gone: %v", err)
	}
}

// In the running server a live database that cannot be read stops the restore: nothing is
// revoked on a guess. The console, which also restores over a broken one, goes on.
func TestStageStopsWhenTheLiveDatabaseCannotBeRead(t *testing.T) {
	data, cfg := archived(t)
	ca := []byte("the same authority")
	if err := os.MkdirAll(filepath.Join(data, "pki"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "pki", "ca.crt"), ca, 0o600); err != nil {
		t.Fatal(err)
	}
	// An archive that has this authority, then a database that cannot be read.
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	c, err := create(t, data, st, testKey(t), time.Now().Add(time.Second), nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Archive = filepath.Join(data, StateDir, c.Name)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	for _, sfx := range []string{"-wal", "-shm"} {
		_ = os.Remove(filepath.Join(data, store.FileName+sfx))
	}
	if err := os.WriteFile(filepath.Join(data, store.FileName), []byte(strings.Repeat("broken ", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	server := cfg
	server.LiveIsHealthy = true
	if _, err := Stage(context.Background(), server); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("in the server: %v", err)
	}
	out, err := Stage(context.Background(), cfg)
	if err != nil || out.ServersChecked {
		t.Errorf("on the console: %v %v", out.ServersChecked, err)
	}
}

// The prepared state is complete before anything is moved: counters raised, the replaced key
// kept, the restore in its audit log.
func TestThePreparedStateIsCompleteBeforeItIsPlaced(t *testing.T) {
	_, cfg := archived(t)
	cfg.atStep = func(step string) error {
		if step == stepPrepared {
			return errKilled
		}
		return nil
	}
	out, err := Restore(context.Background(), cfg)
	if err == nil || out.AuditID == 0 {
		t.Fatal(err, out.AuditID)
	}
	ro, err := store.OpenReadOnly(NewDir(cfg.Data), store.ReadOnlyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ro.Close() }()
	var rows int
	if err := ro.DB.QueryRow(`SELECT count(*) FROM audit_log WHERE action = ?`, ActionRecorded).Scan(&rows); err != nil || rows != 2 {
		t.Error("audit rows:", rows, err)
	}
	if _, err := os.Stat(filepath.Join(NewDir(cfg.Data), ItemWAL)); err == nil {
		t.Error("a write-ahead log was left in the prepared state")
	}
}

// A kept database that is damaged or newer is refused before anything is moved.
func TestGoingBackLooksAtWhatItPutsInPlace(t *testing.T) {
	data, cfg := archived(t)
	first, err := Restore(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(first.Kept)
	db := filepath.Join(first.Kept, ItemDB)
	_ = os.Remove(db + "-wal")
	older := cfg
	older.KnownSchema = 1
	if _, err := Back(context.Background(), older, name); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Error("newer:", err)
	}
	if err := os.WriteFile(db, []byte(strings.Repeat("x", 8192)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Back(context.Background(), cfg, name); err == nil {
		t.Error("a damaged database was put in place")
	}
	if j := reread(t, data); j.Kind != KindRestore || j.Phase != PhaseDone {
		t.Errorf("journal %+v", j)
	}
}
