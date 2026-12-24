package databases

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// Every service action that changes something has a decision: a new one fails here until it
// has one in poolerRules. The list is the API description's, which has every registered action.
func TestEveryServiceActionIsDecidedForAPooler(t *testing.T) {
	raw, err := os.ReadFile("../../docs/api/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]struct {
			Post *struct {
				Risk string `json:"x-sd-risk"`
			} `json:"post"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for path, item := range doc.Paths {
		name, ok := strings.CutPrefix(path, "/api/v1/actions/")
		if !ok || !strings.HasPrefix(name, "services.") || item.Post == nil || item.Post.Risk == actions.RiskRead.String() {
			continue
		}
		seen++
		if poolerRules[name] == 0 {
			t.Errorf("%s: decide in pooler_guard.go whether it may change a database's pooler", name)
		}
	}
	if seen < 25 {
		t.Errorf("only %d service actions found", seen)
	}
}

func TestPoolerIsChangedByItsCardOnly(t *testing.T) {
	g := newPoolRig(t)
	g.set(t, map[string]any{"service": "shop/db"})
	admins := map[string]actions.Actor{"user": admin(), "token": actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin)}
	for name, in := range map[string]map[string]any{
		"services.set_source":  {"service": "shop/db-pool", "image_ref": "nginx:1"},
		"services.set_command": {"service": "shop/db-pool", "command": []string{"sleep", "1"}},
		"services.env_set":     {"service": "shop/db-pool", "base_version": 0, "vars": []any{}},
		"services.set_volumes": {"service": "shop/db-pool", "volumes": []any{}},
		"services.files_set":   {"service": "shop/db-pool", "base_version": 1, "files": []any{}},
		"services.update":      {"service": "shop/db-pool", "strategy": "stop_first"},
		"services.promote":     {"from": "shop/web", "to": "shop/db-pool"},
	} {
		if _, ok := g.reg.Lookup(name); !ok {
			continue // not registered in this rig
		}
		for who, a := range admins {
			_, err := g.call(a, name, in)
			if err == nil || !strings.Contains(err.Error(), "Connection pooler card") && !strings.Contains(err.Error(), "denied") {
				t.Errorf("%s by a %s: %v", name, who, err)
			}
		}
	}
	if _, err := g.call(admin(), "services.env_set", map[string]any{"service": "shop/db-pool", "base_version": 0, "vars": []any{}}); err == nil ||
		!strings.Contains(err.Error(), "Connection pooler card") {
		t.Errorf("%v", err)
	}
	// Another service is not touched, and the card still works.
	if _, err := g.call(admin(), "services.set_command", map[string]any{"service": "shop/web", "command": []string{"sleep", "1"}}); err != nil {
		t.Errorf("another service: %v", err)
	}
	g.set(t, map[string]any{"service": "shop/db", "mode": "session"})
	if err := g.p.guard(context.Background(), "services.deploy", nil); err != nil {
		t.Errorf("an allowed action: %v", err)
	}
}

// goLive makes the pooler's newest deploy the live one, as the runner would.
func (g *poolRig) goLive(t *testing.T) {
	t.Helper()
	g.exec(t, `UPDATE services SET active_deploy_id = (SELECT MAX(id) FROM deploys WHERE service_id = services.id) WHERE name = 'db-pool'`)
}

// The password is judged by the live files: a saved file that no deploy runs yet changes
// nothing, and a rolled back pooler shows what it runs.
func TestPasswordStateIsTheRunningPoolers(t *testing.T) {
	g := newPoolRig(t)
	ref := map[string]any{"service": "shop/db"}
	queued := func() {
		t.Helper()
		if _, err := g.call(admin(), "databases.pooler_set", ref); err != nil {
			t.Fatal(err)
		}
	}
	queued()
	if s := g.get(t); s.Password != PasswordMissing || s.Applied {
		t.Fatalf("queued, nothing runs: %+v", s)
	}
	g.goLive(t)
	if s := g.get(t); s.Password != PasswordCurrent || !s.Applied {
		t.Fatalf("%+v", s)
	}
	var first int64
	if err := g.st.R.QueryRow(`SELECT active_deploy_id FROM services WHERE name = 'db-pool'`).Scan(&first); err != nil {
		t.Fatal(err)
	}
	g.pg.password = "a-new-password"
	g.env(t, g.pg.password)
	queued() // the deploy that would carry it is queued, or has failed
	if s := g.get(t); s.Password != PasswordOld || s.Applied || s.Update {
		t.Fatalf("the running pooler has the old one: %+v", s)
	}
	g.goLive(t)
	if s := g.get(t); s.Password != PasswordCurrent {
		t.Fatalf("%+v", s)
	}
	// Rolled back.
	g.exec(t, `UPDATE services SET active_deploy_id = ? WHERE name = 'db-pool'`, first)
	if s := g.get(t); s.Password != PasswordOld {
		t.Errorf("after a rollback: %+v", s)
	}
}

// env replaces the database's password variable.
func (g *poolRig) env(t *testing.T, password string) {
	t.Helper()
	out, err := g.call(admin(), "services.env_get", map[string]any{"service": "shop/db"})
	if err != nil {
		t.Fatal(err)
	}
	version := out.(deploy.EnvGetOut).Version
	vars := []any{map[string]any{"name": "POSTGRES_PASSWORD", "value": password, "secret": true},
		map[string]any{"name": "POSTGRES_USER", "value": "app"}, map[string]any{"name": "POSTGRES_DB", "value": "app"}}
	if _, err := g.call(admin(), "services.env_set", map[string]any{"service": "shop/db", "base_version": version, "vars": vars}); err != nil {
		t.Fatal(err)
	}
}

// After a state restore or an older ServerDock put back, the rows are what they were: a pooler
// of an earlier pinned image is offered the update, and nothing is claimed about a database
// that is not there.
func TestPoolerAfterARestoreOrAnOlderRelease(t *testing.T) {
	g := newPoolRig(t)
	ref := map[string]any{"service": "shop/db"}
	g.set(t, ref)
	g.goLive(t)
	g.exec(t, `UPDATE services SET image_ref = ? WHERE name = 'db-pool'`, "edoburu/pgbouncer:v1.0.0@sha256:"+strings.Repeat("a", 64))
	if s := g.get(t); !s.Update || s.Applied {
		t.Errorf("an earlier image: %+v", s)
	}
	g.set(t, ref)
	g.goLive(t)
	if s := g.get(t); s.Update || !s.Applied {
		t.Errorf("after the update: %+v", s)
	}
	// A restored state: the rows are back, the database's container is not there yet.
	g.pg.down = true
	if s := g.get(t); !s.Present || s.Password != PasswordUnchecked {
		t.Errorf("%+v", s)
	}
	if _, err := g.call(admin(), "databases.pooler_set", ref); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("%v", err)
	}
}

func TestPoolerRefusesPgBouncersOwnName(t *testing.T) {
	g := newPoolRig(t)
	g.exec(t, `UPDATE databases SET db_name = 'pgbouncer'`)
	if _, err := g.call(admin(), "databases.pooler_set", map[string]any{"service": "shop/db"}); err == nil || !strings.Contains(err.Error(), "keeps that name") {
		t.Errorf("%v", err)
	}
}

func TestPoolerHoldersOfThePooledAddress(t *testing.T) {
	g := newPoolRig(t)
	g.set(t, map[string]any{"service": "shop/db"})
	if _, err := g.call(admin(), "services.create", map[string]any{"project": "shop", "name": "api", "image_ref": "nginx:1",
		"env": []any{map[string]any{"name": "PGHOST", "value": "db-pool"}}}); err != nil {
		t.Fatal(err)
	}
	if s := g.get(t); len(s.PooledHolders) != 1 || s.PooledHolders[0] != "shop/api" || len(s.DirectHolders) != 1 {
		t.Errorf("%+v", s)
	}
	res, err := g.reg.Invoke(context.Background(), admin(), "databases.pooler_remove", []byte(`{"service":"shop/db"}`), actions.Options{Confirm: "shop/db"})
	if err != nil || len(res.Out.(PoolerRemoveOut).PooledHolders) != 1 {
		t.Errorf("%+v %v", res.Out, err)
	}
}

// The cap is a third: two poolers run for a moment during an update.
func TestPoolSizeIsAtMostAThirdOfMaxConnections(t *testing.T) {
	g := newPoolRig(t)
	if _, err := g.call(admin(), "databases.pooler_set", map[string]any{"service": "shop/db", "pool_size": 34}); err == nil || !strings.Contains(err.Error(), "a third") {
		t.Errorf("%v", err)
	}
	g.set(t, map[string]any{"service": "shop/db", "pool_size": 33})
}

// What would give the database's secret to another program, or Postgres to the world.
func TestPoolerRefusesAnotherImageAndAPublicPort(t *testing.T) {
	g := newPoolRig(t)
	g.set(t, map[string]any{"service": "shop/db"})
	ctx := context.Background()
	refused := func(name string, in any) bool {
		err := g.p.guard(ctx, name, in)
		return err != nil && strings.Contains(err.Error(), "Connection pooler card")
	}
	for name, in := range map[string]map[string]any{
		"services.deploy":          {"service": "shop/db-pool", "image_ref": "edoburu/pgbouncer:1.15.0"},
		"services.set_public_port": {"service": "shop/db-pool", "port": 6000},
		"services.not_decided_yet": {"service": "shop/db-pool"},
	} {
		if !refused(name, in) {
			t.Errorf("%s is not refused", name)
		}
	}
	for _, name := range []string{"services.deploy", "services.redeploy", "services.run_command"} {
		if err := g.p.guard(ctx, name, map[string]any{"service": "shop/db-pool"}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := g.p.guard(ctx, "services.rollback", map[string]any{"service": "shop/db-pool", "to": 1}); err != nil {
		t.Errorf("rollback: %v", err)
	}
	if _, err := g.call(admin(), "services.deploy", map[string]any{"service": "shop/db-pool", "image_ref": "edoburu/pgbouncer:1.15.0"}); err == nil {
		t.Error("an old image was accepted")
	}
	// A promote brings the exact image only, not another of the same repository.
	number := 0
	live := func(image string) {
		t.Helper()
		number++
		g.exec(t, `INSERT INTO deploys(id, service_id, number, kind, status, snapshot_json, actor_kind, actor_id, created_at)
			SELECT ?, id, ?, 'deploy', 'succeeded', json_object('image_ref', ?), 'user', '1', 'x' FROM services WHERE name = 'web'`, 100+number, number, image)
		g.exec(t, `UPDATE services SET active_deploy_id = ? WHERE name = 'web'`, 100+number)
	}
	in := map[string]any{"from": "shop/web", "to": "shop/db-pool"}
	live("edoburu/pgbouncer:1.15.0")
	if !refused("services.promote", in) {
		t.Error("an older image of the repository was promoted")
	}
	live(PoolerImage)
	if refused("services.promote", in) {
		t.Error("the pinned image is refused")
	}
}

// no-new-privileges comes back with "Update pooler", and chosen limits stay.
func TestPoolerUpdateTurnsNoNewPrivilegesOn(t *testing.T) {
	g := newPoolRig(t)
	ref := map[string]any{"service": "shop/db"}
	g.set(t, ref)
	if _, err := g.call(admin(), "services.set_resources", map[string]any{"service": "shop/db-pool", "memory_mb": 128, "no_new_privileges": false}); err != nil {
		t.Fatal(err)
	}
	g.set(t, ref)
	var memory int
	var on bool
	if err := g.st.R.QueryRow(`SELECT memory_mb, no_new_privileges FROM services WHERE name = 'db-pool'`).Scan(&memory, &on); err != nil {
		t.Fatal(err)
	}
	if !on || memory != 128 {
		t.Errorf("no_new_privileges %v, memory %d", on, memory)
	}
}
