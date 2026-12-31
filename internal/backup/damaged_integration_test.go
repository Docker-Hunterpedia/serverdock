//go:build integration

package backup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream/s3test"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// liveDB is one managed database in a real container, with a real agent and a bucket in memory.
type liveDB struct {
	t      *testing.T
	g      *rig
	bucket *s3test.Fake
	ops    *itOps
	engine string
	cid    string
	env    map[string]string
	// fault, when set, may answer a request to the storage in its place.
	fault atomic.Pointer[func(http.ResponseWriter, *http.Request) bool]
}

func newLiveDB(t *testing.T, engine string, ready []string) *liveDB {
	t.Helper()
	return newLiveDBOf(t, engine, "", ready)
}

// newLiveDBOf is newLiveDB with another image of the engine than the one new databases get.
// Without one, SD_IT_MYSQL_IMAGE picks MySQL's: CI runs the restore tests on MySQL 9 too.
func newLiveDBOf(t *testing.T, engine, image string, ready []string) *liveDB {
	t.Helper()
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	inst := hex.EncodeToString(b)
	g := newRig(t)
	g.database(engine)
	l := &liveDB{t: t, g: g, engine: engine}
	l.bucket = g.bucketTarget()
	g.ops.onRun = nil
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f := l.fault.Load(); f == nil || !(*f)(w, r) {
			l.bucket.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(front.Close)
	g.deps.S3Dial = func(bool) stream.DialFunc {
		return func(ctx context.Context, n, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, n, front.Listener.Addr().String())
		}
	}
	l.ops = &itOps{Client: itAgent(t, inst, g.deps.S3Dial), t: t, inst: inst}
	g.deps.Ops = l.ops
	g.run.openKeyFn = nil

	tpl, _ := databases.TemplateFor(engine)
	if image == "" && engine == databases.MySQL {
		image = os.Getenv("SD_IT_MYSQL_IMAGE")
	}
	if image != "" {
		tpl.Image = image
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
	l.env = live.Env
	args := []string{"run", "-d", "--network", "none", "--cap-drop", "NET_RAW", "--restart", "unless-stopped", "--name", "sd-rt-" + engine + "-" + inst[:8]} // as ServerDock makes it
	for _, label := range []string{"managed=1", "instance=" + inst, "project=1", "service=1", "deploy=7", "attempt=1"} {
		args = append(args, "--label", "serverdock."+label)
	}
	for k, v := range live.Env {
		args = append(args, "-e", k+"="+v)
	}
	t.Cleanup(func() {
		ids, _ := exec.Command("docker", "ps", "-aq", "--filter", "label=serverdock.instance="+inst).Output()
		for _, id := range strings.Fields(string(ids)) {
			_ = exec.Command("docker", "rm", "-f", "-v", id).Run()
		}
	})
	if engine == databases.Redis {
		args = append(args, "-e", "REDISCLI_AUTH="+live.Env[tpl.PassVar], tpl.Image, "redis-server", "--requirepass", live.Env[tpl.PassVar])
	} else {
		if mb := databases.MemoryLimitMB(engine); mb > 0 {
			args = append(args, "--memory", strconv.Itoa(mb)+"m", "--memory-swap", strconv.Itoa(mb)+"m")
		}
		args = append(append(args, tpl.Image), tpl.Command...)
	}
	l.cid = itDocker(t, args...)
	for i := 0; ; i++ {
		if _, err := l.sh(ready...); err == nil {
			return l
		} else if i > 180 {
			t.Fatal("the live database did not start")
		}
		time.Sleep(time.Second)
	}
}

func (l *liveDB) sh(argv ...string) (string, error) {
	out, err := exec.Command("docker", append([]string{"exec", l.cid}, argv...)...).Output()
	return strings.TrimSpace(string(out)), err
}

func (l *liveDB) must(argv ...string) string {
	l.t.Helper()
	out, err := l.sh(argv...)
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			l.t.Fatalf("%v: %s %s", err, out, ee.Stderr)
		}
		l.t.Fatal(err)
	}
	return out
}

// started is when the container was last started: a restore that never touched it leaves it.
func (l *liveDB) started() string {
	return itDocker(l.t, "inspect", "-f", "{{.State.Running}} {{.State.StartedAt}} {{.RestartCount}}", l.cid)
}

// restore asks for and runs a restore of backup 1.
func (l *liveDB) restore() error {
	l.t.Helper()
	return l.restoreOf(1)
}

func (l *liveDB) restoreOf(backup int64) error {
	l.t.Helper()
	out, err := l.g.call(admin(), "backups.restore", map[string]any{"service": "shop/db", "backup": backup}, "shop/db")
	if err != nil {
		l.t.Fatal(err)
	}
	return l.g.runJob(out.(QueuedOut).Job)
}

