package main

import (
	"context"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0046: a start settles the interrupted jobs, then holds the apps of a restored state,
// then ends the moves that were cut, and only then starts the scheduler, the boot pass and the
// resync. Each row here ends another way if two of these change places.
func TestStartSettlesMovesInOrder(t *testing.T) {
	data := newData(t)
	sock := shortSock(t)
	start := func() {
		t.Helper()
		_, stop := startServer(t, serverConfig{Data: data, ControlSocket: sock})
		if err := stop(); err != nil {
			t.Fatal(err)
		}
	}
	start() // makes and migrates the database
	seed := func(queries ...string) {
		t.Helper()
		st, err := store.Open(context.Background(), data)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		for _, q := range queries {
			if _, err := st.W.Exec(q); err != nil {
				t.Fatal(q, err)
			}
		}
	}
	read := func(q string) (out string) {
		t.Helper()
		st, err := store.Open(context.Background(), data)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if err := st.R.QueryRow(q).Scan(&out); err != nil {
			t.Fatal(q, err)
		}
		return out
	}
	app := func(id, name string) []string {
		return []string{
			`INSERT INTO projects(id, name, created_at) VALUES (` + id + `, '` + name + `', 'x')`,
			`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
				VALUES (` + id + `, ` + id + `, 'web', 'nginx:1', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`,
		}
	}
	move := func(from, to, state string) string {
		return `INSERT INTO app_moves(mode, from_service_id, from_ref, to_service_id, to_ref, to_server, to_instance, to_cert_serial, state, choices_json, job_id, actor_kind, actor_id, created_at)
			SELECT 'move', ` + from + `, 'a/web', ` + to + `, 'b/web', 'web2', 'bbbb', '02', '` + state + `', '{}', (SELECT max(id) FROM jobs WHERE lock_key = 'service:` + to + `'), 'user', '1', 'x'`
	}
	var rows []string
	for id, name := range map[string]string{"1": "a", "2": "b", "3": "c", "4": "d", "5": "e", "6": "f"} {
		rows = append(rows, app(id, name)...)
	}
	// A deploy of a move that a stop cut, and a way back that a stop cut.
	rows = append(rows, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, attempt, max_attempts, boot_id, started_at, created_at)
		VALUES ('deploy', 'service:2', 'running', 'user', '1', 'x', 'x', '{}', 'x', 60, 1, 1, 'an earlier boot', 'x', 'x')`,
		move("1", "2", "preparing"), move("3", "4", "returning"))
	seed(rows...)
	start()
	if got := read(`SELECT state FROM app_moves WHERE from_service_id = 1`); got != "failed" {
		t.Error("the cut move (interrupted jobs are settled first):", got)
	}
	if got := read(`SELECT state || ': ' || reason FROM app_moves WHERE from_service_id = 3`); got != "switched: Going back did not happen: it was interrupted" {
		t.Error("the cut way back:", got)
	}
	// After a restore the hold comes before the settling: the new app of such a move stays.
	seed(move("5", "6", "preparing"), `INSERT INTO meta(key, value) VALUES ('`+statebackup.RestoredAtKey+`', '2026-12-25T00:00:00.000Z')`)
	start()
	if got := read(`SELECT state || ' ' || ifnull(reason_code, '') FROM app_moves WHERE from_service_id = 5`); got != "failed restored" {
		t.Error("the restored move:", got)
	}
	if got := read(`SELECT count(*) || '' FROM jobs WHERE lock_key = 'service:6'`); got != "0" {
		t.Error("something was queued for the new app of a restored move:", got)
	}
}
