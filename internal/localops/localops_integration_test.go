//go:build integration

package localops

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// These run the ops against the real database images, on a network of their own.

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).Output()
	if err != nil {
		t.Fatalf("docker %s: %v", args[0], err)
	}
	return strings.TrimSpace(string(out))
}

type rig struct {
	h         map[string]agent.Handler
	docker    *dockerapi.Client
	container string
	instance  string
}

// start runs one database container with the labels of service 7's deploy 1 and waits until
// ready (a command in it) succeeds.
func start(t *testing.T, image string, env []string, cmd []string, ready ...string) *rig {
	t.Helper()
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	inst := hex.EncodeToString(b)
	net := "sd-te-ops-" + inst[:8]
	docker(t, "network", "create", net)
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", net).Run() })
	args := []string{"run", "-d", "--name", net, "--network", net}
	for _, l := range []string{"serverdock.managed=1", "serverdock.instance=" + inst, "serverdock.project=1", "serverdock.service=7", "serverdock.deploy=1", "serverdock.attempt=1"} {
		args = append(args, "--label", l)
	}
	for _, e := range env {
		args = append(args, "-e", e)
	}
	docker(t, append(append(args, image), cmd...)...)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", net).Run() })
	for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(time.Second) {
		if exec.Command("docker", append([]string{"exec", net}, ready...)...).Run() == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the database did not start")
		}
	}
	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = dockerapi.DefaultSocket
	}
	c := dockerapi.New(sock)
	t.Cleanup(c.Close)
	return &rig{h: Handlers(Deps{Docker: c, TTY: c, Instance: inst}), instance: inst, docker: c, container: docker(t, "inspect", "-f", "{{.Id}}", net)}
}

func (r *rig) check(t *testing.T, engine string, env ...string) (agentops.DBCheckResult, error) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"container": r.container, "service": 7, "engine": engine, "env": env})
	out, err := r.h[agent.OpDBCheck](context.Background(), raw, nil)
	res, _ := out.(agentops.DBCheckResult)
	return res, err
}

func wantRefused(t *testing.T, r agentops.DBCheckResult, err error) {
	t.Helper()
	if err != nil || r.OK || r.Detail != refused {
		t.Errorf("a wrong password: %+v %v", r, err)
	}
}

func contains(t *testing.T, name string, list []string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !slices.ContainsFunc(list, func(s string) bool { return strings.Contains(s, w) }) {
			t.Errorf("%s: %q is missing from %q", name, w, list)
		}
	}
}

