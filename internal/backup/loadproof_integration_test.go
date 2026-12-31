//go:build integration

package backup

// The proofs of plan 0057 that need a real database and, for some, a real kill of the process.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
)

// itImage, when set, is the image of the database a test starts instead of the template's.
var itImage string

// proofOps is the agent with a place to step in before and after each step of a load.
type proofOps struct {
	*itOps
	db            string // when set, the database every step works on
	before, after func(step string)
	cut           func(w io.Writer) io.Writer
	failed        bool // the program that loads "fails" after it did its work
}

func (o *proofOps) at(f func(string), step string) {
	if f != nil {
		f(step)
	}
}

func (o *proofOps) DatabaseLoad(ctx context.Context, a agentops.LoadArgs) (agentops.LoadInfo, error) {
	if o.db != "" {
		a.DB = o.db
	}
	o.at(o.before, a.Step)
	res, err := o.itOps.DatabaseLoad(ctx, a)
	o.at(o.after, a.Step)
	return res, err
}

func (o *proofOps) DatabaseLoadIn(ctx context.Context, a agentops.LoadArgs, produce func(io.Writer) error) (agentops.LoadResult, error) {
	if o.db != "" {
		a.DB = o.db
	}
	o.at(o.before, "load")
	res, err := o.itOps.DatabaseLoadIn(ctx, a, func(w io.Writer) error {
		if o.cut != nil {
			w = o.cut(w)
		}
		return produce(w)
	})
	o.at(o.after, "load")
	if o.failed && err == nil {
		res.Code = 2
	}
	return res, err
}

func (b jobBox) ops() *proofOps {
	o := &proofOps{itOps: b.g.deps.Ops.(*itOps)}
	b.g.deps.Ops = o
	return o
}

func (b jobBox) must(t *testing.T, argv ...string) string {
	t.Helper()
	out, err := b.in(argv)
	if err != nil {
		t.Fatalf("%v: %v %s", argv[len(argv)-1], err, out)
	}
	return out
}

