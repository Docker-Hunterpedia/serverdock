package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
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
	if err := st.R.QueryRow(`SELECT value FROM meta WHERE key = 'volumes_restored_at'`).Scan(&v); err != nil || v == "" {
		t.Fatalf("the restore is not marked: %q %v", v, err) // plan 0042: no volume is removed by itself from here on
	}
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

// What cannot be taken back is said before the question, not after the restore.
func TestStateRestoreWarnsBeforeItAsks(t *testing.T) {
	var b bytes.Buffer
	printRestoreWarning("/data", &b)
	before, _, asked := strings.Cut(b.String(), "Type restore to continue: ")
	if !asked {
		t.Fatalf("no question: %q", b.String())
	}
	for _, want := range []string{"/data/backups/pre-restore-", "signs everyone out", "revokes every API token", "People removed after this backup was made can sign in again"} {
		if !strings.Contains(before, want) {
			t.Errorf("%q is not said before the question: %q", want, before)
		}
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
	// dave was removed; he keeps a password here so that only removed_at hides him.
	// erin never finished setting up.
	if _, err := st.W.Exec(`INSERT INTO users(username, password_hash, totp_confirmed_at, scope, removed_at, removed_name, created_at) VALUES
		('bob', 'x', 1, 'write', NULL, NULL, 1), ('alice', 'x', 1, 'admin', NULL, NULL, 1),
		('dave', 'x', 1, 'admin', 5, 'dave', 1), ('erin', NULL, NULL, 'admin', NULL, NULL, 1)`); err != nil {
		t.Fatal(err)
	}
	arch := archiveOf(t, src, st)

	code, got, errs := runState(t, testPass+"\n", "restore", "--data", newData(t), "--yes", arch)
	if code != 0 {
		t.Fatalf("restore: %d %s %s", code, got, errs)
	}
	want := "People who can sign in:\n  alice (administrator)\n  bob (member)\nIf anyone should not be here, remove them in Settings › People right after you start the server.\n"
	if !strings.Contains(got, want) || !strings.Contains(got, "Every API token was revoked") {
		t.Errorf("output %q", got)
	}
}

// archiveOf writes one archive of the open database in src.
func archiveOf(t *testing.T, src string, st *store.Store) string {
	t.Helper()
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

// archiveWith writes an archive of a database at the given schema, after running the
// statements on it.
func archiveWith(t *testing.T, schema int, stmts ...string) string {
	t.Helper()
	src := newData(t)
	st, err := store.OpenWith(context.Background(), src, store.Options{Migrations: store.BuiltinMigrations()[:schema]})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, q := range stmts {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return archiveOf(t, src, st)
}

// A server that was revoked after the archive comes back with it: its unused token
// stops working, and the operator is told how to revoke it before the start. The
// audit row counts what was ended.
func TestStateRestoreTellsAboutServersAndOldSecrets(t *testing.T) {
	arch := archiveWith(t, store.KnownSchema(),
		`INSERT INTO servers(name, state, cert_serial, cert_sha256, enroll_hash, enroll_expires_at, created_at, updated_at) VALUES
			('web-1', 'enrolled', '01', 'aa', x'01', '2999-01-01T00:00:00.000Z', 'x', 'x')`,
		`INSERT INTO servers(name, state, enroll_hash, enroll_expires_at, created_at, updated_at) VALUES ('new-1', 'pending', x'02', '2999-01-01T00:00:00.000Z', 'x', 'x')`,
		`INSERT INTO users(username, password_hash, totp_confirmed_at, scope, created_at) VALUES ('alice', 'x', 1, 'admin', 1)`,
		`INSERT INTO api_tokens(user_id, name, prefix, hash, scope, created_at, expires_at) VALUES (1, 'ci', 'sd_', x'03', 'write', 1, 9999999999)`)
	data := newData(t)
	code, out, errs := runState(t, testPass+"\n", "restore", "--data", data, "--yes", arch)
	if code != 0 {
		t.Fatalf("restore: %d %s %s", code, out, errs)
	}
	for _, want := range []string{
		"password, authenticator, passkeys and recovery codes",
		"webhook secrets", "site logins", "git and registry credentials",
		"Enrolled servers:\n  web-1\n",
		"before starting", "serverdock servers revoke NAME --data " + data,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the output does not say %q: %q", want, out)
		}
	}
	if strings.Contains(out, "new-1") {
		t.Errorf("a server that never enrolled is listed: %q", out)
	}
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var n int
	if err := st.R.QueryRow(`SELECT count(*) FROM servers WHERE enroll_hash IS NOT NULL`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d enrolment tokens left: %v", n, err)
	}
	var args string
	if err := st.R.QueryRow(`SELECT args_json FROM audit_log WHERE action = ? AND phase = 'intent'`, actStateRestored).Scan(&args); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"sessions_ended":0`, `"invitations_deleted":0`, `"tokens_revoked":1`, `"jobs_cancelled":0`, `"enrolments_cleared":2`} {
		if !strings.Contains(args, want) {
			t.Errorf("the audit row lacks %s: %s", want, args)
		}
	}
}

// Tables made by migrations that run after the restore get raised counters too.
func TestStateRestoreRaisesTheCountersOfLaterTables(t *testing.T) {
	arch := archiveWith(t, 20)
	data := newData(t)
	start := time.Now().Unix()
	if code, out, errs := runState(t, testPass+"\n", "restore", "--data", data, "--yes", arch); code != 0 {
		t.Fatalf("restore: %d %s %s", code, out, errs)
	}
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var low string
	if err := st.R.QueryRow(`SELECT ifnull(group_concat(m.name), '') FROM sqlite_master m LEFT JOIN sqlite_sequence s ON s.name = m.name
		WHERE m.type = 'table' AND instr(upper(m.sql), 'AUTOINCREMENT') > 0 AND ifnull(s.seq, 0) < ?`, start).Scan(&low); err != nil || low != "" {
		t.Errorf("low counters: %q %v", low, err)
	}
}

// The copy is migrated before anything is moved, so a migration that fails changes nothing
// (plan 0054 D1 step 3). Before, the restore was done and the server then did not start.
func TestAMigrationThatFailsStopsTheRestore(t *testing.T) {
	// The table migration 0023 makes is already there, so that migration fails.
	arch := archiveWith(t, 22, `CREATE TABLE member_invites (x INTEGER)`)
	data := newData(t)
	code, out, errs := runState(t, testPass+"\n", "restore", "--data", data, "--yes", arch)
	if code != 1 || !strings.Contains(errs, "nothing was changed") || strings.Contains(out, "revoked") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	if _, err := os.Stat(filepath.Join(data, store.FileName)); err == nil {
		t.Error("a database was put in place")
	}
}

// A rehearsal does to its copy what a restore does, so it cannot pass where the
// restore would fail.
func TestStateRehearsalPreparesItsCopy(t *testing.T) {
	arch := archiveWith(t, store.KnownSchema(),
		`INSERT INTO users(username, scope, created_at) VALUES ('alice', 'admin', 1)`,
		`INSERT INTO sessions(id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, ip_key, user_agent)
			VALUES (x'01', 's1', 1, 1, 1, 9999999999, 9999999999, 0, 'ip', 'ua')`,
		// A trigger would be refused before anything is prepared, so the fault is in the data.
		`INSERT INTO projects(name, created_at) VALUES ('shop', 'x')`,
		`UPDATE sqlite_sequence SET seq = 'stop here' WHERE name = 'projects'`)
	code, out, errs := runState(t, testPass+"\n", "restore", "--rehearse", "--data", newData(t), arch)
	if code != 1 || !strings.Contains(out, "stop here") || !strings.Contains(out, "The rehearsal found a problem") {
		t.Errorf("%d %q %q", code, out, errs)
	}
}

// A data directory given as a relative path works.
func TestStateRestoreWithARelativeDataDirectory(t *testing.T) {
	arch := makeArchive(t)
	data := newData(t)
	t.Chdir(filepath.Dir(data))
	for _, args := range [][]string{
		{"restore", "--rehearse", "--data", filepath.Base(data), arch},
		{"restore", "--data", filepath.Base(data), "--yes", arch},
	} {
		if code, out, errs := runState(t, testPass+"\n", args...); code != 0 {
			t.Fatalf("%v: %d %s %s", args, code, out, errs)
		}
	}
}

// Plan 0041: the console and the audit row say that Cloudflare changes are on hold.
func TestStateRestoreSaysThatCloudflareIsOnHold(t *testing.T) {
	src := newData(t)
	st, err := store.Open(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.W.Exec(`INSERT INTO dns_zones(name, cf_zone_id, cf_account_id, state, created_at, updated_at) VALUES ('example.com', 'z', 'a', 'refused', 'x', 'x')`); err != nil {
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
	data := newData(t)
	code, out, errs := runState(t, testPass+"\n", "restore", "--data", data, "--yes", filepath.Join(src, statebackup.StateDir, c.Name))
	if code != 0 || !strings.Contains(out, "Cloudflare changes are on hold") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	if got := dbString(t, data, `SELECT args_json FROM audit_log WHERE action = 'state.restore_recorded' AND phase = 'intent'`); !strings.Contains(got, `"cloudflare_hold":true`) {
		t.Error("the audit row:", got)
	}
}

// A server is stolen, revoked and removed, and a new machine takes its name. An archive
// from before must not let the old certificate in again (security review of 47-F2, B1).
func TestStateRestoreRevokesServersWithOldCertificates(t *testing.T) {
	src := newData(t)
	ctx := context.Background()
	st, err := store.Open(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(src, "pki"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "pki", "ca.crt"), []byte("this hub's authority"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"web1", "web2", "gone", "renewed", "off"} {
		exec(fmt.Sprintf(`INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, enrolled_from, created_at, updated_at)
			VALUES ('%s', 'enrolled', '%d', 'aa', '2999-01-01T00:00:00Z', '2026-11-02T10:00:00Z', '203.0.113.%d', 'x', 'x')`, name, i+1, i+1))
	}
	// The archive saw this one's next certificate being issued, so it accepts that too.
	exec(`UPDATE servers SET next_serial = '40', next_sha256 = 'bb', next_not_after = '2999-01-01T00:00:00Z', next_base_serial = '4', next_issued_at = '2026-12-01T00:00:00Z' WHERE name = 'renewed'`)
	arch := archiveOf(t, src, st)
	exec(`UPDATE servers SET cert_serial = '100' WHERE name = 'web1'`)
	exec(`DELETE FROM servers WHERE name = 'gone'`)
	exec(`UPDATE servers SET cert_serial = '40', next_serial = NULL, next_sha256 = NULL, next_not_after = NULL, next_base_serial = NULL, next_issued_at = NULL WHERE name = 'renewed'`)
	exec(`UPDATE servers SET state = 'revoked', cert_serial = NULL, cert_sha256 = NULL WHERE name = 'off'`)
	_ = st.Close()

	code, out, errs := runState(t, testPass+"\n", "restore", "--data", src, "--yes", arch)
	if code != 0 {
		t.Fatalf("restore: %d %s %s", code, out, errs)
	}
	for _, want := range []string{
		"Revoked by this restore:\n  gone (enrolled 2026-11-02 from 203.0.113.3)\n  off (enrolled 2026-11-02 from 203.0.113.5)\n  web1 (enrolled 2026-11-02 from 203.0.113.1)\n",
		"has to be enrolled again",
		"Enrolled servers:\n  renewed (enrolled 2026-11-02 from 203.0.113.4)\n  web2 (enrolled 2026-11-02 from 203.0.113.2)\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the output does not say %q: %q", want, out)
		}
	}
	back, err := store.Open(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = back.Close() }()
	var args string
	if err := back.R.QueryRow(`SELECT args_json FROM audit_log WHERE action = ? AND phase = 'intent'`, actStateRestored).Scan(&args); err != nil ||
		!strings.Contains(args, `"server_certs_checked":true`) || !strings.Contains(args, `"servers_revoked":["gone","off","web1"]`) {
		t.Errorf("audit row: %v %s", err, args)
	}
	reg := &servers.Registry{DB: back}
	for name, c := range map[string]struct {
		serial string
		ok     bool
	}{"web1": {"1", false}, "gone": {"3", false}, "off": {"5", false}, "web2": {"2", true}, "renewed": {"4", true}} {
		got, err := reg.AuthenticateCert(ctx, name, c.serial, "aa")
		if err != nil || (got.Name != "") != c.ok {
			t.Errorf("%s with certificate %s: %+v %v", name, c.serial, got, err)
		}
	}
}

// Another installation's database says nothing about this one's servers: they come back as
// the archive has them, and the output says what that means.
func TestStateRestoreOnAnotherMachineSaysTheCertificatesAreNotChecked(t *testing.T) {
	arch := archiveWith(t, store.KnownSchema(),
		`INSERT INTO servers(name, state, cert_serial, cert_sha256, created_at, updated_at) VALUES ('web1', 'enrolled', '1', 'aa', 'x', 'x')`)
	data := newData(t)
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	code, out, errs := runState(t, testPass+"\n", "restore", "--data", data, "--yes", arch)
	if code != 0 {
		t.Fatalf("restore: %d %s %s", code, out, errs)
	}
	if strings.Contains(out, "Revoked by this restore") || !strings.Contains(out, "Enrolled servers:\n  web1\n") || !strings.Contains(out, "accepted with its old certificate") {
		t.Errorf("%q", out)
	}
}

// ServerDock itself asks for a second run when a later step fails. The second one finds the
// archive's own copy in place, which says nothing about what is current: it must warn too.
func TestASecondRestoreDoesNotVouchForAnUncheckedOne(t *testing.T) {
	src := newData(t)
	ctx := context.Background()
	st, err := store.Open(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "pki"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "pki", "ca.crt"), []byte("this hub's authority"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.W.Exec(`INSERT INTO servers(name, state, cert_serial, cert_sha256, created_at, updated_at) VALUES ('web1', 'enrolled', '1', 'aa', 'x', 'x')`); err != nil {
		t.Fatal(err)
	}
	arch := archiveOf(t, src, st)
	_ = st.Close()
	data := newData(t)
	for run := 1; run <= 2; run++ {
		code, out, errs := runState(t, testPass+"\n", "restore", "--data", data, "--yes", arch)
		if code != 0 {
			t.Fatalf("run %d: %d %s %s", run, code, out, errs)
		}
		if !strings.Contains(out, "could not be checked:\n  web1\n") || !strings.Contains(out, "accepted with its old certificate") {
			t.Errorf("run %d does not warn: %q", run, out)
		}
	}
	marked := func() (n int) {
		t.Helper()
		ro, err := store.OpenReadOnly(data, store.ReadOnlyOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ro.Close() }()
		if err := ro.DB.QueryRow(`SELECT count(*) FROM meta WHERE key = ?`, statebackup.ServersUncheckedKey).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if marked() != 1 {
		t.Fatal("the restored database is not marked")
	}
	// A first start that fails after the database has opened keeps the mark.
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	failing, cancel := context.WithTimeout(ctx, startWait)
	defer cancel()
	bad := serverConfig{Data: data, ControlSocket: shortSock(t), DebugSocket: filepath.Join(notADir, "d.sock")}
	if err := runServer(failing, bad, quietLog(), nil); err == nil || failing.Err() != nil {
		t.Fatal("the start with an unusable socket did not fail", err)
	}
	if marked() != 1 {
		t.Fatal("a start that failed cleared the mark")
	}
	_, stop := startServer(t, serverConfig{Data: data, ControlSocket: shortSock(t)})
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if marked() != 0 {
		t.Fatal("the first start did not clear the mark")
	}
}

// The same authority beside a new, empty database says nothing about the servers: none is
// revoked, and the restore says that it did not check.
func TestARestoreOverAnotherInstallsDatabaseRevokesNothing(t *testing.T) {
	src := newData(t)
	ctx := context.Background()
	st, err := store.Open(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	ca := func(dir string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, "pki"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "pki", "ca.crt"), []byte("this hub's authority"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ca(src)
	if _, err := st.W.Exec(`INSERT INTO servers(name, state, cert_serial, cert_sha256, created_at, updated_at) VALUES ('web1', 'enrolled', '1', 'aa', 'x', 'x')`); err != nil {
		t.Fatal(err)
	}
	arch := archiveOf(t, src, st)
	_ = st.Close()
	data := newData(t)
	ca(data)
	fresh, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	_ = fresh.Close()
	code, out, errs := runState(t, testPass+"\n", "restore", "--data", data, "--yes", arch)
	if code != 0 {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	if strings.Contains(out, "Revoked by this restore") || !strings.Contains(out, "could not be checked") {
		t.Errorf("%q", out)
	}
}
