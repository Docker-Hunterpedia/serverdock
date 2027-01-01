package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Plan 0057: the file of a load goes with its job, however that ended. A job that is
// cancelled while it waits never runs, so only the scheduler's OnDone can tell the loads.
func TestRealServerCancelledLoadJobTakesItsFile(t *testing.T) {
	data := newData(t)
	addrs, stop := startServer(t, serverConfig{Data: data, ControlSocket: shortSock(t), DockerSocket: noDocker(t)})
	defer func() {
		if err := stop(); err != nil {
			t.Error(err)
		}
	}()
	ctx := context.Background()
	seedSession(t, addrs, "sess-a")
	deployAs(t, addrs, "sess-a", "web")
	var service int64
	if err := addrs.db.R.QueryRow(`SELECT id FROM services WHERE name = 'web'`).Scan(&service); err != nil {
		t.Fatal(err)
	}
	for n, kind := range []string{jobs.KindDatabaseLoad, jobs.KindVolumeLoad} {
		// No Docker, so the start gate is closed and the job stays queued.
		job, err := addrs.sched.Enqueue(ctx, jobs.NewJob{Kind: kind, LockKey: jobs.LockKey(service), Actor: jobs.ActorOf(sessionActor("sess-a")), TimeoutS: 60, Payload: []byte(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		id := strings.Repeat(string("ab"[n]), 32)
		if _, err := addrs.db.W.Exec(`INSERT INTO loads(id, service_id, kind, state, name, bytes, created_by, session_id, created_at, job_id)
			VALUES (?, ?, ?, 'running', 'f', 1, '1', 'sess-a', 'x', ?)`, id, service, strings.TrimSuffix(kind, "_load"), job); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(data, "loads", id)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := addrs.sched.Cancel(ctx, job, "a test"); err != nil {
			t.Fatal(err)
		}
		var state string
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if err := addrs.db.R.QueryRow(`SELECT state FROM loads WHERE id = ?`, id).Scan(&state); err != nil {
				t.Fatal(err)
			}
			_, err := os.Stat(file)
			if state == "failed" && os.IsNotExist(err) {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("%s: the load is %q and its file is there: %v", kind, state, err == nil)
			}
		}
	}
}
