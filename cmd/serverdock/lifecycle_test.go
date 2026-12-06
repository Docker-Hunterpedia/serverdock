package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/sdnotify/sdnotifytest"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

type lifeEnv struct {
	dir string
	st  *store.Store
	inv *actions.SystemInvoker
	log *slog.Logger
	buf *bytes.Buffer
}

func newLifeEnv(t *testing.T) *lifeEnv {
	t.Helper()
	dir := newData(t)
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	buf := &bytes.Buffer{}
	log := slog.New(slog.NewTextHandler(buf, nil))
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, log)
	registerLifecycleAction(reg, st)
	return &lifeEnv{dir: dir, st: st, inv: reg.SystemInvoker(), log: log, buf: buf}
}

func (e *lifeEnv) write(t *testing.T, doc any) {
	t.Helper()
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.dir, lifecycleFileName), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (e *lifeEnv) rows(t *testing.T) int {
	t.Helper()
	var n int
	if err := e.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = ? AND phase = 'outcome' AND result = 'ok'`, lifecycleAction).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func ev(id byte, kind, from, to string) lifecycleEvent {
	return lifecycleEvent{ID: fmt.Sprintf("%032x", id), Kind: kind, From: from, To: to, Schema: 7, Time: "2026-12-06T10:00:00Z"}
}

func TestLifecycleEventsRecordedOnlyForOwnVersion(t *testing.T) {
	e := newLifeEnv(t)
	e.write(t, lifecycleDoc{Format: 1, Dropped: 3, Events: []lifecycleEvent{
		ev(1, "install", "unknown", "0.2.0"),
		ev(2, "upgrade", "0.1.0", "0.3.0"), // a failed or pending upgrade to another version
		ev(3, "repair", "0.2.0", "0.2.0"),
	}})
	recordLifecycle(context.Background(), e.dir, "0.2.0", e.st, e.inv, e.log)
	if n := e.rows(t); n != 2 {
		t.Fatalf("%d audit rows, want 2 (the events whose to is 0.2.0)", n)
	}
	doc, ok := readLifecycle(e.dir, e.log)
	if !ok || len(doc.Events) != 1 || doc.Events[0].To != "0.3.0" || doc.Dropped != 3 || doc.Format != 1 {
		t.Fatalf("the file should keep only the other version's event and the dropped count: %+v", doc)
	}
	// The row carries what happened and nothing free-form.
	var args string
	if err := e.st.R.QueryRow(`SELECT args_json FROM audit_log WHERE action = ? AND phase = 'intent' ORDER BY id LIMIT 1`, lifecycleAction).Scan(&args); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(args, `"kind":"install"`) || !strings.Contains(args, `"to":"0.2.0"`) {
		t.Errorf("audit arguments: %s", args)
	}
	// Starting the matching version later records the rest and removes the file.
	recordLifecycle(context.Background(), e.dir, "0.3.0", e.st, e.inv, e.log)
	if n := e.rows(t); n != 3 {
		t.Fatalf("%d rows after the 0.3.0 start, want 3", n)
	}
	if _, err := os.Stat(filepath.Join(e.dir, lifecycleFileName)); !os.IsNotExist(err) {
		t.Errorf("an empty lifecycle.json should be removed: %v", err)
	}
}

func TestLifecycleAuditIdempotentOnEventID(t *testing.T) {
	e := newLifeEnv(t)
	doc := lifecycleDoc{Format: 1, Events: []lifecycleEvent{ev(9, "upgrade", "0.1.0", "0.2.0")}}
	e.write(t, doc)
	recordLifecycle(context.Background(), e.dir, "0.2.0", e.st, e.inv, e.log)
	// A crash before the file was cleaned: the same event is still there at the next start.
	e.write(t, doc)
	recordLifecycle(context.Background(), e.dir, "0.2.0", e.st, e.inv, e.log)
	if n := e.rows(t); n != 1 {
		t.Fatalf("%d rows for one event id, want 1", n)
	}
	if _, err := os.Stat(filepath.Join(e.dir, lifecycleFileName)); !os.IsNotExist(err) {
		t.Error("the already-recorded event should still be removed from the file")
	}
}

func TestLifecycleHigherFormatKept(t *testing.T) {
	e := newLifeEnv(t)
	raw := `{"format":2,"future":{"x":1},"dropped":0,"events":[` +
		`{"id":"` + fmt.Sprintf("%032x", 5) + `","kind":"install","from":"unknown","to":"0.2.0","schema":7,"time":"2026-12-06T10:00:00Z","new_field":"y"}]}`
	path := filepath.Join(e.dir, lifecycleFileName)
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	recordLifecycle(context.Background(), e.dir, "0.2.0", e.st, e.inv, e.log)
	if n := e.rows(t); n != 1 {
		t.Fatalf("a newer format is read as far as understood: %d rows", n)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != raw {
		t.Fatalf("a newer format must never be rewritten: %q %v", got, err)
	}
	if !strings.Contains(e.buf.String(), "newer format") {
		t.Errorf("it should be logged: %s", e.buf.String())
	}
}

func TestMalformedLifecycleRenamedStartContinues(t *testing.T) {
	for name, content := range map[string]string{
		"not json":  "{{{",
		"no format": `{"events":[]}`,
		"too large": `{"format":1,"events":[],"pad":"` + strings.Repeat("x", lifecycleMaxBytes) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			data := newData(t)
			path := filepath.Join(data, lifecycleFileName)
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			sock := sdnotifytest.New(t)
			cfg := serverConfig{Data: data, ControlSocket: shortSock(t)}
			r := startNotified(t, cfg, sock)
			if _, ok := sock.WaitFor("READY=1", 20*time.Second); !ok {
				t.Fatal("a malformed lifecycle.json blocked the start")
			}
			_ = r.stop(t)
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("lifecycle.json should have been renamed: %v", err)
			}
			if b, err := os.ReadFile(path + ".bad"); err != nil || string(b) != content {
				t.Errorf("lifecycle.json.bad: %v", err)
			}
		})
	}
}

