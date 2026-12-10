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
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const goodToken = "Zq7-Xw2_Lm9KpR4tVb8NcY1HdJ5sFg3AeUo6iTxWz0QyB"

func execDB(t *testing.T, data, q string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(data, "serverdock.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(q); err != nil {
		t.Fatal(err)
	}
}

// Every start refusal that no restart can fix exits 78 (the unit's RestartPreventExitStatus).
func TestEveryDeterministicRefusalExits78(t *testing.T) {
	run := func(t *testing.T, cfg serverConfig) error {
		t.Helper()
		cfg.ControlSocket = shortSock(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return runServer(ctx, cfg, quietLog(), nil)
	}
	existing := func(t *testing.T) string { return migratedOnce(t) }
	next := store.Migration{Version: len(store.BuiltinMigrations()) + 1, Name: "9999_next", SQL: `CREATE TABLE step2_next (a INTEGER) STRICT;`}

	cases := []struct {
		name string
		do   func(t *testing.T) error
	}{
		{"database newer than the binary", func(t *testing.T) error {
			d := existing(t)
			execDB(t, d, `INSERT INTO schema_migrations (version, name, sha256, applied_at) VALUES (999, 'x', 'x', 'x')`)
			return run(t, serverConfig{Data: d})
		}},
		{"migration checksum mismatch", func(t *testing.T) error {
			d := existing(t)
			execDB(t, d, `UPDATE schema_migrations SET sha256 = 'edited' WHERE version = 1`)
			return run(t, serverConfig{Data: d})
		}},
		{"gap in the migration history", func(t *testing.T) error {
			d := existing(t)
			execDB(t, d, `DELETE FROM schema_migrations WHERE version = 2`)
			return run(t, serverConfig{Data: d})
		}},
		{"foreign key violation", func(t *testing.T) error {
			d := existing(t)
			bad := store.Migration{Version: next.Version, Name: "9999_fk", SQL: `CREATE TABLE step2_p (id INTEGER PRIMARY KEY) STRICT;
CREATE TABLE step2_c (pid INTEGER NOT NULL REFERENCES step2_p(id)) STRICT; INSERT INTO step2_c VALUES (42);`}
			cfg := serverConfig{Data: d}
			cfg.storeOpts.Migrations = append(store.BuiltinMigrations(), bad)
			return run(t, cfg)
		}},
		{"a migration whose SQL fails for good (bad SQL)", func(t *testing.T) error {
			d := existing(t)
			cfg := serverConfig{Data: d}
			cfg.storeOpts.Migrations = append(store.BuiltinMigrations(), store.Migration{Version: next.Version, Name: "9999_bad", SQL: `CREATE TABLE step2_bad (a INTEGER NOT NULL) STRICT; INSERT INTO step2_bad VALUES (NULL);`})
			return run(t, cfg)
		}},
		{"no space for the pre-migrate backup", func(t *testing.T) error {
			d := existing(t)
			cfg := serverConfig{Data: d}
			cfg.storeOpts.Migrations = append(store.BuiltinMigrations(), next)
			cfg.storeOpts.FreeSpace = func(string) (uint64, error) { return 0, nil }
			return run(t, cfg)
		}},
		{"migration cap", func(t *testing.T) error {
			d := existing(t)
			cfg := serverConfig{Data: d}
			cfg.storeOpts.Migrations = append(store.BuiltinMigrations(), slowMigration())
			cfg.tune = startTuning{MigrationCap: 300 * time.Millisecond, Tail: 200 * time.Millisecond}
			return run(t, cfg)
		}},
		{"refused data directory", func(t *testing.T) error {
			d := t.TempDir()
			if err := os.Chmod(d, 0o755); err != nil {
				t.Fatal(err)
			}
			return run(t, serverConfig{Data: d})
		}},
		{"invalid configuration (agent listener without names)", func(t *testing.T) error {
			return run(t, serverConfig{Data: newData(t), AgentListen: "127.0.0.1:0"})
		}},
		{"bad token in the data directory", func(t *testing.T) error {
			d := newData(t)
			if err := os.WriteFile(filepath.Join(d, "agent.token"), []byte("short\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return run(t, serverConfig{Data: d, AgentListen: "127.0.0.1:0", AgentSANs: []string{"localhost"}})
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.do(t)
			if err == nil {
				t.Fatal("the start was not refused")
			}
			if got := serverExitCode(err); got != exitConfig {
				t.Fatalf("exit %d, want 78: %v", got, err)
			}
		})
	}

	// And the two that happen before runServer: a bad flag and a bad token file.
	for name, args := range map[string][]string{
		"bad flag":            {"--no-such-flag"},
		"stray argument":      {"extra"},
		"bad token file":      {"--agent-token-file", filepath.Join(t.TempDir(), "missing")},
		"bad app subnet flag": {"--app-subnet", "not-a-subnet"},
	} {
		t.Run(name, func(t *testing.T) {
			var errb bytes.Buffer
			if code := serverMain(args, &errb); code != 78 {
				t.Fatalf("exit %d, want 78\n%s", code, errb.String())
			}
		})
	}

	// A missing DATA at boot (its mount may not be up yet) is transient, not a refusal.
	t.Run("a data directory that cannot be created yet is retryable", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		// The parent is a regular file: ENOTDIR is deterministic and stays a refusal ...
		if err := run(t, serverConfig{Data: filepath.Join(blocker, "data")}); serverExitCode(err) != exitConfig {
			t.Fatalf("a path under a regular file: exit %d (%v), want 78", serverExitCode(err), err)
		}
		// ... but a plain I/O error (EIO) is passed on as exit 1.
		if got := serverExitCode(refuseUnlessIO(&os.PathError{Op: "mkdir", Path: "/data", Err: syscall.EIO})); got != 1 {
			t.Fatalf("EIO: exit %d, want 1", got)
		}
		if got := serverExitCode(refuseUnlessIO(&os.PathError{Op: "mkdir", Path: "/data", Err: syscall.ENOSPC})); got != 1 {
			t.Fatalf("ENOSPC: exit %d, want 1", got)
		}
		if got := serverExitCode(refuseUnlessIO(errors.New("data directory x must not be accessible to group or others"))); got != exitConfig {
			t.Fatalf("a validation error: exit %d, want 78", got)
		}
	})

	// A migration that fails for a transient reason (the disk is full: here SQLite's page
	// limit stands in for it) is retried, not refused.
	t.Run("a migration that hits SQLITE_FULL is retryable", func(t *testing.T) {
		d := existing(t)
		cfg := serverConfig{Data: d}
		cfg.storeOpts.Migrations = append(store.BuiltinMigrations(), store.Migration{Version: next.Version, Name: "9999_full", SQL: `PRAGMA max_page_count = 1; CREATE TABLE step2_full (a TEXT) STRICT;
			INSERT INTO step2_full SELECT hex(randomblob(1000)) FROM (WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < 2000) SELECT x FROM c);`})
		// (The insert needs more pages than the free list holds: a rebuilt table, as in
		// migration 0007, leaves free pages that a bare CREATE TABLE would reuse.)
		err := run(t, cfg)
		if err == nil || serverExitCode(err) != 1 {
			t.Fatalf("want exit 1, got %v (%d)", err, serverExitCode(err))
		}
		if !strings.Contains(err.Error(), "full") {
			t.Fatalf("not the disk-full error the test wants: %v", err)
		}
	})

	// A failure a restart may fix stays an ordinary exit 1: another server holds DATA.
	t.Run("a locked data directory is retryable", func(t *testing.T) {
		d := newData(t)
		st, err := store.Open(context.Background(), d)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		err = run(t, serverConfig{Data: d})
		if err == nil || serverExitCode(err) != 1 {
			t.Fatalf("want exit 1, got %v (%d)", err, serverExitCode(err))
		}
	})
}

func TestAgentTokenFileRefusals(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	euid := os.Geteuid()
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(write("real", goodToken+"\n", 0o600), link); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, path string
		euid       int
		want       string
	}{
		{"missing", filepath.Join(dir, "none"), euid, "no such file"},
		{"empty path", "", euid, "empty"},
		{"symbolic link", link, euid, "symbolic link"},
		{"group readable", write("g", goodToken, 0o640), euid, "group or others"},
		{"world readable", write("w", goodToken, 0o604), euid, "group or others"},
		{"another owner", write("o", goodToken, 0o600), euid + 1, "owned by uid"},
		{"directory", dir, euid, "not a regular file"},
		{"fifo", fifo, euid, "not a regular file"},
		{"too large", write("big", strings.Repeat("a", 2000), 0o600), euid, "larger than"},
		{"too short", write("short", "abc\n", 0o600), euid, "too short"},
		{"bad characters", write("chars", strings.Repeat("ab+/", 20), 0o600), euid, "base64url"},
		{"repetitive", write("rep", strings.Repeat("a", 60), 0o600), euid, "repetitive"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tok, err := readAgentTokenFile(c.path, c.euid)
			if err == nil || tok != "" {
				t.Fatalf("accepted: %q %v", tok, err)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %q lacks %q", err, c.want)
			}
			if strings.Contains(err.Error(), goodToken) {
				t.Error("the error contains the token")
			}
		})
	}
	// The good one, with a trailing newline.
	if tok, err := readAgentTokenFile(write("ok", goodToken+"\n", 0o600), euid); err != nil || tok != goodToken {
		t.Fatalf("good file: %q %v", tok, err)
	}
	// File and environment together are refused; the environment alone works with a warning.
	var warned []string
	warn := func(m string) { warned = append(warned, m) }
	if _, err := resolveAgentToken(filepath.Join(dir, "ok"), goodToken, euid, warn); err == nil {
		t.Error("file and SD_AGENT_TOKEN together must be refused")
	}
	if tok, err := resolveAgentToken("", goodToken, euid, warn); err != nil || tok != goodToken || len(warned) != 1 || strings.Contains(warned[0], goodToken) {
		t.Errorf("environment token: %q %v %q", tok, err, warned)
	}
	if tok, err := resolveAgentToken("", "", euid, warn); err != nil || tok != "" {
		t.Errorf("no token: %q %v", tok, err)
	}
	// Through serverMain: a refusal exits 78 and the output never holds the token.
	var errb bytes.Buffer
	if code := serverMain([]string{"--agent-token-file", write("g2", goodToken, 0o644)}, &errb); code != 78 || strings.Contains(errb.String(), goodToken) {
		t.Errorf("exit %d; token in output: %v", code, strings.Contains(errb.String(), goodToken))
	}
}