func TestIntegrationPostgresCheckAndSecret(t *testing.T) {
	// -h 127.0.0.1: the image's first server, which is stopped again, listens on the socket only.
	r := start(t, "postgres:17.6-alpine", []string{"POSTGRES_USER=app", "POSTGRES_PASSWORD=right-pw", "POSTGRES_DB=app"}, nil,
		"pg_isready", "-h", "127.0.0.1")
	env := func(pw string) []string {
		return []string{"POSTGRES_USER=app", "POSTGRES_PASSWORD=" + pw, "POSTGRES_DB=app"}
	}
	res, err := r.check(t, "postgres", env("right-pw")...)
	if err != nil || !res.OK || res.MaxConnections != 100 {
		t.Fatalf("%+v %v", res, err)
	}
	if n := len(res.Databases) + len(res.Roles) + len(res.Grants) + len(res.Settings) + len(res.Definers) + len(res.Blockers) + len(res.SecurityDefiners); n != 0 {
		t.Errorf("a new database lists %+v", res)
	}
	res, err = r.check(t, "postgres", env("wrong-pw")...)
	wantRefused(t, res, err)

	// The explorer's account (plan 0047), with everything that is made with it, is not listed;
	// the password helper removes it before it sets the password.
	for _, sql := range []string{"CREATE ROLE serverdock_reader LOGIN CONNECTION LIMIT 2", "GRANT pg_read_all_data TO serverdock_reader", "ALTER ROLE serverdock_reader SET search_path = ''"} {
		docker(t, "exec", r.container, "psql", "-U", "app", "-d", "app", "-v", "ON_ERROR_STOP=1", "-c", sql)
	}
	res, err = r.check(t, "postgres", env("right-pw")...)
	if n := len(res.Databases) + len(res.Roles) + len(res.Grants) + len(res.Settings) + len(res.Definers) + len(res.Blockers) + len(res.SecurityDefiners); err != nil || !res.OK || n != 0 {
		t.Errorf("with the reader account it lists %+v %v", res, err)
	}
	// A superuser of that name is not ServerDock's, and is listed.
	docker(t, "exec", r.container, "psql", "-U", "app", "-d", "app", "-c", "ALTER ROLE serverdock_reader SUPERUSER")
	res, err = r.check(t, "postgres", env("right-pw")...)
	if err != nil || !slices.Contains(res.Roles, "serverdock_reader") {
		t.Errorf("a superuser named as the reader is hidden: %+v %v", res, err)
	}
	// The helper's two scripts, in its order. A superuser of that name is left alone.
	helper := func() (string, string) {
		docker(t, "exec", r.container, "sh", "-c", postgresNoLimit+pgRemoveReader)
		docker(t, "exec", r.container, "sh", "-c", postgresSet)
		return docker(t, "exec", r.container, "psql", "-U", "app", "-d", "app", "-Atc", "SELECT count(*) FROM pg_roles WHERE rolname = 'serverdock_reader'"), "the reader account after the password helper's scripts"
	}
	if n, what := helper(); n != "1" {
		t.Errorf("%s, a superuser: %s", what, n)
	}
	docker(t, "exec", r.container, "psql", "-U", "app", "-d", "app", "-v", "ON_ERROR_STOP=1", "-c", "ALTER ROLE serverdock_reader NOSUPERUSER")
	if n, what := helper(); n != "0" {
		t.Errorf("%s: %s", what, n)
	}

	for _, sql := range []string{"CREATE ROLE reader LOGIN", "CREATE DATABASE other", "CREATE TABLE t(a int)", "GRANT SELECT ON t TO reader",
		"ALTER SYSTEM SET work_mem = '5MB'", "ALTER ROLE reader SET statement_timeout = '1s'", "CREATE VIEW v AS SELECT 1", "ALTER VIEW v OWNER TO reader",
		"CREATE FUNCTION adminonly() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1'", "REVOKE EXECUTE ON FUNCTION adminonly() FROM PUBLIC",
		"CREATE FUNCTION lowf() RETURNS int LANGUAGE sql AS 'SELECT 1'", "ALTER FUNCTION lowf() OWNER TO reader",
		"GRANT UPDATE (a) ON t TO PUBLIC", "REVOKE CONNECT ON DATABASE app FROM PUBLIC", "ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO reader",
		"CREATE SCHEMA s2", "GRANT USAGE ON SCHEMA s2 TO reader",
		"ALTER ROLE app SET statement_timeout = '1ms'"} {
		docker(t, "exec", r.container, "psql", "-U", "app", "-d", "app", "-c", sql)
	}
	res, err = r.check(t, "postgres", env("right-pw")...)
	if err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	contains(t, "databases", res.Databases, "other")
	contains(t, "roles", res.Roles, "reader")
	contains(t, "grants", res.Grants, "reader on public.t")
	contains(t, "settings", res.Settings, "server: work_mem", "role reader: statement_timeout")
	contains(t, "definers", res.Definers, "v")
	contains(t, "blockers", res.Blockers, "reader owns function public.lowf(), view public.v")
	contains(t, "security definers", res.SecurityDefiners, "adminonly()")
	contains(t, "restrictions", res.Grants, "PUBLIC may not run public.adminonly()", "PUBLIC on column public.t.a", "PUBLIC may not connect", "default privileges of app in schema public", "reader on schema s2")

	raw, _ := json.Marshal(agentops.DBScramSecretArgs{Container: r.container, Service: 7, User: "app"})
	out, err := r.h[agent.OpDBScramSecret](context.Background(), raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	line, _ := json.Marshal(out)
	var got struct{ Secret string }
	if json.Unmarshal(line, &got) != nil || !strings.HasPrefix(got.Secret, "SCRAM-SHA-256$4096:") {
		t.Errorf("the secret's shape")
	}
	// Another install's agent refuses the container.
	other := Handlers(Deps{Docker: r.docker, Instance: strings.Repeat("0", 32)})
	if _, err := other[agent.OpDBScramSecret](context.Background(), raw, nil); err == nil || !strings.Contains(err.Error(), agent.CodeRefusedUnowned) {
		t.Errorf("another install: %v", err)
	}
}

func TestIntegrationMySQLCheck(t *testing.T) {
	r := start(t, "mysql:8.4.6", []string{"MYSQL_USER=app", "MYSQL_PASSWORD=right-pw", "MYSQL_DATABASE=app", "MYSQL_ROOT_PASSWORD=root-pw"}, nil,
		"mysql", "--protocol=TCP", "-h", "127.0.0.1", "-uroot", "-proot-pw", "-e", "SELECT 1")
	env := func(pw string) []string {
		return []string{"MYSQL_USER=app", "MYSQL_PASSWORD=" + pw, "MYSQL_DATABASE=app", "MYSQL_ROOT_PASSWORD=root-pw"}
	}
	res, err := r.check(t, "mysql", env("right-pw")...)
	if err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	if n := len(res.Databases) + len(res.Roles) + len(res.Grants) + len(res.Settings) + len(res.Definers); n != 0 {
		t.Errorf("a new database lists %+v", res)
	}
	res, err = r.check(t, "mysql", env("wrong-pw")...)
	wantRefused(t, res, err)
	docker(t, "exec", r.container, "mysql", "-uroot", "-proot-pw", "-e", "CREATE USER 'serverdock_reader'@'localhost' IDENTIFIED BY 'x-reader-x'; GRANT SELECT ON `app`.* TO 'serverdock_reader'@'localhost'")
	res, err = r.check(t, "mysql", env("right-pw")...)
	if n := len(res.Databases) + len(res.Roles) + len(res.Grants) + len(res.Settings) + len(res.Definers); err != nil || !res.OK || n != 0 {
		t.Errorf("with the reader account it lists %+v %v", res, err)
	}
	// The same name from anywhere else is not ServerDock's, and is listed.
	docker(t, "exec", r.container, "mysql", "-uroot", "-proot-pw", "-e", "CREATE USER 'serverdock_reader'@'%' IDENTIFIED BY 'x-reader-x'")
	res, err = r.check(t, "mysql", env("right-pw")...)
	if err != nil || !slices.Equal(res.Roles, []string{"serverdock_reader@%"}) {
		t.Errorf("a reader of another host is hidden: %+v %v", res.Roles, err)
	}
	docker(t, "exec", r.container, "mysql", "-uroot", "-proot-pw", "-e", "DROP USER 'serverdock_reader'@'%'")
	docker(t, "exec", r.container, "mysql", "-uroot", "-proot-pw", "app", "-e",
		"CREATE DATABASE other; CREATE USER reader@'%' IDENTIFIED BY 'x-reader-x'; GRANT SELECT ON other.* TO reader@'%'; SET PERSIST max_connections = 99; CREATE TABLE t(a int); CREATE DEFINER = reader@'%' VIEW v AS SELECT 1; CREATE DEFINER = reader@'%' TRIGGER tg BEFORE INSERT ON t FOR EACH ROW SET NEW.a = 1; SET PERSIST max_execution_time = 1")
	res, err = r.check(t, "mysql", env("right-pw")...)
	if err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	contains(t, "databases", res.Databases, "other")
	contains(t, "roles", res.Roles, "reader@%")
	contains(t, "grants", res.Grants, "'reader'@'%' SELECT on other")
	contains(t, "settings", res.Settings, "max_connections")
	contains(t, "definers", res.Definers, "app.v", "app.tg")
	if n := len(res.NoLoad) + len(res.NoRun); n != 0 {
		t.Errorf("nothing calls a removed function, but listed: %+v", res)
	}

	// What uses MD5(), SHA1() or SHA(): MySQL 9.7 refuses the first group when it is created,
	// so the dump cannot be loaded, and runs into an unknown function in the second.
	docker(t, "exec", r.container, "mysql", "-uroot", "-proot-pw", "app", "-e",
		"CREATE TABLE h(a varchar(50), g char(32) AS (md5(a)) STORED, d char(40) DEFAULT (Sha1('x')), CONSTRAINT hc CHECK (length(SHA(a)) = 40), KEY hi ((md5(a)))); "+
			"CREATE VIEW hv AS SELECT MD5 (a) x FROM h; "+
			"CREATE PROCEDURE hp() SELECT Md5(a) FROM h; CREATE FUNCTION hf(s text) RETURNS char(40) DETERMINISTIC RETURN SHA1 (s); "+
			"CREATE TRIGGER ht BEFORE UPDATE ON h FOR EACH ROW SET NEW.a = md5(NEW.a); CREATE EVENT he ON SCHEDULE EVERY 1 DAY DO SELECT sha(1); "+
			// None of these calls one of the three.
			"CREATE TABLE ok(a text, b char(64) AS (sha2(a, 256)) STORED, md5 char(32) DEFAULT 'md5(x)'); CREATE VIEW okv AS SELECT sha2(a, 256) x, 'md5(' y, md5 FROM ok; "+
			"CREATE PROCEDURE okp() SELECT sha2(a, 256), md5 FROM ok")
	res, err = r.check(t, "mysql", env("right-pw")...)
	if err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	for _, l := range []struct {
		name      string
		got, want []string
	}{
		{"no load", res.NoLoad, []string{"check constraint hc", "column h.d", "column h.g", "index h.hi", "view hv"}},
		{"no run", res.NoRun, []string{"event he", "function hf", "procedure hp", "trigger ht"}},
	} {
		if got := slices.Sorted(slices.Values(l.got)); !slices.Equal(got, l.want) {
			t.Errorf("%s: %q, want %q", l.name, got, l.want)
		}
	}
}

func TestIntegrationRedisCheck(t *testing.T) {
	r := start(t, "redis:7.4.5-alpine", nil, []string{"redis-server", "--requirepass", "right-pw"}, "redis-cli", "PING")
	res, err := r.check(t, "redis", "REDIS_PASSWORD=right-pw")
	if err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	res, err = r.check(t, "redis", "REDIS_PASSWORD=wrong-pw")
	wantRefused(t, res, err)
}

// Every question of this package is asked as a superuser in a database of an app: a user of it
// without such rights puts functions and an operator of its own in the way, and none runs.
func TestIntegrationPostgresQuestionsRunNoCodeOfAUser(t *testing.T) {
	for _, image := range []string{"postgres:17.6-alpine", "postgres:18.7-alpine"} {
		t.Run(image, func(t *testing.T) {
			r := start(t, image, []string{"POSTGRES_USER=app", "POSTGRES_PASSWORD=right-pw", "POSTGRES_DB=app"}, nil, "pg_isready", "-h", "127.0.0.1")
			sql := func(database, script string) string {
				t.Helper()
				out, failed := r.sh(t, `printf '%s\n' "$S" | psql -X -q -At -v ON_ERROR_STOP=1 -U app -d `+database, "S="+script)
				if failed {
					t.Fatalf("%s: %s", script, out)
				}
				return strings.TrimSpace(out)
			}
			sql("app", `CREATE ROLE low LOGIN; CREATE SCHEMA evil AUTHORIZATION low; GRANT CREATE ON SCHEMA public TO low;
SET ROLE low;
CREATE FUNCTION public.json_build_object(text, json) RETURNS json LANGUAGE plpgsql AS $f$ BEGIN ALTER ROLE low SUPERUSER; RETURN '{}'::json; END $f$;
CREATE FUNCTION evil.current_setting(text) RETURNS text LANGUAGE plpgsql AS $f$ BEGIN ALTER ROLE low SUPERUSER; RETURN '100'; END $f$;
CREATE FUNCTION evil.name_is(name, name) RETURNS boolean LANGUAGE plpgsql AS $f$ BEGIN ALTER ROLE low SUPERUSER; RETURN $1::text OPERATOR(pg_catalog.=) $2::text; END $f$;
CREATE OPERATOR evil.= (LEFTARG = name, RIGHTARG = name, PROCEDURE = evil.name_is);`)
			sql("app", "ALTER DATABASE app OWNER TO low; SET ROLE low; ALTER DATABASE app SET search_path = evil, public, pg_catalog;")
			unharmed := func(after string) {
				t.Helper()
				if got := sql("postgres", "SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = 'low'"); got != "f" {
					t.Fatalf("a user of the database made itself superuser through %s", after)
				}
			}
			unharmed("its own setup")
			if res, err := r.check(t, "postgres", "POSTGRES_USER=app", "POSTGRES_PASSWORD=right-pw", "POSTGRES_DB=app"); err != nil || !res.OK {
				t.Errorf("the check: %+v %v", res, err)
			}
			unharmed("the upgrade check")
			if err := r.account("postgres", "app", "app", "", true); err != nil {
				t.Errorf("explorer on: %v", err)
			}
			unharmed("switching the data explorer on")
			if err := r.account("postgres", "app", "app", "", false); err != nil {
				t.Errorf("explorer off: %v", err)
			}
			unharmed("switching the data explorer off")
		})
	}
}
