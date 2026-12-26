package deploy

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// queued is a move that waits for its job, and the new app it made.
func (m *moveRig) queued(t *testing.T) (newID int64) {
	t.Helper()
	if _, err := m.move(); err != nil {
		t.Fatal(err)
	}
	if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves`).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	return newID
}

// What the old app did by itself the new one does after the switch: the addresses that GitHub
// and CI call, deploying on a push, the volumes' schedules and the public port.
func TestSwitchHandsOverWhatStartsByItself(t *testing.T) {
	for name, auto := range map[string]int{"deploys on a push": 1, "does not deploy on a push": 0} {
		t.Run(name, func(t *testing.T) {
			m := newMoveRig(t)
			newID := m.queued(t)
			// Written here, past the guard: the hand-over is judged, not how each row came.
			mustExec(t, m.st, `INSERT INTO webhooks(public_id, service_id, secret, created_at) VALUES ('aaaaaaaaaaaaaaaaaaaaaaaa', ?, x'00', 'x')`, m.old)
			mustExec(t, m.st, `INSERT INTO image_hooks(public_id, service_id, secret, created_at) VALUES ('bbbbbbbbbbbbbbbbbbbbbbbb', ?, x'00', 'x')`, m.old)
			for id, on := range map[int64]int{m.old: auto, newID: 1 - auto} {
				mustExec(t, m.st, `INSERT OR REPLACE INTO git_sources(service_id, kind, repo_url, branch, auto_deploy, created_at, updated_at)
					VALUES (?, 'git', 'https://github.com/acme/app.git', 'main', ?, 'x', 'x')`, id, on)
			}
			mustExec(t, m.st, `INSERT INTO volume_schedules(service_id, volume, schedule_cron, mode, created_at) VALUES (?, 'data', '0 2 * * *', 'stop', 'x'), (?, 'byhand', NULL, 'stop', 'x')`, m.old, m.old)
			mustExec(t, m.st, `UPDATE services SET public_port = 9000 WHERE id = ?`, m.old)
			if err := m.st.WriteTx(context.Background(), func(tx *sql.Tx) error { return handOver(context.Background(), tx, m.old, newID) }); err != nil {
				t.Fatal(err)
			}
			count := func(query string, id int64) (n int) {
				t.Helper()
				if err := m.st.R.QueryRow(query, id).Scan(&n); err != nil {
					t.Fatal(query, err)
				}
				return n
			}
			for _, c := range []struct {
				what, query string
				old, new    int
			}{
				{"the webhook", `SELECT count(*) FROM webhooks WHERE service_id = ?`, 0, 1},
				{"the address for CI", `SELECT count(*) FROM image_hooks WHERE service_id = ?`, 0, 1},
				{"deploying on a push", `SELECT auto_deploy FROM git_sources WHERE service_id = ?`, 0, auto},
				{"the volume's schedule", `SELECT count(*) FROM volume_schedules WHERE service_id = ? AND volume = 'data'`, 0, 1},
				{"a copy made by hand only", `SELECT count(*) FROM volume_schedules WHERE service_id = ? AND volume = 'byhand'`, 1, 0},
				{"the public port", `SELECT ifnull(public_port, 0) FROM services WHERE id = ?`, 0, 9000},
				{"the live version of the old app", `SELECT count(active_deploy_id) FROM services WHERE id = ?`, 0, 0},
			} {
				if old, new := count(c.query, m.old), count(c.query, newID); old != c.old || new != c.new {
					t.Errorf("%s: the old app %d, the new one %d; want %d and %d", c.what, old, new, c.old, c.new)
				}
			}
		})
	}
}

// refusedUntilTicked: moves.move says which tick is missing, and goes on when it is given.
func (m *moveRig) refusedUntilTicked(t *testing.T, server, key string) {
	t.Helper()
	move := func(accept string) error {
		in := m.planned("moves.plan", `{"service":"p/web","server":"`+server+`"`+accept+`}`)
		_, err := m.reg.Invoke(context.Background(), adminActor(), "moves.move", []byte(in), actions.Options{Confirm: "p/web"})
		return err
	}
	for _, accept := range []string{"", `,"accept":["another"]`} {
		if err := move(accept); err == nil || !strings.Contains(err.Error(), `tick "`+key+`" first`) {
			t.Fatal(accept, err)
		}
	}
	var n int
	if err := m.st.R.QueryRow(`SELECT count(*) FROM app_moves`).Scan(&n); err != nil || n != 0 {
		t.Fatal("something was queued without the tick", n, err)
	}
	if err := move(`,"accept":["` + key + `"]`); err != nil {
		t.Fatal(err)
	}
}

// The version of an image that an enrolled server reported is not proven: it is moved only
// when the person has said so.
func TestMoveFromAnEnrolledServerAsksAboutTheImage(t *testing.T) {
	m := newMoveRig(t)
	mustExec(t, m.st, `DROP TRIGGER projects_server_fixed`)
	mustExec(t, m.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, instance_id, created_at, updated_at)
		VALUES ('web3', 'enrolled', '03', '03', 'x', 'x', 'cccccccccccccccc', 'x', 'x')`)
	mustExec(t, m.st, `UPDATE projects SET server_name = 'web3'`)
	m.refusedUntilTicked(t, "web2", tickImage)
}