const itMongo = `mongosh --quiet --nodb --eval 'const c = connect("mongodb://127.0.0.1:27017/admin"); c.auth("app", process.env.MONGO_INITDB_ROOT_PASSWORD); const a = c.getSiblingDB("app"); `

// A damaged, incomplete, empty or wrong-key copy never touches the live data, for every
// engine. Each engine holds a few MB that do not compress, so that the copy has several
// encrypted chunks: what is wrong in a later one is met only after the first ones arrived.
func TestIntegrationDamagedCopyNeverTouchesLive(t *testing.T) {
	my := func(sql string) []string {
		return []string{"sh", "-c", `mysql -N -uroot -p"$MYSQL_ROOT_PASSWORD" app <<'SQL'` + "\n" + sql + "\nSQL\n"}
	}
	for _, c := range []struct {
		engine                     string
		ready, seed, sum, scribble []string // scribble changes the data after the backup
	}{
		{engine: databases.Postgres,
			ready: []string{"psql", "-h", "127.0.0.1", "-U", "app", "-d", "app", "-c", "SELECT 1"},
			seed: []string{"psql", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", "app", "-c",
				`CREATE TABLE a(id int primary key, b text); INSERT INTO a SELECT g, (SELECT string_agg(md5(random()::text || g || i), '') FROM generate_series(1, 32) i) FROM generate_series(1, 6000) g;
				CREATE TABLE z(id int primary key); INSERT INTO z SELECT generate_series(1, 100)`},
			sum:      []string{"psql", "-XAt", "-U", "app", "-d", "app", "-c", "SELECT (SELECT count(*)||' '||md5(string_agg(md5(a::text), '' ORDER BY id)) FROM a)||' '||(SELECT count(*) FROM z)"},
			scribble: []string{"psql", "-U", "app", "-d", "app", "-c", "DELETE FROM a WHERE id < 100; INSERT INTO z VALUES (1000)"}},
		{engine: databases.MySQL,
			ready: []string{"sh", "-c", `mysql -h127.0.0.1 --protocol=tcp -uroot -p"$MYSQL_ROOT_PASSWORD" -e "SELECT 1"`},
			seed: my(`CREATE TABLE a(id int primary key, b varbinary(1000)); SET SESSION cte_max_recursion_depth = 100000;
				INSERT INTO a WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 6000) SELECT i, RANDOM_BYTES(1000) FROM n;
				CREATE TABLE z(id int primary key); INSERT INTO z VALUES (1),(2),(3);`),
			sum:      my(`SELECT COUNT(*), SUM(CRC32(CONCAT(id, HEX(b)))) FROM a; SELECT COUNT(*) FROM z;`),
			scribble: my(`DELETE FROM a WHERE id < 100; INSERT INTO z VALUES (1000);`)},
		{engine: databases.Redis,
			ready:    []string{"sh", "-c", `redis-cli ping | grep PONG`},
			seed:     []string{"sh", "-c", `i=0; while [ $i -lt 5000 ]; do i=$((i+1)); printf 'SET k%d %s\n' $i "$(head -c 750 /dev/urandom | base64 | tr -d '\n')"; done | redis-cli >/dev/null`},
			sum:      []string{"redis-cli", "eval", "local k=redis.call('keys','*') table.sort(k) local s='' for _,n in ipairs(k) do s=redis.sha1hex(s..n..redis.call('get',n)) end return #k..' '..s", "0"},
			scribble: []string{"sh", "-c", `redis-cli del k1 k2 && redis-cli set later 1`}},
		{engine: databases.MongoDB,
			ready:    []string{"bash", "-c", `[ "$(cat /proc/1/comm)" = mongod ] && ` + itMongo + `print(1)'`},
			seed:     []string{"bash", "-c", itMongo + `const r = require("crypto"); a.u.insertMany(Array.from({length: 6000}, (_, i) => ({_id: i, b: r.randomBytes(1000).toString("base64")})))'`},
			sum:      []string{"bash", "-c", itMongo + `const h = require("crypto").createHash("md5"); let n = 0; a.u.find().sort({_id: 1}).forEach(d => { n++; h.update(d._id + d.b) }); print(n, h.digest("hex"))'`},
			scribble: []string{"bash", "-c", itMongo + `a.u.deleteMany({_id: {$lt: 100}}); a.later.insertOne({})'`}},
		{engine: databases.ClickHouse,
			ready: []string{"clickhouse-client", "-q", "SELECT 1"},
			seed: []string{"sh", "-c", `clickhouse-client -q "CREATE DATABASE app" && clickhouse-client -q "CREATE TABLE app.a (n UInt64, s String) ENGINE = MergeTree ORDER BY n" &&
				clickhouse-client -q "INSERT INTO app.a SELECT number, randomString(1000) FROM numbers(6000)"`},
			sum:      []string{"clickhouse-client", "-q", "SELECT count(), sum(cityHash64(n, s)) FROM app.a"},
			scribble: []string{"clickhouse-client", "-q", "INSERT INTO app.a SELECT number, 'later' FROM numbers(10)"}},
	} {
		t.Run(c.engine, func(t *testing.T) {
			if only := os.Getenv("SD_IT_ENGINE"); only != "" && only != c.engine {
				t.Skip("SD_IT_ENGINE is " + only)
			}
			l := newLiveDB(t, c.engine, c.ready)
			g := l.g
			l.must(c.seed...)
			seeded := l.must(c.sum...)
			g.manualBackup()
			var key string
			if err := g.st.R.QueryRow(`SELECT object_key FROM backups WHERE id = 1`).Scan(&key); err != nil {
				t.Fatal(err)
			}
			good := l.bucket.Object(key)
			if len(good) < 3<<20 {
				t.Fatalf("the copy is %d bytes: too small to have a middle chunk", len(good))
			}
			l.must(c.scribble...)
			live, started := l.must(c.sum...), l.started()
			if live == seeded {
				t.Fatal("the scribble changed nothing")
			}

			flip := func(at int) []byte {
				b := append([]byte(nil), good...)
				b[at] ^= 1
				return b
			}
			box, _ := secretbox.New([]byte(strings.Repeat("k", 32)))
			cases := []struct {
				name, want string
				object     []byte
				key        func()
			}{
				{name: "a byte changed at the start", object: flip(0), want: "not a ServerDock backup"},
				{name: "a byte changed in the first chunk", object: flip(200), want: "damaged"},
				{name: "a byte changed in the middle", object: flip(len(good) / 2), want: "damaged"},
				{name: "the last byte changed", object: flip(len(good) - 1), want: "damaged"},
				{name: "cut in the middle", object: good[:len(good)/2], want: "incomplete"},
				{name: "the last byte cut off", object: good[:len(good)-1], want: "incomplete"},
				{name: "a byte added at the end", object: append(append([]byte(nil), good...), 0), want: "damaged"},
				{name: "empty", object: []byte{}, want: "not a ServerDock backup"},
				{name: "another master key", object: good, want: "master key", key: func() { g.deps.OpenWrapped = box.Open }},
				{name: "another data key", object: good, want: "damaged", key: func() {
					g.run.openKeyFn = func(context.Context, target, string) ([]byte, error) { return make([]byte, 32), nil }
				}},
			}
			for _, k := range cases {
				l.bucket.Lock()
				l.bucket.Objects[key] = k.object
				l.bucket.Unlock()
				if k.key != nil {
					k.key()
				}
				err := l.restore()
				g.deps.OpenWrapped, g.run.openKeyFn = nil, nil
				var state, why, attention string
				if serr := g.st.R.QueryRow(`SELECT state, COALESCE(error, '') FROM restores ORDER BY id DESC LIMIT 1`).Scan(&state, &why); serr != nil {
					t.Fatal(serr)
				}
				g.st.R.QueryRow(`SELECT COALESCE(needs_attention, '') FROM services WHERE id = 1`).Scan(&attention)
				t.Logf("%s: %s", k.name, why)
				if err == nil || state != "failed" {
					t.Errorf("%s: the job did not fail: %v, %s", k.name, err, state)
				}
				if !strings.HasPrefix(why, "nothing was restored: ") || !strings.Contains(why, k.want) || attention != "" {
					t.Errorf("%s: the reason %q (want %q), attention %q", k.name, why, k.want, attention)
				}
				if now, serr := l.sh(c.sum...); serr != nil || now != live {
					t.Errorf("%s: the live data changed or the database does not answer: %v, %q, was %q", k.name, serr, now, live)
				}
				if now := l.started(); now != started {
					t.Errorf("%s: the live container was touched: %s, was %s", k.name, now, started)
				}
				if t.Failed() {
					// Put the database back for the next case, so that each is judged by itself.
					live, started = l.must(c.sum...), l.started()
				}
			}

			// The whole copy still restores.
			l.bucket.Lock()
			l.bucket.Objects[key] = good
			l.bucket.Unlock()
			if err := l.restore(); err != nil {
				t.Fatal(err)
			}
			if now := l.must(c.sum...); now != seeded {
				t.Errorf("after the restore: %q, was %q", now, seeded)
			}
		})
	}
}
