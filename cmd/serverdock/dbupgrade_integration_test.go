//go:build integration

package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream/s3test"
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

// Plan 0042 D through the built binary and the real Docker, with the real images of both
// versions of Postgres, MySQL and Redis: check, try, upgrade, undo and forward again.
//
// Needs Docker and SD_TEST_UPGRADES=1 (the CI integration-db job has both).

// upS3 is the fake bucket with a gate on the upgrade's copy, so that a test can hold or
// fail a dump's upload and a load's download.
type upS3 struct {
	fake *s3test.Fake

	mu      sync.Mutex
	method  string // "PUT" holds uploads (POST too), "GET" downloads; "" holds nothing
	fail    bool   // answer 500 instead of holding
	held    chan struct{}
	release chan struct{}
}

func (s *upS3) arm(method string, fail bool) (held <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.method, s.fail, s.held, s.release = method, fail, make(chan struct{}), make(chan struct{})
	return s.held
}

func (s *upS3) disarm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.method != "" {
		s.method = ""
		close(s.release)
	}
}

func (s *upS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	method, fail, held, release := s.method, s.fail, s.held, s.release
	m := r.Method
	if m == "POST" {
		m = "PUT"
	}
	match := method == m && strings.Contains(r.URL.Path, "pre_upgrade")
	if match && !fail {
		select {
		case <-held:
		default:
			close(held)
		}
	}
	s.mu.Unlock()
	if match {
		if fail {
			http.Error(w, "no", http.StatusInternalServerError)
			return
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
	}
	s.fake.ServeHTTP(w, r)
}

type upRig struct {
	*dbRig
	s3       *upS3
	args     []string
	env      []string
	instance string
	root     *testing.T // the server lives as long as this test, not as the subtest that restarts it
	hooks    string     // SERVERDOCK_TESTHOOK_DIR
}

func newUpRig(t *testing.T, subnet int) *upRig {
	t.Helper()
	if os.Getenv("SD_TEST_UPGRADES") == "" {
		t.Skip("SD_TEST_UPGRADES is not set (needs both versions of the Postgres, MySQL and Redis images)")
	}
	gw, err := exec.Command("docker", "network", "inspect", "bridge", "-f", "{{(index .IPAM.Config 0).Gateway}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", net.JoinHostPort(strings.TrimSpace(string(gw)), "0"))
	if err != nil {
		t.Fatal(err)
	}
	s3 := &upS3{fake: s3test.New()}
	srv := httptest.NewUnstartedServer(s3)
	_ = srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	t.Cleanup(func() { s3.disarm(); srv.Close() })

	base := testbin.ShortDir(t)
	g := &upRig{dbRig: &dbRig{t: t, data: filepath.Join(base, "data")}, s3: s3, hooks: testbin.ShortDir(t), root: t}
	if err := os.MkdirAll(g.data, 0o700); err != nil {
		t.Fatal(err)
	}
	addr, release := testbin.ReserveAddrs(t, 2)
	_, port, _ := net.SplitHostPort(addr[1])
	n := strconv.Itoa(subnet)
	g.args = []string{"server", "--data", g.data, "--control-socket", filepath.Join(base, "cp.sock"), "--listen", addr[0], "--https-listen", addr[1],
		"--docker-socket", "/var/run/docker.sock", "--allow-loopback-registry", "--app-subnet", "10.231." + n + ".0/24", "--project-pool", "10.232." + n + ".0/24"}
	g.env = []string{"SERVERDOCK_TESTHOOK_ARMED=1", "SERVERDOCK_TESTHOOK_DIR=" + g.hooks}
	release()
	t.Cleanup(func() {
		if t.Failed() && g.proc != nil {
			t.Logf("server log:\n%s", g.proc.Logs())
		}
		if g.instance == "" {
			return
		}
		label := "label=serverdock.instance=" + g.instance
		for _, k := range [][2][]string{{{"ps", "-aq"}, {"rm", "-f", "-v"}}, {{"volume", "ls", "-q"}, {"volume", "rm"}}, {{"network", "ls", "-q"}, {"network", "rm"}}} {
			out, _ := exec.Command("docker", append(k[0], "--filter", label)...).Output()
			for _, id := range strings.Fields(string(out)) {
				_ = exec.Command("docker", append(k[1], id)...).Run()
			}
		}
	})
	g.boot()
	g.scan(`SELECT value FROM meta WHERE key = 'install_id'`, &g.instance)
	g.admin, g.authed = newAdminSession(t, "127.0.0.1:"+port, g.data), time.Now()
	g.must("backups.target_set", "", map[string]any{"endpoint": "http://" + l.Addr().String(), "region": "us-east-1", "bucket": "backups",
		"access_key": "test", "secret_key": "a-secret-key-of-the-test-bucket", "path_style": true, "allow_http": true, "allow_private": true})
	return g
}

func (g *upRig) boot() {
	g.t.Helper()
	g.proc = testbin.Start(g.root, testbin.Options{Args: g.args, Env: g.env})
	if err := g.proc.WaitLog("control plane listening", time.Minute); err != nil {
		g.t.Fatal(err)
	}
}

// upDB is one database of the rig.
type upDB struct {
	g      *upRig
	ref    string
	name   string
	engine string
	id     int64
}

func (g *upRig) create(engine, name string) *upDB {
	g.t.Helper()
	d := &upDB{g: g, ref: "up/" + name, name: name, engine: engine}
	g.must("databases.create", "", map[string]any{"project": "up", "name": name, "engine": engine, "deploy": true})
	g.settled()
	g.scan(`SELECT id FROM services WHERE name = ?`, &d.id, name)
	if st := d.lastDeploy(); !strings.HasPrefix(st, "succeeded") {
		g.t.Fatalf("the first deploy of %s: %s", d.ref, st)
	}
	return d
}

func (d *upDB) lastDeploy() string {
	var status string
	d.g.scan(`SELECT d.status || ' ' || ifnull(d.reason_code, '') || ' ' || ifnull(d.reason, '') FROM deploys d WHERE d.service_id = ? ORDER BY d.number DESC LIMIT 1`, &status, d.id)
	return status
}

// containers are all containers of the service, helpers included, in any state.
func (d *upDB) containers(filter ...string) []string {
	d.g.t.Helper()
	args := []string{"ps", "-aq", "--filter", "label=serverdock.instance=" + d.g.instance}
	for _, f := range filter {
		args = append(args, "--filter", f)
	}
	return strings.Fields(dockerIn(d.g.t, "", args...))
}

func (d *upDB) server() []string {
	return d.containers("label=serverdock.service="+strconv.FormatInt(d.id, 10), "status=running")
}

func (d *upDB) helpers() []string {
	return d.containers("label=serverdock.convert_service=" + strconv.FormatInt(d.id, 10))
}

func (d *upDB) container() string {
	d.g.t.Helper()
	c := d.server()
	if len(c) != 1 {
		d.g.t.Fatalf("%s: %d running containers", d.ref, len(c))
	}
	return c[0]
}

// volume is the volume the running container has.
func (d *upDB) volume() string {
	d.g.t.Helper()
	v := strings.Fields(dockerIn(d.g.t, "", "inspect", "-f", `{{range .Mounts}}{{if eq .Type "volume"}}{{.Name}} {{end}}{{end}}`, d.container()))
	if len(v) != 1 {
		d.g.t.Fatalf("%s: its volumes: %v", d.ref, v)
	}
	return v[0]
}

func dockerIn(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("docker", args...)
	cmd.Stdin = strings.NewReader(stdin)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("docker %s: %v: %s", args[0], err, errOut.String())
	}
	return out.String()
}