// Apps of a project find each other by name, which ends at the server: variables that name
// the app, or that the app has and that name another one, are asked about, by name only.
func TestMoveAsksAboutVariablesThatNameAnotherApp(t *testing.T) {
	for name, c := range map[string]struct {
		app, value, says string
	}{
		"the app names one that stays": {"p/web", "http://api:8080/SECRETVALUE", "URL names api, which stays"},
		"one that stays names the app": {"p/api", "http://web:8080/SECRETVALUE", "api's URL names this app"},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMoveRig(t)
			addService(t, m.st, "api")
			RegisterEnvActions(m.reg, EnvDeps{DB: m.st, Box: testBox(t, 1)})
			if _, err := m.invoke(adminActor(), "services.env_set", map[string]any{"service": c.app, "base_version": 0,
				"vars": []map[string]any{{"name": "URL", "value": c.value, "secret": false}}}); err != nil {
				t.Fatal(err)
			}
			m.deployed(t) // a saved change that is not live stops a move
			out := m.plan(t)
			if len(out.Ticks) != 1 || out.Ticks[0].Key != tickSiblings || !strings.Contains(out.Ticks[0].Text, c.says) || strings.Contains(out.Ticks[0].Text, "SECRETVALUE") {
				t.Fatalf("%+v %v", out.Ticks, out.Blocks)
			}
			m.refusedUntilTicked(t, "web2", tickSiblings)
		})
	}
}

// A session still says "admin" after its person was made something else: both ways ask the
// database again, in the transaction that queues the job.
func TestMoveAndGoBackAskAgainWhetherTheyAreStillAdmin(t *testing.T) {
	const demote = `INSERT INTO users(id, username, scope, created_at) VALUES (1, 'alice', 'write', 1)`
	t.Run("move", func(t *testing.T) {
		m := newMoveRig(t)
		mustExec(t, m.st, demote)
		_, err := m.move()
		var denied *actions.DeniedError
		var n int
		if qerr := m.st.R.QueryRow(`SELECT (SELECT count(*) FROM app_moves) + (SELECT count(*) FROM jobs)`).Scan(&n); !errors.As(err, &denied) || qerr != nil || n != 0 {
			t.Fatal(err, n, qerr)
		}
	})
	t.Run("way back", func(t *testing.T) {
		m := newMoveRig(t)
		m.switched(t)
		mustExec(t, m.st, demote)
		_, err := m.back(adminActor(), `{"service":"p-2/web","accept":["server_away"]}`)
		var denied *actions.DeniedError
		var state string
		if qerr := m.st.R.QueryRow(`SELECT state FROM app_moves`).Scan(&state); !errors.As(err, &denied) || qerr != nil || state != "switched" {
			t.Fatal(err, state, qerr)
		}
	})
}
