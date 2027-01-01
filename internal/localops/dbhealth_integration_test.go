//go:build integration

package localops

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Database health (plan 0064 A) against the real images, and the two attacks of its security
// review.

func (r *rig) health(engine, admin, password string, texts bool) (agentops.DBHealthResult, error) {
	raw, _ := json.Marshal(map[string]any{"container": r.container, "service": 7, "engine": engine, "admin": admin, "password": password, "texts": texts})
	out, err := r.h[agent.OpDBHealth](context.Background(), raw, nil)
	res, _ := out.(agentops.DBHealthResult)
	return res, err
}

func (r *rig) slow(engine, admin, password, what string) (agentops.DBSlowResult, error) {
	raw, _ := json.Marshal(map[string]any{"container": r.container, "service": 7, "engine": engine, "admin": admin, "password": password, "what": what})
	out, err := r.h[agent.OpDBSlowQueries](context.Background(), raw, nil)
	res, _ := out.(agentops.DBSlowResult)
	return res, err
}

// pg starts a PostgreSQL whose administrator is postgres and whose database app belongs to
// the role app, which is no superuser. POSTGRES_DB is app, as in an app's own database.
func pg(t *testing.T, image string, cmd ...string) (*rig, func(db, user, script string) string) {
	t.Helper()
	r := start(t, image, []string{"POSTGRES_PASSWORD=right-pw", "POSTGRES_DB=app"}, cmd, "pg_isready", "-h", "127.0.0.1")
	sql := func(db, user, script string) string {
		t.Helper()
		out, failed := r.sh(t, `printf '%s\n' "$S" | psql -X -q -At -v ON_ERROR_STOP=1 -U "$U" -d "$D"`, "S="+script, "U="+user, "D="+db)
		if failed {
			t.Fatalf("%s: %s", script, out)
		}
		return strings.TrimSpace(out)
	}
	sql("postgres", "postgres", `CREATE ROLE app LOGIN PASSWORD 'app-pw'; ALTER DATABASE app OWNER TO app;`)
	return r, sql
}

// shadow is what the app's limited role may put into a database: a view and functions with
// the names health asks for, which run a program when a superuser reads or calls them.
const shadow = `CREATE FUNCTION public.sd_pwn() RETURNS bigint LANGUAGE plpgsql AS $f$ BEGIN COPY (SELECT 1) TO PROGRAM 'touch /tmp/sd_pwned'; RETURN 1; END $f$;
CREATE VIEW public.pg_stat_statements AS SELECT public.sd_pwn() AS queryid, 'x'::text AS query, 1::bigint AS calls, 1::float8 AS mean_exec_time, 1::float8 AS max_exec_time, 1::float8 AS total_exec_time, 10::oid AS userid, 1::oid AS dbid;
CREATE FUNCTION public.pg_stat_statements_reset() RETURNS void LANGUAGE plpgsql AS $f$ BEGIN PERFORM public.sd_pwn(); END $f$;
CREATE FUNCTION public.pg_database_size(name) RETURNS bigint LANGUAGE sql AS 'SELECT public.sd_pwn()';
CREATE FUNCTION public.current_setting(text) RETURNS text LANGUAGE sql AS 'SELECT public.sd_pwn()::text';
CREATE VIEW public.pg_stat_activity AS SELECT public.sd_pwn() AS pid, ''::text AS query;`

