package databases

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// scram is what Postgres stores for a password.
func scram(password, salt string) string {
	salted, _ := pbkdf2.Key(sha256.New, password, []byte(salt), 4096, 32)
	sum := func(msg string) []byte {
		m := hmac.New(sha256.New, salted)
		m.Write([]byte(msg))
		return m.Sum(nil)
	}
	stored := sha256.Sum256(sum("Client Key"))
	b := base64.StdEncoding.EncodeToString
	return "SCRAM-SHA-256$4096:" + b([]byte(salt)) + "$" + b(stored[:]) + ":" + b(sum("Server Key"))
}

// fakePG is a running database: its live password, and the containers the hub lists.
type fakePG struct {
	password, salt string
	service        int64
	down           bool
}

func (f *fakePG) ContainerList(context.Context) (agentops.ListResult, error) {
	if f.down {
		return agentops.ListResult{}, nil
	}
	return agentops.ListResult{Containers: []agentops.ListedContainer{{ID: strings.Repeat("c", 64),
		Labels: agentops.ListedLabels{Service: fmt.Sprint(f.service), Deploy: "1"}}}}, nil
}

func (f *fakePG) ContainerInspect(_ context.Context, id string) (agentops.ContainerState, error) {
	return agentops.ContainerState{ID: id, Owned: true, Running: true}, nil
}

func (f *fakePG) DBCheck(_ context.Context, a agentops.DBCheckArgs) (agentops.DBCheckResult, error) {
	for _, e := range a.Env.Get() {
		if e == "POSTGRES_PASSWORD="+f.password {
			return agentops.DBCheckResult{OK: true, MaxConnections: 100}, nil
		}
	}
	return agentops.DBCheckResult{Detail: "refused"}, nil
}

func (f *fakePG) DBScramSecret(context.Context, agentops.DBScramSecretArgs) (agentops.SCRAMSecret, error) {
	return agentops.SCRAMSecret{Secret: agentops.Hide(scram(f.password, f.salt))}, nil
}

type poolRig struct {
	*rig
	pg  *fakePG
	p   *Pooler
	box *secretbox.Box
}

// newPoolRig has a deployed Postgres database shop/db and an app that holds its address.
func newPoolRig(t *testing.T) *poolRig {
	g := newRig(t)
	box, _ := secretbox.New(bytes.Repeat([]byte{3}, 32))
	for _, c := range []struct {
		name string
		in   map[string]any
	}{
		{"databases.create", map[string]any{"project": "shop", "name": "db", "engine": Postgres}},
		{"services.create", map[string]any{"project": "shop", "name": "web", "image_ref": "nginx:1",
			"env": []any{map[string]any{"name": "DATABASE_URL", "value": "postgres://app:x@db:5432/app", "secret": true}}}},
		{"services.create", map[string]any{"project": "shop", "name": "other", "image_ref": "nginx:1",
			"env": []any{map[string]any{"name": "URL", "value": "http://dbx:1/db", "secret": false}}}},
	} {
		if _, err := g.call(admin(), c.name, c.in); err != nil {
			t.Fatal(err)
		}
	}
	pg := &fakePG{salt: "0123456789abcdef", service: g.id(t, "db")}
	env, _, err := deploy.Current(context.Background(), g.st, box, pg.service)
	if err != nil {
		t.Fatal(err)
	}
	pg.password = env["POSTGRES_PASSWORD"]
	// The database is live: the pooler looks for its running container.
	g.exec(t, `INSERT INTO deploys(id, service_id, number, kind, status, snapshot_json, actor_kind, actor_id, created_at)
		VALUES (1, ?, 1, 'deploy', 'succeeded', '{}', 'user', '1', 'x')`, pg.service)
	g.exec(t, `UPDATE services SET active_deploy_id = 1 WHERE id = ?`, pg.service)
	p := RegisterPooler(g.reg, PoolerDeps{DB: g.st, Box: box, Registry: g.reg, Ops: pg})
	return &poolRig{rig: g, pg: pg, p: p, box: box}
}

