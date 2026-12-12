package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// fixedShow answers every program with one systemctl show output.
type fixedShow struct{ out string }

func (f fixedShow) Run(context.Context, string, ...string) ([]byte, error) { return []byte(f.out), nil }

func TestStatusAsRootCreatesNoFile(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.W.Exec(`INSERT INTO jobs (kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at, started_at)
		VALUES ('deploy', 'service:1', 'running', 'user', '1', '{}', '2026-12-07T10:00:00.000Z', '{}', '2026-12-07T10:00:00.000Z', 60, '2026-12-07T10:00:00.000Z', '2026-12-07T10:00:01.000Z')`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	// A lifecycle file the server would rename (not valid JSON): status must leave it alone.
	if err := os.WriteFile(filepath.Join(dir, lifecycleFileName), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	// As root, make the data look like the service user's: another owner, mode 0600.
	if os.Geteuid() == 0 {
		_ = filepath.Walk(dir, func(p string, _ os.FileInfo, err error) error {
			if err == nil {
				_ = os.Chown(p, 54321, 54321)
			}
			return nil
		})
	}
	before := snapshotDir(t, dir)

	env := checks.Env{Mode: checks.ModeDoctor, FS: checks.OSFS{}, Run: fixedShow{"LoadState=loaded\nActiveState=inactive\nSubState=dead\nResult=success\n"},
		Status: statusDatabase, Lifecycle: statusLifecycle, Data: dir, GOOS: "linux", GOARCH: "amd64", Getenv: func(string) string { return "" }}
	var out, errb bytes.Buffer
	code := printStatus(env, true, &out, &errb)
	if code != checks.ExitStopped {
		t.Fatalf("exit %d, want 3\n%s\n%s", code, out.String(), errb.String())
	}
	var doc struct {
		Format int `json:"format"`
		Jobs   struct {
			Known   bool `json:"known"`
			Running int  `json:"running"`
			Stale   bool `json:"stale"`
		} `json:"jobs"`
		Database struct {
			State  string `json:"state"`
			Schema string `json:"schema"`
		} `json:"database"`
		Notes []string `json:"notes"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if doc.Format != 1 || doc.Database.State != "ok" || !doc.Jobs.Known || doc.Jobs.Running != 1 || !doc.Jobs.Stale {
		t.Errorf("%s", out.String())
	}
	if len(doc.Notes) != 1 || !strings.Contains(doc.Notes[0], "not usable") {
		t.Errorf("the bad lifecycle.json was not reported: %v", doc.Notes)
	}
	if after := snapshotDir(t, dir); after != before {
		t.Errorf("status changed the data directory:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	for _, n := range []string{"serverdock.db-wal", "serverdock.db-shm", lifecycleFileName + ".bad"} {
		if _, err := os.Lstat(filepath.Join(dir, n)); err == nil {
			t.Errorf("%s was created", n)
		}
	}
}

func TestStatusReadsLifecycleWithoutChangingIt(t *testing.T) {
	dir := t.TempDir()
	good := `{"format":1,"events":[{"id":"0123456789abcdef0123456789abcdef","kind":"upgrade","from":"0.1.0","to":"0.2.0","schema":6,"time":"2026-12-07T10:00:00Z"}],"dropped":0}`
	if err := os.WriteFile(filepath.Join(dir, lifecycleFileName), []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	ls, err := statusLifecycle(dir)
	if err != nil || len(ls.Events) != 1 || ls.Events[0].To != "0.2.0" || ls.Newer {
		t.Fatalf("%+v %v", ls, err)
	}
	if ls, err := statusLifecycle(t.TempDir()); err != nil || len(ls.Events) != 0 {
		t.Fatalf("a missing file: %+v %v", ls, err)
	}
}

func TestStatusAndFriendsAreInTheCommandTable(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"status", "extra"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "unexpected arguments") {
		t.Errorf("status extra: %d %q", code, errb.String())
	}
	for _, c := range []string{"start", "stop"} {
		errb.Reset()
		if code := run([]string{c, "extra"}, &out, &errb); code != 2 {
			t.Errorf("%s extra: %d", c, code)
		}
	}
	errb.Reset()
	if code := run([]string{"bench", "extra"}, &out, &errb); code != 2 {
		t.Errorf("bench extra: %d", code)
	}
}

func TestStatusAfterACrashSaysTheDatabaseWasNotClosed(t *testing.T) {
	ctx := context.Background()
	live := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(live, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, live)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.W.Exec(`CREATE TABLE crash_t (a INTEGER)`); err != nil {
		t.Fatal(err)
	}
	// A crash image: the files copied while the server still has the database open.
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"serverdock.db", "serverdock.db-wal"} {
		b, err := os.ReadFile(filepath.Join(live, f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if st, err := os.Stat(filepath.Join(dir, "serverdock.db-wal")); err != nil || st.Size() == 0 {
		t.Skip("no unmerged -wal in the copy")
	}
	db, err := statusDatabase(dir, time.Time{})
	if err != nil || !db.Unclean {
		t.Fatalf("%+v %v", db, err)
	}
	env := checks.Env{Mode: checks.ModeDoctor, FS: checks.OSFS{}, Run: fixedShow{out: "LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code\nExecMainStatus=1\n"},
		Status: statusDatabase, Data: dir, GOOS: "linux", GOARCH: "amd64", Getenv: func(string) string { return "" }}
	var out bytes.Buffer
	if code := printStatus(env, false, &out, &out); code != 3 {
		t.Errorf("exit %d", code)
	}
	if !strings.Contains(out.String(), "the last run did not close the database (crash or kill); jobs it was running will be marked interrupted at the next start") || strings.Contains(out.String(), "could not be read") {
		t.Errorf("%s", out.String())
	}
}

func TestReadOnlyOptionsNameTheOwnerOfDataForRoot(t *testing.T) {
	dir := t.TempDir()
	o := readOnlyOptions(dir)
	if os.Geteuid() == 0 {
		if !o.RequireOwner || o.OwnerUID != 0 {
			t.Errorf("%+v", o)
		}
	} else if o.RequireOwner {
		t.Errorf("a non-root caller needs no owner rule: %+v", o)
	}
}

// A queued job whose time has not come (the daily housekeeping right after an install)
// is counted as scheduled, not queued: bench would otherwise call an idle server busy.
func TestStatusCountsFutureJobsAsScheduled(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	ins := `INSERT INTO jobs (kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
		VALUES (?, ?, 'queued', 'system', '', '{}', '2026-12-07T10:00:00.000Z', '{}', ?, 60, '2026-12-07T10:00:00.000Z')`
	if _, err := s.W.Exec(ins, "housekeeping", "install:housekeeping", jobs.FormatTime(time.Now().Add(24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if _, err := s.W.Exec(ins, "deploy", "service:1", "2026-12-07T10:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	db, err := statusDatabase(dir, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if db.Queued != 1 || db.Scheduled != 1 {
		t.Errorf("queued %d, scheduled %d; want 1 and 1", db.Queued, db.Scheduled)
	}
}