func pg(db, sql string) []string {
	return []string{"psql", "-At", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", db, "-c", sql}
}

func my(sql string) []string {
	return []string{"sh", "-c", `mysql -N -uroot -p"$MYSQL_ROOT_PASSWORD" app -e "$1" 2>/dev/null`, "my", sql}
}

func mongo(js string) []string {
	return []string{"bash", "-c", `mongosh --quiet --nodb --eval 'const c = connect("mongodb://127.0.0.1:27017/admin"); c.auth("app", process.env.MONGO_INITDB_ROOT_PASSWORD); ` + js + `'`}
}

func pgText(body string) string {
	return "--\n-- PostgreSQL database dump\n--\n\n" + body + "\n\n--\n-- PostgreSQL database dump complete\n--\n"
}

func myText(body string) string {
	return "-- MySQL dump 10.13\n--\n-- Server version\t8.4.6\n\n" + body + "\n\n-- Dump completed on 2026-12-01\n"
}

var noApps = map[string]any{"no_other_apps": true}

// TestHelperLoadKill is the ServerDock that is killed: it presses Load and ends itself with
// SIGKILL at the point it was given. It does nothing when run by itself.
func TestHelperLoadKill(t *testing.T) {
	point := os.Getenv("SD_KILL")
	if point == "" {
		t.Skip("run by TestIntegrationLoadKill")
	}
	engine := os.Getenv("SD_KILL_ENGINE")
	box := newJobBox(t, engine)
	die := func() {
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		time.Sleep(time.Minute)
	}
	o := box.ops()
	var dump string
	switch engine {
	case databases.Postgres:
		box.must(t, pg("app", "CREATE TABLE t(n int); INSERT INTO t SELECT generate_series(1, 500)")...)
		// A client that connects again and again, through the whole exchange.
		itDocker(t, "exec", "-d", "sd-it-job-"+os.Getenv("SD_KILL_INST")[:8], "sh", "-c", `while :; do psql -U app -d app -c "SELECT pg_sleep(0.2)" >/dev/null 2>&1; done`)
		dump = pgText("CREATE TABLE public.u (n int);\nINSERT INTO public.u VALUES (1);")
		if point == "loading" {
			dump = pgText("CREATE TABLE public.u (n int);\nSELECT pg_sleep(60);")
		}
	case databases.MySQL:
		box.must(t, my("CREATE TABLE t(n int); INSERT INTO t VALUES (1),(2)")...)
		dump = myText("CREATE TABLE u (n int);\nSELECT SLEEP(60);")
	case databases.Redis:
		box.must(t, "sh", "-c", "redis-cli set a 1 && redis-cli set b 2 && redis-cli set c 3")
		dump = box.must(t, "sh", "-c", "redis-cli set big \"$(head -c 72000 /dev/urandom | base64 -w0)\" >/dev/null && redis-cli --rdb /tmp/dump.rdb >/dev/null && cat /tmp/dump.rdb")
		box.must(t, "redis-cli", "del", "big")
	}
	switch step, when, _ := strings.Cut(point, " "); {
	case point == "loading":
		o.before = func(s string) {
			if s == "load" {
				time.AfterFunc(6*time.Second, die)
			}
		}
	case point == "cut":
		o.cut = func(w io.Writer) io.Writer { return &killHalf{w: w, at: 50_000, die: die} }
	default:
		f := func(s string) {
			if s == step {
				die()
			}
		}
		if when == "before" {
			o.before = f
		} else {
			o.after = f
		}
	}
	l, err := box.g.press(person(true), box.g.upload(dump), noApps)
	t.Fatal("not killed:", err, l.State, l.Error)
}

type killHalf struct {
	w     io.Writer
	n, at int
	die   func()
}

func (k *killHalf) Write(p []byte) (int, error) {
	if k.n+len(p) >= k.at {
		_, _ = k.w.Write(p[:max(0, k.at-k.n)])
		time.Sleep(2 * time.Second)
		k.die()
	}
	n, err := k.w.Write(p)
	k.n += n
	return n, err
}

// Every row of D6 that changes a database, with a real kill of the process.
func TestIntegrationLoadKill(t *testing.T) {
	for _, c := range []struct{ engine, point, state string }{
		{databases.Postgres, "loading", loads.Failed},
		{databases.Postgres, "exchange before", loads.Failed},
		{databases.Postgres, "exchange after", loads.Done},
		{databases.Postgres, "drop_old before", loads.Done},
		{databases.Postgres, "drop_old after", loads.Done},
		{databases.MySQL, "loading", loads.Incomplete},
		{databases.MySQL, "loading, then dropped", loads.Incomplete},
		{databases.Redis, "load before", loads.Incomplete},
		{databases.Redis, "cut", loads.Incomplete},
		{databases.Redis, "load after", loads.Incomplete},
	} {
		t.Run(c.engine+" "+c.point, func(t *testing.T) {
			b := make([]byte, 16)
			_, _ = rand.Read(b)
			inst, dir := hex.EncodeToString(b), t.TempDir()
			name := "sd-it-job-" + inst[:8]
			t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() })
			point, dropped := strings.CutSuffix(c.point, ", then dropped")
			cmd := exec.Command(os.Args[0], "-test.run=^TestHelperLoadKill$", "-test.v", "-test.timeout=5m")
			cmd.Env = append(os.Environ(), "SD_KILL="+point, "SD_KILL_ENGINE="+c.engine, "SD_KILL_DIR="+dir, "SD_KILL_INST="+inst, "TMPDIR="+t.TempDir())
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("the helper was not killed: %v\n%s", err, out)
			}
			box := jobBox{in: func(argv []string) (string, error) {
				o, err := exec.Command("docker", append([]string{"exec", name}, argv...)...).Output()
				return string(o), err
			}}
			if dropped {
				// As a kill between DROP DATABASE and CREATE DATABASE leaves it.
				box.must(t, my("DROP DATABASE app")[0], "-c", `mysql -uroot -p"$MYSQL_ROOT_PASSWORD" -e "DROP DATABASE app"`)
			}
			// ServerDock starts again.
			g := newRigIn(t, dir)
			g.ops.deploy = "7"
			store := newLoadStore(g, dir)
			g.deps.Ops = &itOps{Client: itAgent(t, inst, g.deps.S3Dial), t: t, inst: inst}
			al, err := audit.New(g.st, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			// As a start does before it settles: the jobs of the last boot are over.
			if _, err := deploy.ResolveInterrupted(context.Background(), g.st, "the-next-boot", time.Now(), al); err != nil {
				t.Fatal(err)
			}
			settle, err := g.run.SettleLoads(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			settle(context.Background())
			var id string
			if err := g.st.R.QueryRow(`SELECT id FROM loads`).Scan(&id); err != nil {
				t.Fatal(err)
			}
			l, err := store.Get(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("stage %s: %s %q", l.Stage, l.State, l.Error)
			if l.State != c.state {
				t.Fatalf("%s %q, want %s", l.State, l.Error, c.state)
			}
			if p, err := store.Path(id); err == nil {
				if _, err := os.Stat(p); err == nil {
					t.Error("the file stayed")
				}
			}
			switch c.engine {
			case databases.Postgres:
				table, rows := "t", "500\n"
				if c.state == loads.Done {
					table, rows = "u", "1\n"
				}
				if got := box.must(t, pg("app", "SELECT count(*) FROM "+table)...); got != rows {
					t.Errorf("%s holds %q", table, got)
				}
				if got := box.must(t, pg("postgres", "SELECT count(*) FROM pg_database WHERE datname LIKE 'app\\_sd%' OR datname LIKE 'sdload%'")...); got != "0\n" {
					t.Errorf("a database stayed beside: %s", got)
				}
			case databases.MySQL:
				box.must(t, my("SELECT 1")...)
			case databases.Redis:
				if got := box.must(t, "redis-cli", "ping"); got != "PONG\n" {
					t.Errorf("redis: %q", got)
				}
			}
		})
	}
}

// After a load that left the database incomplete, the backup of before it puts all back.
func TestIntegrationLoadPutBack(t *testing.T) {
	for _, c := range []struct {
		name, engine, image string
		seed, count, dump   []string
	}{
		{"mysql", databases.MySQL, "", my("CREATE TABLE t(n int); INSERT INTO t VALUES (1),(2),(3)"), my("SELECT count(*) FROM t"),
			[]string{"sh", "-c", `mysqldump -uroot -p"$MYSQL_ROOT_PASSWORD" app 2>/dev/null`}},
		{"mongodb", databases.MongoDB, "", mongo(`c.getSiblingDB("app").t.insertMany([{n:1},{n:2},{n:3}])`), mongo(`print(c.getSiblingDB("app").t.countDocuments())`),
			[]string{"bash", "-c", `mongodump --quiet --archive --gzip -u app -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin --db app`}},
		{"redis", databases.Redis, "", []string{"sh", "-c", "redis-cli set a 1 && redis-cli set b 2 && redis-cli set c 3"}, []string{"redis-cli", "dbsize"},
			[]string{"sh", "-c", "redis-cli --rdb /tmp/dump.rdb >/dev/null && cat /tmp/dump.rdb"}},
		{"redis 6.2", databases.Redis, "redis:6.2-alpine", []string{"sh", "-c", "redis-cli set a 1 && redis-cli set b 2 && redis-cli set c 3"}, []string{"redis-cli", "dbsize"},
			[]string{"sh", "-c", "redis-cli --rdb /tmp/dump.rdb >/dev/null && cat /tmp/dump.rdb"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			itImage = c.image
			defer func() { itImage = "" }()
			box := newJobBox(t, c.engine)
			box.must(t, c.seed...)
			want := box.must(t, c.count...)
			dump := box.must(t, c.dump...)

			// A load that works, on this version.
			l, err := box.g.press(person(true), box.g.upload(dump), noApps)
			box.wait()
			if err != nil || l.State != loads.Done {
				t.Fatal(err, l.State, l.Error)
			}
			if got := box.must(t, c.count...); got != want {
				t.Fatalf("after the load %q, want %q", got, want)
			}

			o := box.ops()
			o.failed = true
			l, err = box.g.press(person(true), box.g.upload(dump), noApps)
			box.wait()
			if err == nil || l.State != loads.Incomplete || l.PreBackup == 0 {
				t.Fatal(err, l.State, l.Error)
			}
			t.Log(l.Error)
			q, err := box.g.call(person(true), "backups.restore", map[string]any{"service": "shop/db", "backup": l.PreBackup}, "shop/db")
			if err != nil {
				t.Fatal(err)
			}
			job := q.(QueuedOut).Job
			box.g.st.W.Exec(`UPDATE jobs SET state = 'running' WHERE id = ?`, job)
			if err := box.g.runJob(job); err != nil {
				t.Fatal(err)
			}
			box.wait()
			if got := box.must(t, c.count...); got != want {
				t.Errorf("after putting back %q, want %q", got, want)
			}
		})
	}
}

// What counts as empty, the two ends of the supported PostgreSQL versions, and a database
// that is called postgres.
func TestIntegrationLoadPostgresShapes(t *testing.T) {
	u := pgText("CREATE TABLE public.u (n int);\nINSERT INTO public.u VALUES (1);")
	for _, c := range []struct {
		name, image, db, seed string
		backup                bool
	}{
		{"another schema only", "", "app", "CREATE SCHEMA s; CREATE TABLE s.t(n int)", true},
		{"large objects only", "", "app", "SELECT lo_create(1)", true},
		{"a database called postgres", "", "postgres", "", false},
		{"PostgreSQL 14", "postgres:14-alpine", "app", "CREATE TABLE t(n int)", true},
		{"PostgreSQL 18", "postgres:18.7-alpine", "app", "CREATE TABLE t(n int)", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			itImage = c.image
			defer func() { itImage = "" }()
			box := newJobBox(t, databases.Postgres)
			if c.db != "app" {
				box.ops().db = c.db
			}
			if c.seed != "" {
				box.must(t, pg(c.db, c.seed)...)
			}
			l, err := box.g.press(person(true), box.g.upload(u), noApps)
			if err != nil || l.State != loads.Done {
				t.Fatal(err, l.State, l.Error)
			}
			if c.backup != (l.PreBackup != 0) {
				t.Errorf("backup %d", l.PreBackup)
			}
			if got := box.must(t, pg(c.db, "SELECT count(*) FROM public.u")...); got != "1\n" {
				t.Errorf("u holds %q", got)
			}
		})
	}
}