// The clients run inside the database's container, with the passwords of its environment.
var upShell = map[string]string{
	"postgres": `exec psql -XAtq -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"`,
	"mysql":    `MYSQL_PWD="$MYSQL_ROOT_PASSWORD" exec mysql -uroot -N -r --default-character-set=utf8mb4 "$MYSQL_DATABASE"`,
	"redis":    `REDISCLI_AUTH="$REDIS_PASSWORD" exec redis-cli --no-auth-warning -e --raw`,
}

// run sends statements to the running database.
func (d *upDB) run(script string) string {
	d.g.t.Helper()
	return d.runIn(d.container(), script)
}

func (d *upDB) runIn(container, script string) string {
	d.g.t.Helper()
	return dockerIn(d.g.t, script, "exec", "-i", container, "sh", "-c", upShell[d.engine])
}

// login tries the password over the container's network address, which every engine checks.
func (d *upDB) login(password string) error {
	d.g.t.Helper()
	script := map[string]string{
		"postgres": `PGPASSWORD="$P" psql -XAtq -h "$(hostname -i | cut -d' ' -f1)" -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c 'SELECT 1'`,
		"mysql":    `MYSQL_PWD="$P" mysql -h "$(hostname -i | cut -d' ' -f1)" -u "$MYSQL_USER" -N -e 'SELECT 1' "$MYSQL_DATABASE"`,
		"redis":    `REDISCLI_AUTH="$P" redis-cli --no-auth-warning -e -h "$(hostname -i | cut -d' ' -f1)" ping`,
	}[d.engine]
	return exec.Command("docker", "exec", "-e", "P="+password, d.container(), "sh", "-c", script).Run()
}

