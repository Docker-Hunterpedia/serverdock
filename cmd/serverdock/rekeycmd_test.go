package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
	for _, s := range []string{"What this protects", "What it does not protect", "rotate the secrets themselves", "take a new state backup now", "DATA/backups/pre-migrate-*.db"} {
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
	// The outcome row: actor console, the ids of both keys and the number of values; no key bytes.
	var kind, id, result string
	var oargs sql.NullString
	if err := st.R.QueryRow(`SELECT actor_kind, actor_id, result, args_json FROM audit_log WHERE action = ? AND phase = 'outcome'`, actRekeyMaster).Scan(&kind, &id, &result, &oargs); err != nil {
		t.Fatal(err)
	}
	var got rekeyOut
	if err := json.Unmarshal([]byte(oargs.String), &got); err != nil {
		t.Fatalf("outcome args %q: %v", oargs.String, err)
	}
	oldBox, _ := secretbox.New(oldKey)
	if kind != "system" || id != "console" || result != "ok" || got.OldKeyID != oldBox.KeyID() || got.NewKeyID != box.KeyID() || got.Rows < 1 {
		t.Errorf("outcome row: %s/%s %s %+v (old %s, new %s)", kind, id, result, got, oldBox.KeyID(), box.KeyID())
	}
	if strings.Contains(oargs.String, string(newKey)) || strings.Contains(oargs.String, string(oldKey)) {
		t.Error("key bytes in the outcome row")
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
	if !strings.Contains(out.String(), "revoked or replaced") {
		t.Errorf("--resume does not warn about certificates: %s", out.String())
	}
	out.Reset()
	if code := adminRekey([]string{"--data", data, "--yes", "--resume"}, strings.NewReader(""), false, os.Geteuid(), &out, &errb); code != 0 || !strings.Contains(out.String(), "Nothing to resume") || !strings.Contains(out.String(), "revoked or replaced") {
		t.Fatalf("second resume: %d %s", code, out.String())
	}
}

// An archive whose database is from before a re-key (its key files are from after it) lands on
// Recover row 5: `state restore` says so and names `admin rekey-master --resume` (there is no --reseal).
func TestStateRestoreRow5PrintsResume(t *testing.T) {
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

	// A master key that the restore replaces (made after the archive) is kept in keys/retired.
	data := newData(t)
	old := bytes.Repeat([]byte{9}, 32)
	oldBox, _ := secretbox.New(old)
	if err := os.MkdirAll(filepath.Dir(secretbox.KeyPath(data)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretbox.KeyPath(data), old, 0o600); err != nil {
		t.Fatal(err)
	}
	// The restore says what to run; it does not offer to do it, and the note about renewed servers
	// is on this path too.
	code, o, e := runState(t, testPass+"\n", "restore", "--data", data, "--yes", arch)
	if code != 0 || !strings.Contains(o, "admin rekey-master --resume") || !strings.Contains(o, "must be enrolled again") || strings.Contains(o, "Re-seal it now") {
		t.Fatalf("%d %s %s", code, o, e)
	}
	if code, _, _ := runState(t, testPass+"\n", "restore", "--reseal", "--data", data, "--yes", arch); code != 2 {
		t.Fatalf("--reseal still exists: exit %d", code)
	}
	if p, _ := secretbox.RetiredPath(data, oldBox.KeyID()); p == "" {
		t.Fatal("no retired path")
	} else if b, err := os.ReadFile(p); err != nil || !bytes.Equal(b, old) {
		t.Fatalf("the replaced master key was not kept in keys/retired: %v", err)
	}
	if !strings.Contains(o, oldBox.KeyID()) {
		t.Errorf("the output does not name the kept key: %s", o)
	}
	// Then --resume re-seals the restored database.
	var ro, re bytes.Buffer
	if c := adminRekey([]string{"--data", data, "--yes", "--resume"}, strings.NewReader(""), false, os.Geteuid(), &ro, &re); c != 0 {
		t.Fatalf("resume: %d %s %s", c, ro.String(), re.String())
	}
	data2 := data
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

// A failure after the commit, through the command: the database is already re-sealed, and the
// message says where the new key is and not to delete it; the re-run finishes the re-key.
func TestAdminRekeyFailureAfterCommitNamesTheKeyFile(t *testing.T) {
	data := rekeyData(t)
	rekeyHook = func(p string) error {
		if p == "after-commit" {
			return errors.New("simulated trouble")
		}
		return nil
	}
	defer func() { rekeyHook = nil }()
	var out, errb bytes.Buffer
	if code := adminRekey([]string{"--data", data, "--yes"}, strings.NewReader(""), false, os.Geteuid(), &out, &errb); code != 1 {
		t.Fatalf("exit %d: %s %s", code, out.String(), errb.String())
	}
	for _, want := range []string{"is re-sealed with key", "keys/master.key.next holds it", "do not delete it", "finishes the re-key"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("stderr lacks %q: %s", want, errb.String())
		}
	}
	if _, err := os.Stat(secretbox.KeyPath(data) + ".next"); err != nil {
		t.Errorf("master.key.next is gone: %v", err)
	}
	rekeyHook = nil
	out.Reset()
	errb.Reset()
	if code := adminRekey([]string{"--data", data, "--yes"}, strings.NewReader(""), false, os.Geteuid(), &out, &errb); code != 0 || !strings.Contains(out.String(), "has now been finished") {
		t.Fatalf("rerun: %d %s %s", code, out.String(), errb.String())
	}
	// Audited as done, with the ids, not as an error.
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var result, args string
	if err := st.R.QueryRow(`SELECT result, args_json FROM audit_log WHERE action = ? AND phase = 'outcome' ORDER BY id DESC LIMIT 1`, actRekeyMaster).Scan(&result, &args); err != nil {
		t.Fatal(err)
	}
	if result != "ok" || !strings.Contains(args, "finished_earlier_rekey") || !strings.Contains(args, "old_key_id") || !strings.Contains(args, "new_key_id") {
		t.Fatalf("outcome %s %s", result, args)
	}
}