// Views and procedures of root arrive, and of an archive with several databases the chosen one.
func TestIntegrationLoadShapes(t *testing.T) {
	t.Run("mysql view and procedure of root", func(t *testing.T) {
		box := newJobBox(t, databases.MySQL)
		box.must(t, my("CREATE TABLE t(n int); INSERT INTO t VALUES (7); CREATE VIEW v AS SELECT n FROM t; CREATE PROCEDURE p() SELECT n FROM t")...)
		dump := box.must(t, "sh", "-c", `mysqldump --routines --triggers --no-tablespaces -uroot -p"$MYSQL_ROOT_PASSWORD" app 2>/dev/null`)
		box.must(t, my("DROP VIEW v; DROP PROCEDURE p; DROP TABLE t")...)
		l, err := box.g.press(person(true), box.g.upload(dump), noApps)
		if err != nil || l.State != loads.Done {
			t.Fatal(err, l.State, l.Error)
		}
		if got := box.must(t, my("SELECT n FROM v; CALL p()")...); got != "7\n7\n" {
			t.Errorf("%q", got)
		}
	})
	t.Run("mongodb archive with several databases", func(t *testing.T) {
		box := newJobBox(t, databases.MongoDB)
		box.must(t, mongo(`c.getSiblingDB("one").t.insertOne({n:1}); c.getSiblingDB("two").t.insertMany([{n:1},{n:2}])`)...)
		dump := box.must(t, "bash", "-c", `mongodump --quiet --archive -u app -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin`)
		l, err := box.g.press(person(true), box.g.upload(dump), map[string]any{"no_other_apps": true, "source": "two"})
		if err != nil || l.State != loads.Done {
			t.Fatal(err, l.State, l.Error)
		}
		if got := box.must(t, mongo(`print(c.getSiblingDB("app").t.countDocuments())`)...); got != "2\n" {
			t.Errorf("app holds %q", got)
		}
	})
}

