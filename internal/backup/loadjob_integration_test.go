//go:build integration

package backup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
)

// The whole way of a load against a real database: the upload, the first reading, the press,
// the job, the backup before it, the programs and, for Postgres, the exchange.
func TestIntegrationLoadJob(t *testing.T) {
	for _, c := range []struct {
		engine      string
		seed, count []string
		dump        []string // makes the file, from the seeded database
		wipe        []string // leaves it with other data
		broken      string   // a dump that fails part way
	}{
		{engine: databases.Postgres,
			seed:   []string{"psql", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", "app", "-c", "CREATE TABLE t(n int); INSERT INTO t SELECT generate_series(1, 500)"},
			count:  []string{"psql", "-At", "-U", "app", "-d", "app", "-c", "SELECT count(*) FROM t"},
			dump:   []string{"pg_dump", "-U", "app", "-d", "app"},
			wipe:   []string{"psql", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", "app", "-c", "DELETE FROM t WHERE n > 7"},
			broken: "--\n-- PostgreSQL database dump\n--\n\nCREATE TABLE public.u (n int);\nSELECT nothing_like_this();\n\n--\n-- PostgreSQL database dump complete\n--\n"},
		{engine: databases.Postgres + " custom",
			seed:  []string{"psql", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", "app", "-c", "CREATE TABLE t(n int); INSERT INTO t SELECT generate_series(1, 500)"},
			count: []string{"psql", "-At", "-U", "app", "-d", "app", "-c", "SELECT count(*) FROM t"},
			dump:  []string{"pg_dump", "-Fc", "-U", "app", "-d", "app"},
			wipe:  []string{"psql", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", "app", "-c", "DELETE FROM t WHERE n > 7"}},
		{engine: databases.MySQL,
			seed:   []string{"sh", "-c", `mysql -uroot -p"$MYSQL_ROOT_PASSWORD" app -e "CREATE TABLE t(n int); INSERT INTO t VALUES (1),(2),(3),(4)"`},
			count:  []string{"sh", "-c", `mysql -N -uroot -p"$MYSQL_ROOT_PASSWORD" app -e "SELECT count(*) FROM t" 2>/dev/null`},
			dump:   []string{"sh", "-c", `mysqldump -uroot -p"$MYSQL_ROOT_PASSWORD" app 2>/dev/null`},
			wipe:   []string{"sh", "-c", `mysql -uroot -p"$MYSQL_ROOT_PASSWORD" app -e "DELETE FROM t WHERE n > 1"`},
			broken: "-- MySQL dump 10.13\n--\n-- Server version\t8.4.6\n\nCREATE TABLE u (n int);\nSELECT nothing_like_this();\n\n-- Dump completed on 2026-12-01\n"},
		{engine: databases.Redis,
			seed:  []string{"sh", "-c", "redis-cli set a 1 && redis-cli set b 2 && redis-cli set c 3"},
			count: []string{"redis-cli", "dbsize"},
			dump:  []string{"sh", "-c", "redis-cli --rdb /tmp/dump.rdb >/dev/null && cat /tmp/dump.rdb"},
			wipe:  []string{"sh", "-c", "redis-cli del a b"}},
		{engine: databases.MongoDB,
			seed:  []string{"bash", "-c", `mongosh --quiet --nodb --eval 'const c = connect("mongodb://127.0.0.1:27017/admin"); c.auth("app", process.env.MONGO_INITDB_ROOT_PASSWORD); c.getSiblingDB("app").t.insertMany([{n:1},{n:2},{n:3}])'`},
			count: []string{"bash", "-c", `mongosh --quiet --nodb --eval 'const c = connect("mongodb://127.0.0.1:27017/admin"); c.auth("app", process.env.MONGO_INITDB_ROOT_PASSWORD); print(c.getSiblingDB("app").t.countDocuments())'`},
			dump:  []string{"bash", "-c", `mongodump --quiet --archive --gzip -u app -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin --db app`},
			wipe:  []string{"bash", "-c", `mongosh --quiet --nodb --eval 'const c = connect("mongodb://127.0.0.1:27017/admin"); c.auth("app", process.env.MONGO_INITDB_ROOT_PASSWORD); c.getSiblingDB("app").t.deleteMany({n:{$gt:1}})'`}},
	} {
		t.Run(c.engine, func(t *testing.T) {
			engine, _, _ := strings.Cut(c.engine, " ")
			box := newJobBox(t, engine)
			g, in, waitReady := box.g, box.in, box.wait
			must := func(argv []string) string {
				out, err := in(argv)
				if err != nil {
					t.Fatalf("%v: %v %s", argv[len(argv)-1], err, out)
				}
				return out
			}
			must(c.seed)
			before := must(c.count)
			dump := must(c.dump)
			must(c.wipe)
			wiped := must(c.count)

			l, err := g.press(person(true), g.upload(dump), map[string]any{"no_other_apps": true})
			waitReady()
			if err != nil || l.State != loads.Done || l.PreBackup == 0 {
				t.Fatalf("%v: %s %q %s", err, l.State, l.Error, l.Result)
			}
			t.Logf("result %s", l.Result)
			if after := must(c.count); after != before {
				t.Errorf("after the load %q, want %q (it was %q)", after, before, wiped)
			}
			for _, word := range []string{"new_accounts", "changed_accounts", "gone_accounts", "new_databases", "lists_unknown", "password_reset"} {
				if strings.Contains(string(l.Result), word) {
					t.Errorf("a load of its own dump reports %s", word)
				}
			}
			if engine == databases.Redis {
				return
			}
			if c.broken == "" {
				return
			}
			l, err = g.press(person(true), g.upload(c.broken), map[string]any{"no_other_apps": true})
			waitReady()
			want := loads.Failed
			if engine != databases.Postgres {
				want = loads.Incomplete
			}
			if err == nil || l.State != want {
				t.Fatalf("broken dump: %v %s %q", err, l.State, l.Error)
			}
			t.Log(l.Error)
			if engine == databases.Postgres {
				if after := must(c.count); after != before {
					t.Errorf("after a failed load %q, want %q", after, before)
				}
				if got := must([]string{"psql", "-At", "-U", "app", "-d", "postgres", "-c", "SELECT count(*) FROM pg_database WHERE datname LIKE 'app\\_sd%'"}); got != "0\n" {
					t.Errorf("a database stayed beside: %s", got)
				}
			}
		})
	}
}

// jobBox is a live database as ServerDock runs it, with the frame of a load around it.
type jobBox struct {
	name string // the container's
	g    *loadRig
	in   func(argv []string) (string, error)
	wait func()
}

// newJobBox starts the database of engine; extra is added to Redis's own command.
func newJobBox(t *testing.T, engine string, extra ...string) jobBox {
	t.Helper()
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	inst := hex.EncodeToString(b)
	var g *loadRig
	// A test that kills this process (loadproof) keeps the rig where it finds it again.
	if dir := os.Getenv("SD_KILL_DIR"); dir != "" {
		inst, g = os.Getenv("SD_KILL_INST"), newLoadRigIn(t, engine, dir)
	} else {
		g = newLoadRig(t, engine)
	}
	g.bucketTarget()
	ops := &itOps{Client: itAgent(t, inst, g.deps.S3Dial), t: t, inst: inst}
	g.deps.Ops = ops
	g.run.openKeyFn = nil

	tpl, _ := databases.TemplateFor(engine)
	if env := os.Getenv("SD_IT_MYSQL"); env != "" && engine == databases.MySQL && itImage == "" {
		tpl.Image = env
		if _, err := g.st.W.Exec(`UPDATE databases SET engine_version = ?`, env[strings.Index(env, ":")+1:][:3]); err != nil {
			t.Fatal(err)
		}
	}
	if itImage != "" {
		tpl.Image = itImage
	}
	if exec.Command("docker", "image", "inspect", tpl.Image).Run() != nil {
		itDocker(t, "pull", "-q", tpl.Image)
	}
	if _, err := g.st.W.Exec(`UPDATE deploys SET image_id = ? WHERE id = 7`, itDocker(t, "image", "inspect", "-f", "{{.Id}}", tpl.Image)); err != nil {
		t.Fatal(err)
	}
	live, err := deploy.Live(context.Background(), g.st, g.deps.Box, 1)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"run", "-d", "--network", "none", "--security-opt", "no-new-privileges", "--cap-drop", "NET_RAW", "--name", "sd-it-job-" + inst[:8]}
	for _, l := range []string{"managed=1", "instance=" + inst, "project=1", "service=1", "deploy=7", "attempt=1"} {
		args = append(args, "--label", "serverdock."+l)
	}
	for k, v := range live.Env {
		args = append(args, "-e", k+"="+v)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", "sd-it-job-"+inst[:8]).Run() })
	var ready []string
	switch engine {
	case databases.Redis:
		args = append(args, "-e", "REDISCLI_AUTH="+live.Env[tpl.PassVar], tpl.Image, "redis-server", "--requirepass", live.Env[tpl.PassVar])
		if len(extra) == 0 {
			extra = []string{"--appendonly", "no"}
		}
		args = append(args, extra...)
		ready = []string{"sh", "-c", "redis-cli ping | grep PONG"}
	default:
		if mb := databases.MemoryLimitMB(engine); mb > 0 {
			args = append(args, "--memory", strconv.Itoa(mb)+"m", "--memory-swap", strconv.Itoa(mb)+"m")
		}
		args = append(append(args, tpl.Image), tpl.Command...)
		switch engine {
		case databases.Postgres:
			ready = []string{"psql", "-h", "127.0.0.1", "-U", "app", "-d", "app", "-c", "SELECT 1"}
		case databases.MySQL:
			ready = []string{"sh", "-c", `mysql -h127.0.0.1 --protocol=tcp -uroot -p"$MYSQL_ROOT_PASSWORD" -e "SELECT 1"`}
		default:
			ready = []string{"bash", "-c", `[ "$(cat /proc/1/comm)" = mongod ] && mongosh --quiet --nodb --eval 'const c = connect("mongodb://127.0.0.1:27017/admin"); c.auth("app", process.env.MONGO_INITDB_ROOT_PASSWORD)'`}
		}
	}
	cid := itDocker(t, args...)
	in := func(argv []string) (string, error) {
		out, err := exec.Command("docker", append([]string{"exec", cid}, argv...)...).Output()
		return string(out), err
	}
	wait := func() {
		for i := 0; ; i++ {
			if _, err := in(ready); err == nil {
				return
			} else if i > 180 {
				t.Fatal("the database did not start")
			}
			time.Sleep(time.Second)
		}
	}
	wait()
	return jobBox{name: "sd-it-job-" + inst[:8], g: g, in: in, wait: wait}
}

// rdbOf is the RDB file of a Redis that was given these commands.
func rdbOf(t *testing.T, seed string) string {
	t.Helper()
	tpl, _ := databases.TemplateFor(databases.Redis)
	id := itDocker(t, "run", "-d", "--network", "none", tpl.Image)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", id).Run() })
	for i := 0; exec.Command("docker", "exec", id, "redis-cli", "ping").Run() != nil && i < 100; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	out, err := exec.Command("docker", "exec", id, "sh", "-c", seed+"\nredis-cli --rdb /tmp/d.rdb >/dev/null 2>&1 && cat /tmp/d.rdb").Output()
	if err != nil {
		t.Fatal(err)
	}
	// What the commands printed stands before the file.
	at := strings.Index(string(out), "REDIS0")
	if at < 0 {
		t.Fatal("no RDB file")
	}
	return string(out[at:])
}

// The count of the keys decides (D3 step 9): a file that holds keys and leaves none is a
// failed load, keys of every numbered database count, and a file that is empty or whose keys
// have all expired is not a failure.
func TestIntegrationRedisKeyCount(t *testing.T) {
	// Every kind of value, in two databases.
	const all = `redis-cli -n 3 set s v; redis-cli -n 3 set n 12345; redis-cli -n 3 set long "$(head -c 500 /dev/zero | tr '\0' a)";
		redis-cli -n 3 rpush l 1 2 3; for i in $(seq 1 200); do redis-cli -n 3 rpush biglist item-$i-$i; redis-cli -n 3 sadd bigset m$i; redis-cli -n 3 zadd bigz $i m$i; redis-cli -n 3 hset bigh f$i v$i; done;
		redis-cli -n 3 sadd ints 1 2 3; redis-cli -n 3 sadd words a b; redis-cli -n 3 zadd z 1.5 a; redis-cli -n 3 hset h f v;
		redis-cli -n 3 xadd st '*' f v; redis-cli -n 3 xgroup create st g 0; redis-cli -n 3 xreadgroup group g c1 count 1 streams st '>';
		redis-cli -n 3 hset ttlh f v g w; redis-cli -n 3 hexpire ttlh 100000 fields 1 f; redis-cli -n 3 set later v ex 100000`
	const allKeys = 15 // in database 3
	for _, c := range []struct {
		name, seed string
		extra      []string
		live       string // run in the live Redis first
		state      string
		keys       int64
		says       string
	}{
		{name: "only database 3", seed: all, state: loads.Done, keys: allKeys},
		{name: "databases 0 and 3", seed: "redis-cli set a 1; redis-cli -n 3 set b 2", state: loads.Done, keys: 2},
		{name: "empty file", seed: "true", state: loads.Done, keys: 0},
		{name: "all expired", seed: "redis-cli set a 1 px 9000", state: loads.Done, keys: 0},
		// A Redis started with appendonly yes that was switched off by hand does not read
		// dump.rdb at its next start, and says nothing.
		{name: "nothing arrives", seed: "redis-cli set a 1; redis-cli set b 2", extra: []string{"--appendonly", "yes"}, live: "redis-cli config set appendonly no",
			state: loads.Failed, says: "append-only file on"},
		// Switched on by hand: off again after the load's restart, and everything is there.
		{name: "appendonly was on", seed: "redis-cli set a 1; redis-cli -n 3 set b 2", live: "redis-cli config set appendonly yes; sleep 1", state: loads.Done, keys: 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			dump := rdbOf(t, c.seed)
			if c.name == "all expired" {
				time.Sleep(10 * time.Second) // alive when the file was made: Redis waits some seconds before it writes one
			}
			box := newJobBox(t, databases.Redis, c.extra...)
			if c.live != "" {
				if out, err := box.in([]string{"sh", "-c", c.live}); err != nil {
					t.Fatal(err, out)
				}
			}
			l, err := box.g.press(person(true), box.g.upload(dump), map[string]any{"no_other_apps": true})
			if l.State != c.state || (err == nil) != (c.state == loads.Done) || !strings.Contains(l.Error, c.says) {
				t.Fatalf("%v: %s %q %s", err, l.State, l.Error, l.Result)
			}
			var rep LoadReport
			_ = json.Unmarshal(l.Result, &rep)
			if c.name == "appendonly was on" {
				box.wait()
				if got, err := box.in([]string{"redis-cli", "config", "get", "appendonly"}); err != nil || got != "appendonly\nno\n" || !rep.AppendOnlyWasOn {
					t.Error(got, err, string(l.Result))
				}
			}
			if c.name == "all expired" && rep.Expired != 1 {
				t.Errorf("result %s", l.Result)
			}
			if c.state == loads.Done && rep.Keys != c.keys {
				t.Errorf("result %s, want %d keys", l.Result, c.keys)
			}
		})
	}
}