// The agent takes the same flag (plan 0009 D20).
func TestAgentAcceptsTokenFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(p, []byte(goodToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var errb bytes.Buffer
	cfg, err := parseAgentFlags([]string{"--server", "ws://127.0.0.1:1/agent/connect", "--id", "a1", "--agent-token-file", p}, &errb)
	if err != nil || cfg.TokenFile != p {
		t.Fatalf("%+v %v", cfg, err)
	}
	// A bad file is refused with 78, before anything is dialled.
	if code := agentMain([]string{"--server", "ws://127.0.0.1:1/agent/connect", "--id", "a1", "--agent-token-file", filepath.Join(t.TempDir(), "none")}, &errb); code != 78 {
		t.Fatalf("exit %d\n%s", code, errb.String())
	}
}

func TestNosuidUnknownWhenNoNewPrivs(t *testing.T) {
	const mi = "26 25 0:30 / /srv/safe rw,nosuid,nodev,relatime - tmpfs tmpfs rw\n" + // the service's view: nosuid on everything
		"27 25 0:31 / /home rw,nosuid,relatime - ext4 /dev/sda rw\n" // no nodev even here
	grp := "serverdock:x:1000:serverdock\n"
	w := bindRootWarnings([]string{"/srv/safe/bind"}, strings.NewReader(mi), strings.NewReader(grp), 1000, "serverdock", true)
	if len(w) != 1 || !strings.Contains(w[0], "unknown from inside the service") || !strings.Contains(w[0], "sudo serverdock doctor") {
		t.Fatalf("nosuid must be reported as unknown, not as present: %q", w)
	}
	// nodev is not added by systemd, so a missing nodev is still a warning of its own, and nosuid is not claimed missing.
	w = bindRootWarnings([]string{"/home/bind"}, strings.NewReader(mi), strings.NewReader(grp), 1000, "serverdock", true)
	joined := strings.Join(w, "\n")
	if !strings.Contains(joined, "without nodev") || strings.Contains(joined, "without nosuid") || strings.Contains(joined, "nosuid and nodev") || !strings.Contains(joined, "unknown from inside the service") {
		t.Fatalf("nodev missing, nosuid unknown: %q", w)
	}
	// Without NoNewPrivs the old behaviour holds: nosuid present is silent, absent is a warning.
	if w := bindRootWarnings([]string{"/srv/safe/bind"}, strings.NewReader(mi), strings.NewReader(grp), 1000, "serverdock", false); len(w) != 0 {
		t.Fatalf("%q", w)
	}
	if w := bindRootWarnings([]string{"/home/bind"}, strings.NewReader(mi), strings.NewReader(grp), 1000, "serverdock", false); len(w) != 1 || !strings.Contains(w[0], "without nodev") {
		t.Fatalf("%q", w)
	}
}

func TestParseNoNewPrivs(t *testing.T) {
	for in, want := range map[string]bool{
		"Name:\tserverdock\nNoNewPrivs:\t1\nSeccomp:\t2\n": true,
		"NoNewPrivs:\t0\n":  false,
		"Name:\tx\n":        false,
		"":                  false,
		"XNoNewPrivs:\t1\n": false,
	} {
		if got := parseNoNewPrivs(strings.NewReader(in)); got != want {
			t.Errorf("%q: %v want %v", in, got, want)
		}
	}
}

func TestVersionJSONFields(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"version", "--json"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	var v map[string]any
	if err := json.Unmarshal(out.Bytes(), &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out.String())
	}
	for _, k := range []string{"format", "version", "go", "os", "arch", "ui", "schema", "capabilities"} {
		if _, ok := v[k]; !ok {
			t.Errorf("missing field %q in %s", k, out.String())
		}
	}
	if v["format"] != float64(1) || v["version"] != version || v["schema"] != float64(store.KnownSchema()) || v["schema"].(float64) < 1 {
		t.Errorf("values: %v", v)
	}
	if caps, _ := v["capabilities"].([]any); len(caps) == 0 || caps[0] != "lifecycle-v1" {
		t.Errorf("capabilities: %v", v["capabilities"])
	}
	// The plain form is unchanged; anything else is a usage error.
	out.Reset()
	if code := run([]string{"version"}, &out, &errb); code != 0 || !strings.HasPrefix(out.String(), "serverdock "+version+" ui=") {
		t.Errorf("plain: %d %q", code, out.String())
	}
	if code := run([]string{"version", "extra"}, &out, &errb); code != 2 {
		t.Errorf("extra argument: exit %d", code)
	}
}