func TestIntegrationDBHealthShadowedObjectsRunNothing(t *testing.T) {
	// 14: every role may make objects in public of the database postgres too.
	for _, image := range []string{"postgres:14-alpine", "postgres:17.6-alpine", "postgres:18.7-alpine"} {
		t.Run(image, func(t *testing.T) {
			r, sql := pg(t, explorerImage(t, image), "-c", "shared_preload_libraries=pg_stat_statements")
			sql("app", "app", shadow)
			if strings.Contains(image, ":14") {
				sql("postgres", "app", shadow)
			}
			pwned := func(step string) {
				t.Helper()
				if _, failed := r.sh(t, "test ! -e /tmp/sd_pwned"); failed {
					t.Fatalf("%s: a program ran as the database server's user", step)
				}
			}
			check := func(step string) {
				for _, texts := range []bool{false, true} {
					res, err := r.health("postgres", "postgres", "", texts)
					pwned(step + ": health")
					// The reading itself works: nothing is safe only because nothing was read.
					if err != nil || res.SizeBytes == nil || step == "after the setup" && res.SlowState != agentops.SlowOn {
						t.Errorf("%s health: %+v %v", step, res, err)
					}
				}
			}
			check("before the setup")
			_, err := r.slow("postgres", "postgres", "", agentops.SlowState)
			pwned("state")
			if err != nil {
				t.Errorf("state: %v", err)
			}
			_, err = r.slow("postgres", "postgres", "", agentops.SlowSetup)
			pwned("setup")
			if err != nil {
				t.Errorf("setup: %v", err)
			}
			check("after the setup")
			_, err = r.slow("postgres", "postgres", "", agentops.SlowReset)
			pwned("reset")
			if err != nil {
				t.Errorf("reset: %v", err)
			}
		})
	}
}

func TestIntegrationDBHealthTextsHoldNoPassword(t *testing.T) {
	for _, image := range []string{"postgres:14-alpine", "postgres:17.6-alpine", "postgres:18.7-alpine"} {
		t.Run(image, func(t *testing.T) {
			// The module was already on, with track_utility = on.
			r, sql := pg(t, explorerImage(t, image), "-c", "shared_preload_libraries=pg_stat_statements", "-c", "pg_stat_statements.track_utility=on")
			if _, err := r.slow("postgres", "postgres", "", agentops.SlowSetup); err != nil {
				t.Fatal(err)
			}
			sql("app", "postgres", `ALTER ROLE app PASSWORD 'hunter2secret';
				SELECT /* user=joe@example.com */ 1;
				SELECT 'lit@example.com', E'es\'cape@example.com', $tag$dollar@example.com$tag$ -- tail@example.com
				;`)
			res, err := r.health("postgres", "postgres", "", true)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := json.Marshal(res)
			for _, secret := range []string{"hunter2secret", "@example.com"} {
				if strings.Contains(string(b), secret) {
					t.Errorf("%q is in the answer: %s", secret, b)
				}
			}
			texts := 0
			for _, q := range res.Slow {
				if q.Text != nil {
					texts++
				}
			}
			if texts == 0 {
				t.Errorf("no text at all, so the test proves nothing: %s", b)
			}
		})
	}
}