var upPasswordVar = map[string]string{"postgres": "POSTGRES_PASSWORD", "mysql": "MYSQL_PASSWORD", "redis": "REDIS_PASSWORD"}

func (d *upDB) password() string {
	d.g.t.Helper()
	return d.g.must("services.env_reveal", "", map[string]any{"service": d.ref, "name": upPasswordVar[d.engine]})["value"].(string)
}

// setVariable writes the password variable, without a deploy.
func (d *upDB) setVariable(password string) {
	d.g.t.Helper()
	env := d.g.must("services.env_get", "", map[string]any{"service": d.ref})
	var vars []any
	for _, v := range env["vars"].([]any) {
		m := v.(map[string]any)
		switch {
		case m["name"] == upPasswordVar[d.engine]:
			vars = append(vars, map[string]any{"name": m["name"], "value": password, "secret": true})
		case m["secret"] == true:
			vars = append(vars, map[string]any{"name": m["name"], "keep": true, "secret": true})
		default:
			vars = append(vars, map[string]any{"name": m["name"], "value": m["value"], "secret": false})
		}
	}
	d.g.must("services.env_set", "", map[string]any{"service": d.ref, "base_version": env["version"], "vars": vars})
}

// changePassword is what a person does: in the database, in the variable, then a deploy.
func (d *upDB) changePassword(password string) {
	d.g.t.Helper()
	switch d.engine {
	case "postgres":
		d.run(`ALTER ROLE app PASSWORD '` + password + `';`)
	case "mysql":
		d.run(`ALTER USER 'app'@'%' IDENTIFIED BY '` + password + `';`)
	}
	d.setVariable(password)
	d.g.must("services.deploy", "", map[string]any{"service": d.ref})
	d.g.settled()
	if st := d.lastDeploy(); !strings.HasPrefix(st, "succeeded") {
		d.g.t.Fatalf("%s: the deploy of the new password: %s", d.ref, st)
	}
}

// listed is the database's entry in databases.list.
func (d *upDB) listed() map[string]any {
	d.g.t.Helper()
	out := d.g.must("databases.list", "", map[string]any{})
	for _, v := range out["databases"].([]any) {
		if m := v.(map[string]any); m["name"] == d.name || m["service"] == d.ref {
			return m
		}
	}
	d.g.t.Fatalf("%s is not listed: %v", d.ref, out)
	return nil
}

func (d *upDB) check() map[string]any {
	d.g.t.Helper()
	return d.g.must("databases.upgrade_check", "", map[string]any{"service": d.ref})
}

func strs(v any) []string {
	out := []string{}
	l, _ := v.([]any)
	for _, s := range l {
		out = append(out, s.(string))
	}
	return out
}

// backUpAndTry takes a backup and tries the next version with it.
func (d *upDB) backUpAndTry() {
	d.g.t.Helper()
	d.g.must("backups.run", "", map[string]any{"service": d.ref})
	if b := d.g.newest(d.ref, "backups"); b["state"] != "verified" {
		d.g.t.Fatalf("%s: the backup: %v", d.ref, b)
	}
	d.g.must("databases.upgrade_try", "", map[string]any{"service": d.ref})
	d.g.settled()
	if res, _ := d.check()["try"].(map[string]any); res == nil || res["state"] != "passed" {
		d.g.t.Fatalf("%s: the try: %v", d.ref, res)
	}
}

// upgrade queues the upgrade, or with action upgrade_undo the way back, and waits for its end.
func (d *upDB) upgrade(action string) string {
	d.g.t.Helper()
	d.queue(action)
	d.g.settled()
	return d.lastDeploy()
}

func (d *upDB) queue(action string) {
	d.g.t.Helper()
	in := map[string]any{"service": d.ref}
	if action == "upgrade" {
		in["skip_try"] = true
		in["accept"] = d.check()["losses"]
	}
	d.g.must("databases."+action, d.ref, in)
}