// The whole way of a state backup made during a load: restored later and started, the live
// database keeps what the apps wrote since.
func TestIntegrationRestoredStateBackupTouchesNoDatabase(t *testing.T) {
	box := newJobBox(t, databases.MySQL)
	id := box.g.cutAt(databases.MySQL, stageLoading, true)
	box.must(t, my("CREATE TABLE since(n int); INSERT INTO since VALUES (1),(2)")...)
	g := newRigIn(t, stateRestored(t, box.g.st))
	g.ops.deploy = "7"
	old := box.g.deps.Ops.(*itOps)
	g.deps.Ops = &itOps{Client: itAgent(t, old.inst, g.deps.S3Dial), t: t, inst: old.inst}
	g.deps.LoadRetry, g.deps.LoadSettleFor = time.Second, time.Minute
	store := newLoadStore(g, t.TempDir())
	al, err := audit.New(g.st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := deploy.ResolveInterrupted(context.Background(), g.st, "the-next-boot", time.Now(), al); err != nil {
		t.Fatal(err)
	}
	settle, err := g.run.SettleLoads(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	settle(context.Background())
	if got := box.must(t, my("SELECT count(*) FROM since")...); got != "2\n" {
		t.Errorf("the live database holds %q", got)
	}
	if l, err := store.Get(context.Background(), id); err != nil || l.State != loads.Failed {
		t.Error(err, l.State, l.Error)
	}
}
