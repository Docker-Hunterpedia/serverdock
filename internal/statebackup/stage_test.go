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