// A symlink in place of the file is never followed.
func TestLifecycleSymlinkNotFollowed(t *testing.T) {
	e := newLifeEnv(t)
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte(`{"format":1,"events":[]}`), 0o600)
	if err := os.Symlink(secret, filepath.Join(e.dir, lifecycleFileName)); err != nil {
		t.Fatal(err)
	}
	if _, ok := readLifecycle(e.dir, e.log); ok {
		t.Fatal("a symlink was followed")
	}
}

func FuzzLifecycleEvent(f *testing.F) {
	good := `{"format":1,"dropped":0,"events":[{"id":"` + fmt.Sprintf("%032x", 1) + `","kind":"upgrade","from":"0.1.0","to":"0.2.0","schema":6,"time":"2026-12-06T10:00:00Z","skip_checks":["os"],"allow_below_floor":true}]}`
	for _, s := range []string{good, "", "{}", `{"format":1}`, `{"format":9,"events":[1,"a",null,{}]}`, `{"format":1,"events":[{"id":"x"}]}`, strings.Repeat("[", 100)} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		doc, _, err := parseLifecycle(b)
		if err != nil {
			return
		}
		for _, e := range doc.Events {
			if verr := e.validate(); verr != nil {
				t.Fatalf("an accepted event does not validate: %v: %+v", verr, e)
			}
			// What reaches the audit log has a fixed, small alphabet.
			in := lifecycleIn{ID: e.ID, Kind: e.Kind, From: e.From, To: e.To, Schema: e.Schema, At: e.Time, SkipChecks: e.SkipChecks}
			if verr := in.Validate(); verr != nil {
				t.Fatal(verr)
			}
		}
	})
}

var _ = io.Discard
