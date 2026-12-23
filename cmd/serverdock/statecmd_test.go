package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
)

const testPass = "plum Kettle 7 river-orbit"

// makeArchive writes one archive of a data directory with an admin-like marker row.
func makeArchive(t *testing.T) (archive string) {
	t.Helper()
	src := newData(t)
	st, err := store.Open(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.W.Exec(`INSERT INTO meta(key, value) VALUES ('marker', 'from-archive')`); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(src, "keys"), 0o700)
	os.WriteFile(filepath.Join(src, "keys", "master.key"), []byte("ARCHIVED-KEY"), 0o600)
	k, mac, err := statebackup.NewKey(testPass, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := statebackup.Create(context.Background(), statebackup.CreateConfig{Data: src, Pub: k, MACKey: mac, Version: "0.2.0", Snapshot: st.Snapshot})
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(src, statebackup.StateDir, c.Name)
}

func runState(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := stateRestore(args, strings.NewReader(stdin), false, os.Geteuid(), &out, &errb)
	return code, out.String(), errb.String()
}

// state restore works on a fresh install, appends its audit row to the restored
// database, and keeps nothing when there was nothing to replace; it is refused while
// the server holds the lock, and a wrong passphrase is refused.
func TestStateRestoreFromTheConsole(t *testing.T) {
	arch := makeArchive(t)
	data := newData(t)

	// The server runs: refused, nothing changed.
	unlock, err := store.Lock(data)
	if err != nil {
		t.Fatal(err)
	}
	code, _, errs := runState(t, testPass+"\n", "restore", "--data", data, "--yes", arch)
	unlock()
	if code != 1 || !strings.Contains(errs, "running") {
		t.Fatalf("while running: %d %q", code, errs)
	}
	if _, err := os.Stat(filepath.Join(data, store.FileName)); err == nil {
		t.Fatal("a refused restore wrote a database")
	}
	// A wrong passphrase.
	code, _, errs = runState(t, "not the passphrase at all\n", "restore", "--data", data, "--yes", arch)
	if code != 1 || !strings.Contains(errs, "passphrase is wrong") {
		t.Fatalf("wrong passphrase: %d %q", code, errs)
	}
	// Without --yes and without a terminal: refused before anything.
	if code, _, _ := runState(t, testPass+"\n", "restore", "--data", data, arch); code != 2 {
		t.Fatalf("no confirmation possible: %d", code)
	}
	// The restore.
	code, out, errs := runState(t, testPass+"\n", "restore", "--data", data, "--yes", arch)
	if code != 0 {
		t.Fatalf("restore: %d %s %s", code, out, errs)
	}
	if !strings.Contains(out, "Audit row") {
		t.Errorf("output %q", out)
	}
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var v string
	if err := st.R.QueryRow(`SELECT value FROM meta WHERE key = 'marker'`).Scan(&v); err != nil || v != "from-archive" {
		t.Fatalf("marker %q %v", v, err)
	}
	var n int
	st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = ? AND phase = 'intent' AND actor_kind = 'system'`, actStateRestored).Scan(&n)
	if n != 1 {
		t.Fatalf("%d restore audit rows", n)
	}
	if b, _ := os.ReadFile(filepath.Join(data, "keys", "master.key")); string(b) != "ARCHIVED-KEY" {
		t.Errorf("master key %q", b)
	}
}

// The rehearsal runs while the server holds the lock and changes nothing.
func TestStateRehearsalLeavesTheLiveDataAlone(t *testing.T) {
	arch := makeArchive(t)
	data := newData(t)
	st, err := store.Open(context.Background(), data) // the "running server"
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	before, _ := os.ReadFile(filepath.Join(data, store.FileName))
	start := time.Now()
	code, out, errs := runState(t, testPass+"\n", "restore", "--rehearse", "--data", data, arch)
	if code != 0 || !strings.Contains(out, "The rehearsal passed") {
		t.Fatalf("rehearse: %d %s %s", code, out, errs)
	}
	after, _ := os.ReadFile(filepath.Join(data, store.FileName))
	if !bytes.Equal(before, after) {
		t.Error("the rehearsal changed the live database")
	}
	if time.Since(start) > 30*time.Second {
		t.Error("slow")
	}
}

// status shows a stale update.json as stale, and an update under way with its attempt.
func TestStatusShowsTheUpdateState(t *testing.T) {
	withVersion(t, "0.2.0")
	data := newData(t)
	s := &update.State{Format: 1, From: "0.1.0", To: "0.3.0", Phase: update.PhaseTrial, StartedAt: time.Now()}
	if err := update.Write(data, s); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	printUpdateState(data, &b)
	if !strings.Contains(b.String(), "stale update file") {
		t.Fatalf("%q", b.String())
	}
	s.To, s.Attempts = "0.2.0", 1
	update.Write(data, s)
	b.Reset()
	printUpdateState(data, &b)
	if !strings.Contains(b.String(), "phase trial, start 1 of 3") {
		t.Fatalf("%q", b.String())
	}
}

// The result says what the restore ended and names who can sign in, with their role, and nobody who was removed.
func TestStateRestoreNamesThePeople(t *testing.T) {
	src := newData(t)
	st, err := store.Open(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// removed_at is migration 0023's; add it where this binary has none.
	var has bool
	if err := st.R.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('users') WHERE name = 'removed_at')`).Scan(&has); err != nil {
		t.Fatal(err)
	}
	if !has {
		for _, q := range []string{`ALTER TABLE users ADD COLUMN removed_at INTEGER`, `ALTER TABLE users ADD COLUMN removed_name TEXT`} {
			if _, err := st.W.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
	}
	// dave was removed; he keeps a password here so that only removed_at hides him.
	// erin never finished setting up.
	if _, err := st.W.Exec(`INSERT INTO users(username, password_hash, totp_confirmed_at, scope, removed_at, removed_name, created_at) VALUES
		('bob', 'x', 1, 'write', NULL, NULL, 1), ('alice', 'x', 1, 'admin', NULL, NULL, 1),
		('dave', 'x', 1, 'admin', 5, 'dave', 1), ('erin', NULL, NULL, 'admin', NULL, NULL, 1)`); err != nil {
		t.Fatal(err)
	}
	k, mac, err := statebackup.NewKey(testPass, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := statebackup.Create(context.Background(), statebackup.CreateConfig{Data: src, Pub: k, MACKey: mac, Version: "0.2.0", Snapshot: st.Snapshot})
	if err != nil {
		t.Fatal(err)
	}
	arch := filepath.Join(src, statebackup.StateDir, c.Name)

	code, got, errs := runState(t, testPass+"\n", "restore", "--data", newData(t), "--yes", arch)
	if code != 0 {
		t.Fatalf("restore: %d %s %s", code, got, errs)
	}
	want := "People who can sign in:\n  alice (administrator)\n  bob (member)\nRemove anyone who should not be here in Settings › People.\n"
	if !strings.Contains(got, want) || !strings.Contains(got, "Every API token was revoked") {
		t.Errorf("output %q", got)
	}
}