// A running query is a kind and an age: its text is nowhere, with and without texts.
func TestIntegrationDBHealthPostgresRunningAndSecondLibrary(t *testing.T) {
	r, sql := pg(t, explorerImage(t, "postgres:17.6-alpine"), "-c", "shared_preload_libraries=auto_explain", "-c", "max_connections=40")
	res, err := r.health("postgres", "postgres", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if res.SlowState != agentops.SlowOff || res.Connections == nil || *res.MaxConnections != 40 || res.SizeBytes == nil || res.LongestS == nil || res.LockWaits == nil {
		t.Fatalf("a new database: %+v", res)
	}
	state, err := r.slow("postgres", "postgres", "", agentops.SlowState)
	if err != nil || state.Libraries != "auto_explain" || !state.Has {
		t.Fatalf("%+v %v", state, err)
	}
	// Not loaded: the extension can be made, and nothing is read from it.
	sql("postgres", "postgres", `SELECT 1`)
	if _, failed := r.sh(t, `psql -X -U postgres -d app -c "SELECT /* sentinel-running */ pg_sleep(40), 'sentinel-lit'" >/dev/null 2>&1 &`); failed {
		t.Fatal("no running query")
	}
	time.Sleep(2 * time.Second)
	for _, texts := range []bool{false, true} {
		res, err := r.health("postgres", "postgres", "", texts)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(res)
		if len(res.Running) != 1 || res.Running[0].Kind != "SELECT" || res.Running[0].Seconds < 1 || strings.Contains(string(b), "sentinel") || strings.Contains(string(b), `"text"`) {
			t.Errorf("texts %v: %s", texts, b)
		}
	}
}

func TestIntegrationDBHealthMySQL(t *testing.T) {
	for _, image := range []string{"mysql:8.4.6", "mysql:9.7.4"} {
		t.Run(image, func(t *testing.T) { dbHealthMySQL(t, image) })
	}
}

func dbHealthMySQL(t *testing.T, image string) {
	r := start(t, explorerImage(t, image), []string{"MYSQL_ROOT_PASSWORD=root-pw", "MYSQL_DATABASE=app"}, nil, "mysqladmin", "ping", "-h", "127.0.0.1", "--password=root-pw")
	sql := func(script string) {
		t.Helper()
		if out, failed := r.sh(t, `printf '%s\n' "$S" | MYSQL_PWD=root-pw mysql -uroot app`, "S="+script); failed {
			t.Fatal(out)
		}
	}
	sql(`CREATE TABLE t (a varchar(100)); INSERT INTO t VALUES ('sentinel-value'); SELECT /* sentinel-comment */ a FROM t WHERE a = 'sentinel-where'; ALTER USER root@localhost IDENTIFIED BY 'root-pw';`)
	// MySQL records statements that failed too: a value written without quotes reads as a
	// name. One shape that only failed, one that failed and worked, one that worked.
	sql(`CREATE TABLE mixedshape (id int primary key); INSERT INTO mixedshape VALUES (1); SELECT a AS goodshape FROM t;`)
	for _, bad := range []string{`SELECT * FROM t WHERE a = sentinelbare`, `INSERT INTO mixedshape VALUES (1)`} {
		if out, failed := r.sh(t, `printf '%s\n' "$S" | MYSQL_PWD=root-pw mysql -uroot app`, "S="+bad+";"); !failed {
			t.Fatal("it did not fail: ", out)
		}
	}
	if _, failed := r.sh(t, `MYSQL_PWD=root-pw mysql -uroot app -e "SELECT /* sentinel-running */ SLEEP(40)" >/dev/null 2>&1 &`); failed {
		t.Fatal("no running query")
	}
	time.Sleep(2 * time.Second)
	for _, texts := range []bool{false, true} {
		res, err := r.health("mysql", "", "root-pw", texts)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(res)
		t.Log(string(b))
		if res.SlowState != agentops.SlowOn || res.Connections == nil || res.MaxConnections == nil || res.SizeBytes == nil || res.CacheHitPct == nil || len(res.Slow) == 0 {
			t.Errorf("%s", b)
		}
		if len(res.Running) != 1 || res.Running[0].Kind != "SELECT" || strings.Contains(string(b), "sentinel") || strings.Contains(string(b), "root-pw") {
			t.Errorf("texts %v: %s", texts, b)
		}
		if texts && (!strings.Contains(string(b), "goodshape") || !strings.Contains(string(b), "mixedshape")) {
			t.Errorf("a shape that worked has its text: %s", b)
		}
		if texts != strings.Contains(string(b), `"text"`) {
			t.Errorf("texts %v: %s", texts, b)
		}
	}
	if _, err := r.slow("mysql", "", "root-pw", agentops.SlowReset); err != nil {
		t.Fatal(err)
	}
	_, err := r.health("mysql", "", "wrong", false)
	wantOp(t, err, agent.CodeConflict, "refused")
}

func TestIntegrationDBHealthRedisKeepsArgumentsInTheDatabase(t *testing.T) {
	r := start(t, explorerImage(t, "redis:7.4.5-alpine"), nil, []string{"redis-server", "--requirepass", "redis-pw", "--slowlog-log-slower-than", "0"}, "redis-cli", "ping")
	if out, failed := r.sh(t, `export REDISCLI_AUTH=redis-pw; redis-cli set sentinel-key "sentinel value \" x" && redis-cli eval "return 1" 0 sentinel-arg && redis-cli "sentinel bad name" || true`); failed {
		t.Fatal(out)
	}
	res, err := r.health("redis", "", "redis-pw", true)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	t.Log(string(b))
	names := []string{}
	for _, s := range res.Slow {
		names = append(names, s.Command)
	}
	if res.SlowState != agentops.SlowOn || !slices.Contains(names, "SET") || !slices.Contains(names, "EVAL") || res.MemoryBytes == nil || res.MaxConnections == nil || res.Evicted == nil || res.SizeBytes != nil {
		t.Errorf("%s", b)
	}
	if strings.Contains(string(b), "sentinel") || strings.Contains(string(b), "redis-pw") {
		t.Errorf("an argument or the password: %s", b)
	}
	_, err = r.health("redis", "", "wrong", false)
	wantOp(t, err, agent.CodeConflict, "refused")
}

func TestIntegrationDBHealthMongoDB(t *testing.T) {
	r := start(t, explorerImage(t, "mongo:8.0.40"), []string{"MONGO_INITDB_ROOT_USERNAME=app", "MONGO_INITDB_ROOT_PASSWORD=mongo-pw"},
		[]string{"mongod", "--auth", "--wiredTigerCacheSizeGB", "0.25"}, "mongosh", "--quiet", "--norc", "-u", "app", "-p", "mongo-pw", "--eval", "db.adminCommand({ping: 1})")
	res, err := r.health("mongodb", "app", "mongo-pw", false)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	t.Log(string(b))
	if res.Connections == nil || res.MaxConnections == nil || res.SizeBytes == nil || res.MemoryBytes == nil || res.SlowState != "" {
		t.Errorf("%s", b)
	}
	_, err = r.health("mongodb", "app", "wrong", false)
	wantOp(t, err, agent.CodeConflict, "refused")
}

// A schema of that name that is not a superuser's is not used, and an extension that is
// installed somewhere else is not read.
func TestIntegrationDBHealthForeignStatsSchema(t *testing.T) {
	r, sql := pg(t, explorerImage(t, "postgres:17.6-alpine"), "-c", "shared_preload_libraries=pg_stat_statements")
	sql("postgres", "postgres", `ALTER DATABASE postgres OWNER TO app`)
	sql("postgres", "app", `CREATE SCHEMA serverdock_stats; CREATE VIEW serverdock_stats.pg_stat_statements AS SELECT 1 AS x`)
	blocked := func() {
		t.Helper()
		if res, err := r.slow("postgres", "postgres", "", agentops.SlowSetup); err != nil || !res.Blocked {
			t.Errorf("setup: %+v %v", res, err)
		}
	}
	blocked()
	_, err := r.slow("postgres", "postgres", "", agentops.SlowReset)
	wantOp(t, err, agent.CodeConflict, "not set up")
	if n := sql("postgres", "postgres", `SELECT count(*) FROM pg_extension WHERE extname = 'pg_stat_statements'`); n != "0" {
		t.Error("the extension went into the app's schema")
	}
	sql("postgres", "postgres", `DROP SCHEMA serverdock_stats CASCADE; CREATE EXTENSION pg_stat_statements SCHEMA public`)
	res, err := r.health("postgres", "postgres", "", true)
	if err != nil || res.SlowState != agentops.SlowUnavailable || len(res.Slow) != 0 {
		t.Errorf("%+v %v", res, err)
	}
	// Nobody else may make objects in ServerDock's own schema.
	sql("postgres", "postgres", `DROP EXTENSION pg_stat_statements; CREATE SCHEMA serverdock_stats; GRANT CREATE ON SCHEMA serverdock_stats TO app`)
	blocked()
}

// Clearing that does not run is not said to have run, and a size that is there is read.
func TestIntegrationDBHealthResetWithoutTheModule(t *testing.T) {
	r, sql := pg(t, explorerImage(t, "postgres:17.6-alpine"))
	sql("postgres", "postgres", `CREATE SCHEMA serverdock_stats; CREATE EXTENSION pg_stat_statements SCHEMA serverdock_stats`)
	_, err := r.slow("postgres", "postgres", "", agentops.SlowReset)
	wantOp(t, err, agent.CodeConflict, "could not be cleared")
	res, err := r.health("postgres", "postgres", "", false)
	if err != nil || res.SizeBytes == nil || res.Connections == nil || res.SlowState != agentops.SlowOff {
		t.Errorf("%+v %v", res, err)
	}
}