func (g *rig) id(t *testing.T, name string) (id int64) {
	t.Helper()
	if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = ?`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (g *rig) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := g.st.W.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

func (g *poolRig) set(t *testing.T, in map[string]any) PoolerSetOut {
	t.Helper()
	out, err := g.call(admin(), "databases.pooler_set", in)
	if err != nil {
		t.Fatal(err)
	}
	g.goLive(t)
	return out.(PoolerSetOut)
}

func (g *poolRig) get(t *testing.T) PoolerInfo {
	t.Helper()
	out, err := g.call(admin(), "databases.pooler_get", map[string]any{"service": "shop/db"})
	if err != nil {
		t.Fatal(err)
	}
	return out.(PoolerInfo)
}

func TestPoolerSetAndState(t *testing.T) {
	g := newPoolRig(t)
	ref := map[string]any{"service": "shop/db"}
	before := g.get(t)
	if before.Present || fmt.Sprint(before.DirectHolders) != "[shop/web]" || before.DirectURL != "postgres://app:<password>@db:5432/app" {
		t.Fatalf("%+v", before)
	}
	out := g.set(t, ref)
	p := out.Pooler
	if out.Job == 0 || !p.Present || p.Pooler != "shop/db-pool" || p.Mode != "transaction" || p.MaxClients != 200 || p.PoolSize != 10 ||
		p.Update || p.Password != PasswordMissing || p.PooledURL != "postgres://app:<password>@db-pool:5432/app" {
		t.Fatalf("%+v", out)
	}
	_, files, err := deploy.Current(context.Background(), g.st, g.box, g.id(t, "db-pool"))
	if err != nil {
		t.Fatal(err)
	}
	ini := files[poolerIniFile]
	if !strings.Contains(ini, "[databases]\napp = host=db port=5432 dbname=app\n\n[pgbouncer]") || strings.Contains(ini, "*") || strings.Contains(ini, "user=") ||
		strings.Contains(ini, "admin_users") {
		t.Errorf("the configuration:\n%s", ini)
	}
	if list := files[deploy.PoolerAuthFile]; list != `"app" "`+scram(g.pg.password, g.pg.salt)+"\"\n" || strings.Contains(list+ini, g.pg.password) {
		t.Error("the userlist is not the secret alone")
	}
	var image string
	var memory int
	if err := g.st.R.QueryRow(`SELECT image_ref, memory_mb FROM services WHERE name = 'db-pool'`).Scan(&image, &memory); err != nil || image != PoolerImage || memory != 64 {
		t.Errorf("%s %d %v", image, memory, err)
	}
	// A setting left out keeps its value; running it again is one pooler.
	g.set(t, map[string]any{"service": "shop/db", "mode": "session", "max_clients": 500, "pool_size": 33})
	if p := g.set(t, ref).Pooler; p.Mode != "session" || p.MaxClients != 500 || p.PoolSize != 33 {
		t.Errorf("%+v", p)
	}

	// The variable changes, then the database: each shows as the old password.
	old := g.pg.password
	g.pg.salt = "fedcba9876543210" // an upgrade: the same password, another secret
	if s := g.get(t); s.Password != PasswordOld {
		t.Errorf("a new secret in the database: %+v", s)
	}
	g.set(t, ref)
	g.pg.password = "changed-in-the-database"
	if _, err := g.call(admin(), "databases.pooler_set", ref); err == nil || !strings.Contains(err.Error(), "does not accept this password yet") {
		t.Errorf("a password the database refuses: %v", err)
	} else if strings.Contains(err.Error(), old) {
		t.Error("the error holds the password")
	}
	if s := g.get(t); s.Password != PasswordOld {
		t.Errorf("%+v", s)
	}
	g.pg.password, g.pg.down = old, true
	if s := g.get(t); s.Password != PasswordUnchecked {
		t.Errorf("a database that is down: %+v", s)
	}

	// No password or secret reaches the audit log.
	var args string
	if err := g.st.R.QueryRow(`SELECT group_concat(args_json, '|') FROM audit_log`).Scan(&args); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(args, old) || strings.Contains(args, "SCRAM-SHA-256$") {
		t.Error("a secret in the audit log")
	}

	res, err := g.reg.Invoke(context.Background(), admin(), "databases.pooler_remove", []byte(`{"service":"shop/db"}`), actions.Options{Confirm: "shop/db"})
	if err != nil || res.Out.(PoolerRemoveOut).Job == 0 || res.Out.(PoolerRemoveOut).Pooler != "shop/db-pool" {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestPoolerRefusals(t *testing.T) {
	g := newPoolRig(t)
	in := map[string]any{"service": "shop/db"}
	with := func(k string, v any) map[string]any { return map[string]any{"service": "shop/db", k: v} }
	for _, bad := range []map[string]any{with("mode", "statement"), with("max_clients", 9), with("max_clients", 2001), with("pool_size", 51), with("pool_size", -1), {"service": "db"}} {
		if _, err := g.call(admin(), "databases.pooler_set", bad); !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("%v: %v", bad, err)
		}
	}
	for name, a := range map[string]actions.Actor{"token": actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin),
		"member": actions.UserActor("2", actions.RoleMember, actions.ScopeWrite, admin().TwoFactorUntil())} {
		if _, err := g.call(a, "databases.pooler_set", in); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	refused := func(what, want string, args map[string]any) {
		t.Helper()
		if _, err := g.call(admin(), "databases.pooler_set", args); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if _, err := g.call(admin(), "databases.create", map[string]any{"project": "shop", "name": "cache", "engine": Redis}); err != nil {
		t.Fatal(err)
	}
	refused("redis", "for Postgres only", map[string]any{"service": "shop/cache"})
	refused("not a database", "not a database", map[string]any{"service": "shop/web"})
	g.pg.down = true
	refused("down", "not running", in)
	g.pg.down = false
	g.exec(t, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('box', 'pending', 'x', 'x')`)
	g.exec(t, `INSERT INTO projects(id, name, server_name, created_at) VALUES (70, 'far', 'box', 'x')`)
	g.exec(t, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at) VALUES (71, 70, 'db', 'x', 'none', 30, 1, 'stop_first', 10, 10, 'x', 'x')`)
	g.exec(t, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (71, 'postgres', 'app', 'app', 'x')`)
	refused("enrolled", "enrolled server", map[string]any{"service": "far/db"})
	if _, err := g.call(admin(), "services.create", map[string]any{"project": "shop", "name": "db-pool", "image_ref": "nginx:1"}); err != nil {
		t.Fatal(err)
	}
	refused("a name in use", "already exists", in)
	var n int
	if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM db_poolers`).Scan(&n); err != nil || n != 0 {
		t.Errorf("a refusal left %d rows %v", n, err)
	}
}

// A service reachable from outside is not one of ours: its port could not be closed once it is a pooler.
func TestPoolerDoesNotAdoptAServiceWithAPortOfItsOwn(t *testing.T) {
	for what, set := range map[string]string{
		"container port": `UPDATE services SET container_port = 6432 WHERE name = 'db-pool'`,
		"public port":    `UPDATE services SET public_port = 18080 WHERE name = 'db-pool'`,
		"domain": `INSERT INTO domains(service_id, name, kind, created_at)
			SELECT id, 'pool.example.com', 'app', 'x' FROM services WHERE name = 'db-pool'`,
	} {
		t.Run(what, func(t *testing.T) {
			g := newPoolRig(t)
			if _, err := g.call(admin(), "services.create", map[string]any{"project": "shop", "name": "db-pool", "image_ref": PoolerImage}); err != nil {
				t.Fatal(err)
			}
			g.exec(t, set)
			if _, err := g.call(admin(), "databases.pooler_set", map[string]any{"service": "shop/db"}); err == nil || !strings.Contains(err.Error(), "already exists") {
				t.Fatalf("adopted: %v", err)
			}
		})
	}
}

// A call that was cut off between the service and its row is finished by the next one.
func TestPoolerAdoptsItsOwnHalfMadeService(t *testing.T) {
	g := newPoolRig(t)
	if _, err := g.call(admin(), "services.create", map[string]any{"project": "shop", "name": "db-pool", "image_ref": PoolerImage}); err != nil {
		t.Fatal(err)
	}
	g.set(t, map[string]any{"service": "shop/db"})
	if p := g.get(t); !p.Present || p.Password != PasswordCurrent {
		t.Fatalf("%+v", p)
	}
}

func TestSecretAndAddressForms(t *testing.T) {
	s := scram("p@ss word", "salt")
	if !matchesSecret(s, "p@ss word") || matchesSecret(s, "other") || matchesSecret("md5abc", "other") || matchesSecret("SCRAM-SHA-256$99999999:aa$bb:cc", "x") {
		t.Error("the verifier")
	}
	if secretOf(userlist("app", s)) != s || secretOf("") != "" {
		t.Error("the userlist")
	}
	for value, want := range map[string]bool{"db": true, "db:5432": true, "postgres://app:x@db:5432/app": true, "postgres://app@db/app": true,
		"host=db user=app": true, "//db?x=1": true, "dbx": false, "postgres://app:x@db-pool:5432/app": false, "http://example.com/db": false, "host=db-pool": false} {
		if holds(value, "db") != want {
			t.Errorf("holds(%q) = %v", value, !want)
		}
	}
}