func (d *upDB) mustUpgrade(action string) {
	d.g.t.Helper()
	if st := d.upgrade(action); !strings.HasPrefix(st, "succeeded") {
		d.g.t.Fatalf("%s: %s: %s\n%s", d.ref, action, st, d.g.proc.Logs())
	}
}

// ---- the data with traps ----

type upTraps struct {
	engine, from, to string
	seed             string
	content          string // everything that must be the same, as text
	write            string // after the upgrade: uses the sequences and triggers
	version          string // prints the server's version
	losses           []string
}

var upData = []upTraps{
	{
		engine: "postgres", from: "17.6", to: "18.7",
		seed: `
CREATE TABLE t (id serial PRIMARY KEY, s text, n int, b bytea);
INSERT INTO t (s, n, b) VALUES ('مرحبا بالعالم', NULL, '\x00ff10'), ('漢字 🚀 é é', 7, NULL), ('', 0, ''), (NULL, NULL, NULL), (E'tab\tnew\nline\\ ''q''', -1, '\xdead');
CREATE SEQUENCE odd_seq START 1000 INCREMENT 7;
SELECT nextval('odd_seq'), nextval('odd_seq');
SELECT setval('t_id_seq', 500);
SELECT lo_from_bytea(424242, decode(repeat('a1b2c3', 100000), 'hex'));
SELECT lo_from_bytea(424243, 'ünïcode in a large object'::bytea);
CREATE VIEW v AS SELECT id, s FROM t WHERE n IS NULL;
CREATE MATERIALIZED VIEW mv AS SELECT count(*) AS c, sum(n) AS total FROM t;
CREATE TABLE audit (at serial, what text);
CREATE FUNCTION note() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO audit (what) VALUES (TG_OP || ' ' || NEW.id); RETURN NEW; END $$;
CREATE TRIGGER noted AFTER INSERT OR UPDATE ON t FOR EACH ROW EXECUTE FUNCTION note();
UPDATE t SET n = n WHERE id = 1;
CREATE PROCEDURE add_row(x text) LANGUAGE sql AS $$ INSERT INTO t (s) VALUES (x) $$;
CALL add_row('by the procedure');
CREATE SCHEMA "Ünusual Schema";
CREATE TABLE "Ünusual Schema"."Ta ble" ("Co""l" int);
INSERT INTO "Ünusual Schema"."Ta ble" VALUES (1), (NULL);
CREATE ROLE reader LOGIN PASSWORD 'reader-password';
GRANT SELECT ON t TO reader;
CREATE DATABASE other;
REFRESH MATERIALIZED VIEW mv; -- a restore fills it again: make it current first
`,
		content: `
SELECT 't', id, quote_nullable(s), n, encode(b, 'hex') FROM t ORDER BY id;
SELECT 'seq', last_value, is_called FROM t_id_seq;
SELECT 'odd', last_value, is_called FROM odd_seq;
SELECT 'audit', at, what FROM audit ORDER BY at;
SELECT 'audit_seq', last_value, is_called FROM audit_at_seq;
SELECT 'lo', oid, md5(lo_get(oid)), length(lo_get(oid)) FROM pg_largeobject_metadata ORDER BY oid;
SELECT 'view', * FROM v ORDER BY id;
SELECT 'matview', * FROM mv;
SELECT 'trigger', pg_get_triggerdef(oid) FROM pg_trigger WHERE NOT tgisinternal ORDER BY 1, 2;
SELECT 'routine', proname, prokind, prosrc FROM pg_proc WHERE pronamespace = 'public'::regnamespace ORDER BY proname;
SELECT 'odd table', "Co""l" FROM "Ünusual Schema"."Ta ble" ORDER BY 1;
`,
		write:   `INSERT INTO t (s) VALUES ('written after the upgrade'); CALL add_row('and by the procedure');`,
		version: `SHOW server_version;`,
		losses:  []string{"database: other", "reader"},
	},
	{
		engine: "mysql", from: "8.4.6", to: "9.7.4",
		seed: `
CREATE TABLE t (id int AUTO_INCREMENT PRIMARY KEY, s varchar(200) CHARACTER SET utf8mb4, n int NULL, b varbinary(100), at timestamp(6) NULL, d decimal(20,6), f double, j json, big longtext);
INSERT INTO t (s, n, b, at, d, f, j, big) VALUES ('مرحبا بالعالم', NULL, x'00ff10', '2020-01-02 03:04:05.123456', -12345678.000001, 1.5e300, '{"ü": [1, null, "🚀"]}', REPEAT('漢字🚀', 100000)),
 ('漢字 🚀 é é', 7, NULL, NULL, 0, -0.1, NULL, ''), (NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL), ('tab\tnew\nline\\ ''q''', -1, x'dead', NULL, 1, 1, '[]', NULL);
ALTER TABLE t AUTO_INCREMENT = 500;
CREATE DEFINER='app'@'%' VIEW v AS SELECT id, s FROM t WHERE n IS NULL;
CREATE TABLE audit (at int AUTO_INCREMENT PRIMARY KEY, what varchar(100));
CREATE DEFINER='app'@'%' TRIGGER noted AFTER INSERT ON t FOR EACH ROW INSERT INTO audit (what) VALUES (CONCAT('insert ', NEW.id));
CREATE DEFINER='app'@'%' PROCEDURE add_row(x varchar(100)) INSERT INTO t (s) VALUES (x);
CREATE DEFINER='app'@'%' FUNCTION twice(x int) RETURNS int DETERMINISTIC RETURN x * 2;
CREATE DEFINER='app'@'%' EVENT nightly ON SCHEDULE EVERY 1 DAY STARTS '2099-01-01 00:00:00' DO DELETE FROM audit WHERE what IS NULL;
CALL add_row('by the procedure');
CREATE USER 'reader'@'%' IDENTIFIED BY 'reader-password';
GRANT SELECT ON app.t TO 'reader'@'%';
SET PERSIST max_execution_time = 60000;
CREATE DATABASE other;
`,
		content: `
SET information_schema_stats_expiry = 0;
SELECT 't', id, QUOTE(s), n, HEX(b), at, d, f, j, SHA2(big, 256), LENGTH(big) FROM t ORDER BY id;
SELECT 'audit', at, what FROM audit ORDER BY at;
SELECT 'next', table_name, auto_increment FROM information_schema.tables WHERE table_schema = DATABASE() AND table_type = 'BASE TABLE' ORDER BY table_name;
SELECT 'view', id, s FROM v ORDER BY id;
SELECT 'function', twice(21);
SELECT 'routine', routine_type, routine_name, routine_definition, definer FROM information_schema.routines WHERE routine_schema = DATABASE() ORDER BY routine_name;
SELECT 'trigger', trigger_name, event_manipulation, action_timing, action_statement, definer FROM information_schema.triggers WHERE trigger_schema = DATABASE() ORDER BY trigger_name;
SELECT 'event', event_name, event_definition, status, interval_value, interval_field, starts, definer FROM information_schema.events WHERE event_schema = DATABASE() ORDER BY event_name;
`,
		write:   `CALL add_row('written after the upgrade');`,
		version: `SELECT VERSION();`,
		losses:  []string{"database: other", "reader"},
	},
	{
		engine: "redis", from: "7.4.5", to: "8.8.6",
		seed: `SET plain "value"
SET "مفتاح 🚀" "漢字 é"
SET empty ""
SET binary "\x00\xff\x10"
SET short-lived "kept for a day" EX 86400
HSET hash a 1 b "" "ü" "🚀"
RPUSH list one two two three
SADD set x y z
ZADD zset 1.5 a -2 b inf c
XADD stream 1-1 f v
XADD stream 2-5 f "ü"
EXPIRE hash 172800
SELECT 3
SET plain "in database three"
RPUSH list 3
EXPIREAT list 4102444800
SELECT 15
SET last "in the last database"
`,
		content: `EVAL "local out = {} for _, db in ipairs({0, 3, 15}) do redis.call('SELECT', db) local keys = redis.call('KEYS', '*') table.sort(keys) for _, k in ipairs(keys) do local t = redis.call('TYPE', k).ok local v if t == 'string' then v = redis.call('GET', k) elseif t == 'hash' then v = redis.call('HGETALL', k) elseif t == 'list' then v = redis.call('LRANGE', k, 0, -1) elseif t == 'set' then v = redis.call('SMEMBERS', k) table.sort(v) elseif t == 'zset' then v = redis.call('ZRANGE', k, 0, -1, 'WITHSCORES') else v = redis.call('XRANGE', k, '-', '+') end out[#out + 1] = cjson.encode({db, k, t, v, redis.call('PEXPIRETIME', k)}) end end return out" 0
`,
		write: `SET written "after the upgrade"
`,
		version: `INFO server
`,
	},
}