// As root against a DATA owned by another user, admin reset and audit verify refuse
// and print the command to run as that user (D14a). The test passes euid 0 for a
// directory owned by the current, non-root user.
func TestAdminResetAsRootPrintsTheSudoCommand(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the data directory would be owned by root")
	}
	data := newData(t)
	var out, errb bytes.Buffer
	code := adminReset([]string{"reset", "--yes", "--data", data}, strings.NewReader(""), false, 0, &out, &errb)
	want := "sudo -u " + currentUserName() + " serverdock admin reset --data " + data
	if code != 1 || !strings.Contains(errb.String(), want) {
		t.Fatalf("exit %d, want the command %q in:\n%s", code, want, errb.String())
	}
	if ents, _ := os.ReadDir(data); len(ents) != 0 {
		t.Fatalf("the refused command wrote into DATA: %v", ents)
	}
}

func TestAuditVerifyAsRootPrintsTheSudoCommand(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the data directory would be owned by root")
	}
	data := newData(t)
	var out, errb bytes.Buffer
	opened := false
	open := func(string, store.ReadOnlyOptions) (*store.ReadOnly, error) {
		opened = true
		return nil, os.ErrNotExist
	}
	code := auditVerifyAs([]string{"verify", "--data", data}, &out, &errb, open, 0)
	want := "sudo -u " + currentUserName() + " serverdock audit verify --data " + data
	if code != 2 || !strings.Contains(errb.String(), want) || opened {
		t.Fatalf("exit %d, opened=%v, want the command %q in:\n%s", code, opened, want, errb.String())
	}
	// As the owner, or as root on a DATA that root owns, nothing is refused.
	errb.Reset()
	if code := auditVerifyAs([]string{"verify", "--data", data}, &out, &errb, open, os.Geteuid()); strings.Contains(errb.String(), "sudo -u") {
		t.Fatalf("the owner was refused: %d %s", code, errb.String())
	}
}
