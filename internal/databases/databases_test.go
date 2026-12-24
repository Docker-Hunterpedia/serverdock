package databases

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

type nopProxy struct{}

func (nopProxy) ProxyApply(context.Context, []agentops.Route, bool) (agentops.ApplyResult, error) {
	return agentops.ApplyResult{}, nil
}

type hostFacts struct{}

func (hostFacts) Facts(context.Context) (dockerapi.HostFacts, error) {
	return dockerapi.HostFacts{Version: "29.9.3", MemTotal: 4 << 30, NCPU: 4}, nil
}

type rig struct {
	t   *testing.T
	st  *store.Store
	reg *actions.Registry
}

func newRig(t *testing.T, host ...func() Host) *rig {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, log)
	box, _ := secretbox.New(bytes.Repeat([]byte{3}, 32))
	sched, err := jobs.NewScheduler(jobs.Config{Store: jobs.NewStore(st, nil), Run: func(context.Context, jobs.Job) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	deploy.RegisterServiceActions(reg, deploy.ServiceDeps{DB: st, Routes: deploy.NewRoutes(st, nopProxy{}, log), Box: box, Jobs: sched, Host: hostFacts{}, Log: log})
	deploy.RegisterEnvActions(reg, deploy.EnvDeps{DB: st, Box: box, Log: log})
	// A server with room for every engine, unless the test says otherwise.
	if len(host) == 0 {
		host = []func() Host{func() Host { return server(8000, "6.18.0", newCPU) }}
	}
	Register(reg, Deps{DB: st, Registry: reg, Host: host[0]})
	return &rig{t: t, st: st, reg: reg}
}

func (g *rig) call(a actions.Actor, name string, in any) (any, error) {
	g.t.Helper()
	raw, _ := json.Marshal(in)
	res, err := g.reg.Invoke(context.Background(), a, name, raw, actions.Options{})
	return res.Out, err
}

var admin = func() actions.Actor {
	return actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
}

func TestCreateEachEngine(t *testing.T) {
	g := newRig(t)
	for _, e := range []string{Postgres, MySQL, Redis} {
		out, err := g.call(admin(), "databases.create", map[string]any{"project": "shop", "name": e + "db", "engine": e, "deploy": true})
		if err != nil {
			t.Fatalf("%s: %v", e, err)
		}
		co := out.(CreateOut)
		if co.Job == 0 || co.Database.Engine != e || strings.Contains(co.Database.URL, "password>") == false {
			t.Fatalf("%s: %+v", e, co)
		}
		so, err := g.call(admin(), "services.get", map[string]any{"service": "shop/" + e + "db"})
		if err != nil {
			t.Fatal(err)
		}
		s := so.(deploy.ServiceOut)
		tpl := templates[e]
		if s.ImageRef != tpl.Image || s.Strategy != "stop_first" || s.PublicPort != nil || !s.NoNewPrivileges || len(s.Volumes) != 1 {
			t.Fatalf("%s: %+v", e, s)
		}
		env, _ := g.call(admin(), "services.env_get", map[string]any{"service": "shop/" + e + "db"})
		for _, v := range env.(deploy.EnvGetOut).Vars {
			if v.Name == tpl.PassVar && (!v.Secret || v.Value != nil) {
				t.Fatalf("%s: the password is not a hidden secret: %+v", e, v)
			}
		}
	}
	if strings.Join(templates[Redis].Command, " ") != "redis-server --requirepass $(REDIS_PASSWORD) --appendonly no" {
		t.Fatal("redis command")
	}
	lo, err := g.call(actions.TokenActor("r", actions.RoleAdmin, actions.ScopeRead), "databases.list", map[string]any{})
	if err != nil || len(lo.(ListOut).Databases) != 3 {
		t.Fatalf("%v %+v", err, lo)
	}
	// No generated password reaches the audit log: reveal each one and look for it.
	var args string
	g.st.R.QueryRow(`SELECT group_concat(args_json, '|') FROM audit_log`).Scan(&args)
	for _, e := range []string{Postgres, MySQL, Redis} {
		out, err := g.call(admin(), "services.env_reveal", map[string]any{"service": "shop/" + e + "db", "name": templates[e].PassVar})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(out)
		var r struct{ Value string }
		json.Unmarshal(raw, &r)
		if len(r.Value) != 32 || strings.Contains(args, r.Value) {
			t.Fatalf("%s: password %d chars, in audit: %v", e, len(r.Value), strings.Contains(args, r.Value))
		}
	}
}

func TestCreatePolicyAndValidation(t *testing.T) {
	g := newRig(t)
	if _, err := g.call(actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin), "databases.create", map[string]any{"project": "p", "name": "db", "engine": "postgres"}); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("token: %v", err)
	}
	for _, in := range []map[string]any{
		{"project": "p", "name": "db", "engine": "mongo"},
		{"project": "p", "name": "db", "engine": "redis", "db_name": "x"},
		{"project": "p", "name": "db", "engine": "postgres", "db_name": "Bad-Name"},
	} {
		if _, err := g.call(admin(), "databases.create", in); !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("%v: %v", in, err)
		}
	}
	// A name that is taken is refused before anything is created.
	if _, err := g.call(admin(), "databases.create", map[string]any{"project": "p", "name": "db", "engine": "postgres"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.call(admin(), "databases.create", map[string]any{"project": "p", "name": "db", "engine": "mysql"}); err == nil {
		t.Fatal("a duplicate was created")
	}
	i, err := LookupRef(context.Background(), g.st.R, "p/db")
	if err != nil || i.Engine != Postgres || i.DBName != "app" || i.User != "app" || i.TZ != "UTC" || i.Keep != 7 {
		t.Fatalf("%+v %v", i, err)
	}
}

func TestListLastBackupAt(t *testing.T) {
	g := newRig(t)
	for _, n := range []string{"a", "b"} {
		if _, err := g.call(admin(), "databases.create", map[string]any{"project": "shop", "name": n, "engine": Postgres}); err != nil {
			t.Fatal(err)
		}
	}
	var ida int64
	g.st.R.QueryRow(`SELECT service_id FROM databases x JOIN services s ON s.id = x.service_id WHERE s.name = 'a'`).Scan(&ida)
	n := 0
	ins := func(state, fin string) {
		n++
		var f any
		if fin != "" {
			f = fin
		}
		if err := g.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO backups (service_id, service_ref, engine, kind, state, object_key, started_at, finished_at) VALUES (?, 'shop/a', 'postgres', 'manual', ?, ?, '2026-12-01T00:00:00.000Z', ?)`,
				ida, state, fmt.Sprintf("k%d", n), f)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	ins("verified", "2026-12-08T10:04:00.000Z")
	ins("verified", "2026-12-05T10:04:00.000Z")
	ins("failed", "2026-12-10T10:04:00.000Z") // newer, but failed
	ins("running", "")
	ins("deleted", "2026-12-11T10:04:00.000Z")
	out, err := g.call(actions.TokenActor("r", actions.RoleAdmin, actions.ScopeRead), "databases.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	dbs := out.(ListOut).Databases
	if len(dbs) != 2 || dbs[0].LastBackupAt != "2026-12-08T10:04:00.000Z" || dbs[1].LastBackupAt != "" {
		t.Fatalf("%s", raw)
	}
	if strings.Count(string(raw), "last_backup_at") != 1 {
		t.Fatalf("a database with no backup must have no key: %s", raw)
	}
	// The one grouped query uses the backups_service index.
	rows, err := g.st.R.Query(`EXPLAIN QUERY PLAN ` + lastBackupsSQL)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan string
	for rows.Next() {
		var a, b, c int
		var d string
		rows.Scan(&a, &b, &c, &d)
		plan += d + "\n"
	}
	t.Logf("plan: %s", plan)
	if !strings.Contains(plan, "backups_service") {
		t.Fatalf("the query does not use backups_service:\n%s", plan)
	}
}

// projects.clone gives every database new passwords, by the names it knows.
func TestDeployKnowsThePasswordVariables(t *testing.T) {
	for engine, tpl := range templates {
		got := deploy.DatabasePasswords(engine)
		want := []string{tpl.PassVar}
		if tpl.RootVar != "" {
			want = append(want, tpl.RootVar)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: deploy.DatabasePasswords = %v, the template has %v", engine, got, want)
		}
	}
}

// The way back comes with what a person reads before taking it.
func TestListSaysWhatAnUndoBringsBack(t *testing.T) {
	g := newRig(t)
	if _, err := g.call(admin(), "databases.create", map[string]any{"project": "shop", "name": "pg", "engine": Postgres, "deploy": true}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE databases SET engine_version = '18'`,
		`INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, engine_version, created_at, since) SELECT service_id, 'data', '', 'kept', 'upgrade', '/x', '17', 'x', 'x' FROM databases`,
		`INSERT INTO volume_switches(service_id, volume, reason, from_part, to_part, from_target, to_target, from_image, to_image, from_version, to_version, deploy_id, created_at)
			SELECT service_id, 'data', 'upgrade', '', '0a1b2c3d', '/x', '/y', 'a', 'b', '17', '18', (SELECT max(id) FROM deploys), '2026-01-03T10:00:00.000Z' FROM databases`,
	} {
		if _, err := g.st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	out, err := g.call(admin(), "databases.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	d := out.(ListOut).Databases[0]
	if d.UndoTo != "17" || !slices.Equal(d.UndoNotes, deploy.SwitchNotes(Postgres, d.UndoSince, "18", "17")) || !strings.Contains(d.UndoNotes[0], "since 2026-01-03") {
		t.Fatalf("%+v", d)
	}
}

// After a reload the list still says that an upgrade goes on and which deploy it is, offers
// nothing else meanwhile, and says when the last try of the next version did not pass.
func TestListShowsARunningUpgradeAndAFailedTry(t *testing.T) {
	g := newRig(t)
	if _, err := g.call(admin(), "databases.create", map[string]any{"project": "shop", "name": "pg", "engine": Postgres, "deploy": true}); err != nil {
		t.Fatal(err)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := g.st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	list := func() Out {
		t.Helper()
		out, err := g.call(admin(), "databases.list", map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		return out.(ListOut).Databases[0]
	}
	exec(`UPDATE databases SET engine_version = '17'`)
	exec(`INSERT INTO restore_tests(service_id, state, started_at, finished_at, detail, engine_version) SELECT service_id, 'failed', 'x', 'y', 'it did not load', '18' FROM databases`)
	if d := list(); d.UpgradeTo != "18" || d.Upgrade != nil || d.TryFailed == nil || *d.TryFailed != (FailedTry{Version: "18", State: "failed", Detail: "it did not load", FinishedAt: "y"}) {
		t.Fatalf("%+v %+v", d, d.TryFailed)
	}
	exec(`UPDATE restore_tests SET state = 'passed'`)
	if d := list(); d.TryFailed != nil {
		t.Fatalf("%+v", d.TryFailed)
	}
	exec(`INSERT INTO jobs(id, kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
		VALUES (500, 'data_deploy', 'service:x', 'queued', 'user', '1', '{}', 'x', '{}', 'x', 60, 'x')`)
	exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, job_id)
		SELECT service_id, 9, kind, json_set(snapshot_json, '$.switch', json('{"reason":"upgrade","volume":"data","from_version":"17","to_version":"18"}')), 'queued', actor_kind, actor_id, created_at, 500
		FROM deploys ORDER BY id DESC LIMIT 1`)
	for state, want := range map[string]string{"queued": "waiting", "running": "running"} {
		exec(`UPDATE jobs SET state = '` + state + `' WHERE id = 500`)
		if d := list(); d.UpgradeTo != "" || d.Upgrade == nil || *d.Upgrade != (RunningUpgrade{Kind: "upgrade", State: want, Version: "18", Deploy: 9}) {
			t.Fatalf("%+v %+v", d, d.Upgrade)
		}
	}
	exec(`UPDATE jobs SET state = 'succeeded' WHERE id = 500`)
	if d := list(); d.Upgrade != nil {
		t.Fatalf("%+v", d.Upgrade)
	}
}

// A volume that is being removed, or was half filled, is no way back: the list offers what
// upgrade_undo takes.
func TestListOffersNoUndoToAVolumeThatIsGoing(t *testing.T) {
	g := newRig(t)
	if _, err := g.call(admin(), "databases.create", map[string]any{"project": "shop", "name": "pg", "engine": Postgres, "deploy": true}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE databases SET engine_version = '18'`,
		`INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, engine_version, created_at, since) SELECT service_id, 'data', '', 'kept', 'upgrade', '/x', '17', 'x', 'x' FROM databases`,
		`INSERT INTO volume_switches(service_id, volume, reason, from_part, to_part, from_target, to_target, from_image, to_image, from_version, to_version, deploy_id, created_at)
			SELECT service_id, 'data', 'upgrade', '', '0a1b2c3d', '/x', '/y', 'a', 'b', '17', '18', (SELECT max(id) FROM deploys), '2026-01-03T10:00:00.000Z' FROM databases`,
	} {
		if _, err := g.st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for _, mark := range []string{store.VolumeBeingRemoved, store.VolumeWasFilling} {
		if _, err := g.st.W.Exec(`UPDATE spare_volumes SET error = ?`, mark); err != nil {
			t.Fatal(err)
		}
		out, err := g.call(admin(), "databases.list", map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		if d := out.(ListOut).Databases[0]; d.UndoTo != "" {
			t.Error(mark, d.UndoTo)
		}
	}
}