func (u upTraps) checkVersion(t *testing.T, d *upDB, want string) {
	t.Helper()
	if got := d.run(u.version); !strings.Contains(got, want) {
		t.Errorf("%s: the server is not %s: %.200s", d.ref, want, got)
	}
}

func TestIntegrationUpgradeAndBack(t *testing.T) {
	g := newUpRig(t, 203)
	for _, u := range upData {
		t.Run(u.engine, func(t *testing.T) {
			g.t = t
			d := g.create(u.engine, u.engine)
			d.run(u.seed)
			want := d.run(u.content)
			if len(want) < 100 {
				t.Fatalf("the data is not there: %q", want)
			}
			u.checkVersion(t, d, u.from)
			oldVolume, oldPassword := d.volume(), d.password()

			check := d.check()
			if p := strs(check["problems"]); len(p) > 0 {
				t.Fatalf("problems: %v", p)
			}
			losses := strings.Join(strs(check["losses"]), "\n")
			for _, l := range u.losses {
				if !strings.Contains(losses, l) {
					t.Errorf("losses do not name %q:\n%s", l, losses)
				}
			}
			t.Logf("losses:\n%s", losses)
			if len(u.losses) > 0 {
				g.admin.t = t
				if code, out := g.call("databases.upgrade", d.ref, map[string]any{"service": d.ref, "skip_try": true}); code != 409 {
					t.Errorf("an upgrade without accept: %d %v", code, out["error_message"])
				}
			}
			d.backUpAndTry()
			if d.check()["tried_at"] == nil {
				t.Error("the try is not recorded")
			}

			// Upgrade, without skip_try: the try above passed.
			g.must("databases.upgrade", d.ref, map[string]any{"service": d.ref, "accept": check["losses"]})
			g.settled()
			if st := d.lastDeploy(); !strings.HasPrefix(st, "succeeded") {
				t.Fatalf("the upgrade: %s\n%s", st, g.proc.Logs())
			}
			u.checkVersion(t, d, u.to)
			if got := d.run(u.content); got != want {
				t.Fatalf("after the upgrade the data differs:\n--- before\n%.6000s\n--- after\n%.6000s", want, got)
			}
			newVolume := d.volume()
			if newVolume == oldVolume {
				t.Fatal("the upgrade kept the volume")
			}
			dockerIn(t, "", "volume", "inspect", oldVolume)
			if err := d.login(oldPassword); err != nil {
				t.Errorf("the password after the upgrade: %v", err)
			}
			if len(d.helpers()) != 0 {
				t.Errorf("helpers are left: %v", d.helpers())
			}
			l := d.listed()
			if l["undo_to"] == nil || l["upgrade_to"] != nil {
				t.Errorf("the list after the upgrade: %v", l)
			}

			// The new version takes writes, and gets another password.
			d.run(u.write)
			written := d.run(u.content)
			if written == want {
				t.Fatal("the write after the upgrade changed nothing")
			}
			const password = "Another-password-0042-after-the-upgrade"
			d.changePassword(password)

			// Undo: the old data, and today's password.
			d.mustUpgrade("upgrade_undo")
			u.checkVersion(t, d, u.from)
			if d.volume() != oldVolume {
				t.Errorf("the undo runs on %s, not on the old volume %s", d.volume(), oldVolume)
			}
			if got := d.run(u.content); got != want {
				t.Fatalf("after the undo the data differs:\n--- before\n%.6000s\n--- after\n%.6000s", want, got)
			}
			if err := d.login(password); err != nil {
				t.Errorf("the present password does not work after the undo: %v", err)
			}
			if d.login(oldPassword) == nil {
				t.Error("the password from before the change works after the undo")
			}

			// Forward again: what was written in the new version is there.
			d.mustUpgrade("upgrade_undo")
			u.checkVersion(t, d, u.to)
			if d.volume() != newVolume {
				t.Errorf("forward again runs on %s, not %s", d.volume(), newVolume)
			}
			if got := d.run(u.content); got != written {
				t.Fatalf("forward again the data differs:\n--- written\n%.6000s\n--- now\n%.6000s", written, got)
			}
			if err := d.login(password); err != nil {
				t.Errorf("the present password does not work going forward: %v", err)
			}
		})
	}
	g.t = t
}
