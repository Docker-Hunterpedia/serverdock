package main

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
)

// rekeyData makes a data directory with a master key and one sealed registry credential.
func rekeyData(t *testing.T) string {
	t.Helper()
	data := t.TempDir()
	if err := os.Chmod(data, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, _, err := secretbox.LoadOrCreate(ctx, data, secretbox.SQLMeta{R: st.R, W: st.W}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := box.Seal("registries/ghcr.io/secret", []byte("registry-password-sentinel"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.W.ExecContext(ctx, `INSERT INTO registries(host, username, secret, created_at, updated_at) VALUES ('ghcr.io', 'u', ?, ?, ?)`, ct, appTS, appTS); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestAdminRekeyMasterEndToEnd(t *testing.T) {
	data := rekeyData(t)
	oldKey, _ := os.ReadFile(secretbox.KeyPath(data))
	var out, errb bytes.Buffer
	if code := adminRekey([]string{"--data", data, "--yes"}, strings.NewReader(""), false, os.Geteuid(), &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s %s", code, out.String(), errb.String())
	}
	newKey, _ := os.ReadFile(secretbox.KeyPath(data))
	if bytes.Equal(oldKey, newKey) {
		t.Fatal("the key did not change")
	}
	for _, s := range []string{"What this protects", "What it does not protect", "rotate the secrets themselves", "take a new state backup now"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("the output lacks %q:\n%s", s, out.String())
		}
	}
	for _, k := range [][]byte{oldKey, newKey} {
		if strings.Contains(out.String()+errb.String(), string(k)) {
			t.Fatal("key bytes in the output")
		}
	}
	// The database opens with the new key, and the audit log has the rows.
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, _ := secretbox.New(newKey)
	var ct []byte
	if err := st.R.QueryRow(`SELECT secret FROM registries`).Scan(&ct); err != nil {
		t.Fatal(err)
	}
	if pt, err := box.Open("registries/ghcr.io/secret", ct); err != nil || string(pt) != "registry-password-sentinel" {
		t.Fatalf("%q %v", pt, err)
	}
	var n int
	if err := st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = ?`, actRekeyMaster).Scan(&n); err != nil || n < 1 {
		t.Errorf("audit rows %d %v", n, err)
	}
	var args sql.NullString
	_ = st.R.QueryRow(`SELECT args_json FROM audit_log WHERE action = ? LIMIT 1`, actRekeyMaster).Scan(&args)
	if strings.Contains(args.String, string(newKey)) {
		t.Error("key bytes in the audit row")
	}
}

func TestRekeyRefusedDuringUpdateTrial(t *testing.T) {
	data := rekeyData(t)
	if err := update.Write(data, &update.State{Format: 1, From: "0.1.0", To: "0.2.0", Phase: update.PhaseTrial, StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(secretbox.KeyPath(data))
	var out, errb bytes.Buffer
	if code := adminRekey([]string{"--data", data, "--yes"}, strings.NewReader(""), false, os.Geteuid(), &out, &errb); code != 1 || !strings.Contains(errb.String(), "trial") {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	after, _ := os.ReadFile(secretbox.KeyPath(data))
	if !bytes.Equal(before, after) {
		t.Error("the key changed")
	}
	if ids, _ := secretbox.ListRetired(data); len(ids) != 0 {
		t.Error("a key was retired")
	}
}

// A database restored from before a re-key makes the server (and admin reset) refuse with the
// --resume instruction, and `rekey-master --resume` repairs it: the rollback of an update brings
// such a database back the same way.
func TestUpdateRollbackPrintsResume(t *testing.T) {
	data := rekeyData(t)
	// A copy of the database as it is now (sealed with the old key), then a re-key.
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	snap := filepath.Join(data, "backups", "old.db")
	os.MkdirAll(filepath.Dir(snap), 0o700)
	if err := st.Snapshot(context.Background(), snap); err != nil {
		t.Fatal(err)
	}
	st.Close()
	var out, errb bytes.Buffer
	if code := adminRekey([]string{"--data", data, "--yes"}, strings.NewReader(""), false, os.Geteuid(), &out, &errb); code != 0 {
		t.Fatalf("%s %s", out.String(), errb.String())
	}
	if err := store.RestoreSnapshot(data, snap); err != nil { // what the rollback does
		t.Fatal(err)
	}
	out.Reset()
	errb.Reset()
	if code := adminReset([]string{"reset", "--data", data, "--yes"}, strings.NewReader(""), false, os.Geteuid(), &out, &errb); code != 1 || !strings.Contains(errb.String(), "admin rekey-master --resume") {
		t.Fatalf("admin reset on a database from before a re-key: %d %s", code, errb.String())
	}
	out.Reset()
	errb.Reset()
	if code := adminRekey([]string{"--data", data, "--yes", "--resume"}, strings.NewReader(""), false, os.Geteuid(), &out, &errb); code != 0 {
		t.Fatalf("resume: %d %s %s", code, out.String(), errb.String())
	}
	out.Reset()
	if code := adminRekey([]string{"--data", data, "--yes", "--resume"}, strings.NewReader(""), false, os.Geteuid(), &out, &errb); code != 0 || !strings.Contains(out.String(), "Nothing to resume") {
		t.Fatalf("second resume: %d %s", code, out.String())
	}
}

// An archive whose database is from before a re-key (its key files are from after it) lands on
// Recover row 5: `state restore` says so, and --reseal (or answering y) re-seals it at once.
func TestStateRestoreOffersReseal(t *testing.T) {
	src := rekeyData(t)
	st, err := store.Open(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	snap := filepath.Join(src, "backups", "old.db")
	os.MkdirAll(filepath.Dir(snap), 0o700)
	if err := st.Snapshot(context.Background(), snap); err != nil {
		t.Fatal(err)
	}
	st.Close()
	var out, errb bytes.Buffer
	if code := adminRekey([]string{"--data", src, "--yes"}, strings.NewReader(""), false, os.Geteuid(), &out, &errb); code != 0 {
		t.Fatalf("%s %s", out.String(), errb.String())
	}
	if err := store.RestoreSnapshot(src, snap); err != nil {
		t.Fatal(err)
	}
	st, err = store.Open(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	k, mac, err := statebackup.NewKey(testPass, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := statebackup.Create(context.Background(), statebackup.CreateConfig{Data: src, Pub: k, MACKey: mac, Version: "0.2.0", Snapshot: st.Snapshot})
	st.Close()
	if err != nil {
		t.Fatal(err)
	}
	arch := filepath.Join(src, statebackup.StateDir, c.Name)

	// Without --reseal and without a terminal: the honest exit-78 state is left, with the instruction.
	data := newData(t)
	code, o, e := runState(t, testPass+"\n", "restore", "--data", data, "--yes", arch)
	if code != 0 || !strings.Contains(o, "admin rekey-master --resume") || !strings.Contains(o, "Not re-sealed") {
		t.Fatalf("%d %s %s", code, o, e)
	}
	// With --reseal.
	data2 := newData(t)
	code, o, e = runState(t, testPass+"\n", "restore", "--data", data2, "--yes", "--reseal", arch)
	if code != 0 || !strings.Contains(o, "Re-sealed") {
		t.Fatalf("%d %s %s", code, o, e)
	}
	key, _ := os.ReadFile(secretbox.KeyPath(data2))
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	st2, err := store.Open(context.Background(), data2)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	var ct []byte
	if err := st2.R.QueryRow(`SELECT secret FROM registries`).Scan(&ct); err != nil {
		t.Fatal(err)
	}
	if pt, err := box.Open("registries/ghcr.io/secret", ct); err != nil || string(pt) != "registry-password-sentinel" {
		t.Fatalf("%q %v", pt, err)
	}
}

func TestDoctorListsRetiredKeysAndNeverPrintsThem(t *testing.T) {
	data := rekeyData(t)
	var out bytes.Buffer
	doctorKeyNotes(data, &out)
	if out.Len() != 0 {
		t.Fatalf("a normal key setup printed %q", out.String())
	}
	var o, e bytes.Buffer
	if code := adminRekey([]string{"--data", data, "--yes"}, strings.NewReader(""), false, os.Geteuid(), &o, &e); code != 0 {
		t.Fatalf("%s %s", o.String(), e.String())
	}
	ids, _ := secretbox.ListRetired(data)
	doctorKeyNotes(data, &out)
	if len(ids) != 1 || !strings.Contains(out.String(), "retired key "+ids[0]) || !strings.Contains(out.String(), "enrolled again") {
		t.Fatalf("%q", out.String())
	}
	key, _ := os.ReadFile(secretbox.KeyPath(data))
	if strings.Contains(out.String(), string(key)) {
		t.Fatal("key bytes")
	}
}
