//go:build integration

package backup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func itDocker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

// itOps is the real agent, with what a test needs to break and to see.
type itOps struct {
	*agentops.Client
	t       *testing.T
	inst    string
	dump    []string // when set, the backup "dumps" with this instead: a damaged dump
	noEnd   bool     // the process is gone: nothing removes the container
	onLoad  func()
	volumes []string // the anonymous volumes of every test container

	wrongDump, wrongRestore bool // the next backup or restore signs in with a wrong password
	oldMySQLDump            bool // copies are made as before transaction ids were left out
}

// wrong replaces the password in a dump's environment.
func wrong(env []string) []string {
	out := slices.Clone(env)
	for i, e := range out {
		if name, _, _ := strings.Cut(e, "="); strings.HasSuffix(name, "PASSWORD") {
			out[i] = name + "=not-the-password"
		}
	}
	return out
}

func (o *itOps) BackupRestore(ctx context.Context, a agentops.BackupArgs) (agentops.BackupResult, error) {
	if o.wrongRestore {
		a.Dump.Env = wrong(a.Dump.Env)
	}
	return o.Client.BackupRestore(ctx, a)
}

func (o *itOps) BackupRun(ctx context.Context, a agentops.BackupArgs) (agentops.BackupResult, error) {
	if o.dump != nil {
		a.Dump.Cmd = o.dump
	}
	if o.wrongDump {
		a.Dump.Env = wrong(a.Dump.Env)
	}
	if o.oldMySQLDump {
		n := len(a.Dump.Cmd)
		a.Dump.Cmd = slices.DeleteFunc(slices.Clone(a.Dump.Cmd), func(s string) bool { return s == "--loose-set-gtid-purged=OFF" })
		if len(a.Dump.Cmd) != n-1 {
			o.t.Fatal("the dump command has no flag for transaction ids to leave out")
		}
	}
	return o.Client.BackupRun(ctx, a)
}

func (o *itOps) RestoreTestStart(ctx context.Context, a agentops.RestoreTestStartArgs) (string, error) {
	id, err := o.Client.RestoreTestStart(ctx, a)
	if err == nil {
		got := itDocker(o.t, "inspect", "-f", `{{.HostConfig.NetworkMode}} {{.HostConfig.RestartPolicy.Name}} {{len .HostConfig.PortBindings}} {{len .HostConfig.Binds}} {{.HostConfig.LogConfig.Type}} {{len .Config.Labels}}`, id)
		// The labels of the image, if it has any, are counted too: it must be ours only.
		// Some images have labels of their own, none of them one of ours.
		own, _ := strconv.Atoi(itDocker(o.t, "image", "inspect", "-f", "{{len .Config.Labels}}", a.ImageID))
		if got != "none no 0 0 none "+strconv.Itoa(3+own) {
			o.t.Errorf("the test container: %s", got)
		}
		for _, m := range strings.Fields(itDocker(o.t, "inspect", "-f", `{{range .Mounts}}{{.Type}}:{{.Name}} {{end}}`, id)) {
			name, ok := strings.CutPrefix(m, "volume:")
			if !ok || len(name) != 64 {
				o.t.Errorf("a mount that is no anonymous volume: %s", m)
			}
			o.volumes = append(o.volumes, name)
		}
	}
	return id, err
}

func (o *itOps) RestoreTestLoad(ctx context.Context, a agentops.RestoreTestLoadArgs) error {
	if o.onLoad != nil {
		o.onLoad()
	}
	return o.Client.RestoreTestLoad(ctx, a)
}

func (o *itOps) RestoreTestEnd(ctx context.Context, test int64) (int, error) {
	if o.noEnd && test != 0 {
		return 0, errors.New("the process was killed")
	}
	return o.Client.RestoreTestEnd(ctx, test)
}

func (o *itOps) left() string {
	return itDocker(o.t, "ps", "-aq", "--filter", "label=serverdock.instance="+o.inst, "--filter", "label="+agentops.LabelRestoreTest)
}

// clean fails when a test container or one of its anonymous volumes is still there.
func (o *itOps) clean(when string) {
	o.t.Helper()
	if l := o.left(); l != "" {
		o.t.Errorf("%s: containers left: %s", when, l)
	}
	if len(o.volumes) == 0 {
		o.t.Errorf("%s: no anonymous volume was seen", when)
	}
	for _, v := range o.volumes {
		if exec.Command("docker", "volume", "inspect", v).Run() == nil {
			o.t.Errorf("%s: the volume %s is left", when, v)
		}
	}
}

func itAgent(t *testing.T, inst string, dial func(bool) stream.DialFunc) *agentops.Client {
	t.Helper()
	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = dockerapi.DefaultSocket
	}
	docker := dockerapi.New(sock)
	t.Cleanup(docker.Close)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ops, err := agentops.Handlers(agentops.Deps{Docker: docker, Instance: inst, CheckCreate: policy.CheckCreateAgent, PanelOps: agentops.PanelOps, Log: log,
		S3Dial: dial,
		// As the server wires it: every kind of target but a local folder, which no test here has.
		OpenTarget: func(t agentops.TargetArgs) (stream.Target, error) { return targets.Open(t, targets.Env{Dial: dial}) }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := hub.New(ctx, log)
	a, b := net.Pipe()
	var wg sync.WaitGroup
	wg.Go(func() { _ = h.Attach(ctx, hub.LocalID, a, 0) })
	wg.Go(func() {
		_ = agent.Serve(ctx, b, agent.Config{Logs: docker, Version: "t", Mode: agent.ModeLocal, Ops: ops}, 0, log)
	})
	t.Cleanup(func() { cancel(); wg.Wait() })
	for range 500 {
		if s, ok := h.Get(hub.LocalID); ok {
			<-s.HelloDone()
			return agentops.NewClient(s)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("agent did not attach")
	return nil
}

// A restore test against real Docker, for each engine: a real backup of a live database
// passes and is counted, a damaged dump fails, a test cut off by a kill leaves a container
// that the next start finds by its label, and nothing stays behind after any of them: no
// container and no volume. The live database is as it was.
func TestIntegrationRestoreTest(t *testing.T) {
	for _, c := range []struct {
		engine       string
		ready, count []string // run in the live container
		seed         string   // ~ is a backtick
		want         string
		dump         []string
		damage       string // then the backup is restored over it, and count is as before
	}{
		{engine: databases.Postgres,
			ready: []string{"psql", "-h", "127.0.0.1", "-U", "app", "-d", "app", "-c", "SELECT 1"},
			seed: `psql -v ON_ERROR_STOP=1 -U app -d app -c "CREATE ROLE reader; CREATE EXTENSION pg_trgm; CREATE TABLE users(id serial primary key, email text, doc jsonb);
				INSERT INTO users(email, doc) SELECT 'u' || g, '{}' FROM generate_series(1, 5000) g; GRANT SELECT ON users TO reader; CREATE VIEW v AS SELECT * FROM users;
				CREATE SCHEMA \"Odd 'one'\"; CREATE TABLE \"Odd 'one'\".\"a;b\"(x bytea); CREATE TABLE empty_one(id int)"`,
			count: []string{"psql", "-At", "-U", "app", "-d", "app", "-c", "SELECT count(*) FROM users"},
			want:  "3 tables", dump: []string{"sh", "-c", "pg_dump -Fc -U app -d app | head -c 3000"}},
		{engine: databases.MySQL,
			ready: []string{"sh", "-c", `mysql -h127.0.0.1 --protocol=tcp -uroot -p"$MYSQL_ROOT_PASSWORD" -e "SELECT 1"`},
			seed: `mysql -uroot -p"$MYSQL_ROOT_PASSWORD" app <<'SQL'
				CREATE TABLE users(id int auto_increment primary key, email varchar(90), b blob); INSERT INTO users(email, b) VALUES ('a', x'00ff'), ('b', NULL);
				CREATE TABLE ~odd ~~name; x~(id int); CREATE DEFINER='app'@'%' VIEW v AS SELECT id FROM users; CREATE TRIGGER t BEFORE INSERT ON users FOR EACH ROW SET NEW.email = 'x';
SQL
`,
			count: []string{"sh", "-c", `mysql -N -uroot -p"$MYSQL_ROOT_PASSWORD" app -e "SELECT count(*) FROM users" 2>/dev/null`},
			want:  "2 tables", dump: []string{"echo", "CREATE TABLE half(id int); INSERT INTO"}},
		{engine: databases.Redis,
			ready: []string{"sh", "-c", `redis-cli ping | grep PONG`},
			seed:  `redis-cli set a 1 && redis-cli set b 2 && redis-cli rpush l 1 2 3`,
			count: []string{"redis-cli", "dbsize"},
			want:  "3 keys", dump: []string{"echo", "REDIS0011 this is no dump"}},
		{engine: databases.MongoDB,
			ready: []string{"bash", "-c", `[ "$(cat /proc/1/comm)" = mongod ] && mongosh --quiet --nodb --eval 'const c = connect("mongodb://127.0.0.1:27017/admin"); c.auth("app", process.env.MONGO_INITDB_ROOT_PASSWORD); const a = c.getSiblingDB("app"); print(1)' `},
			seed:  `mongosh --quiet --nodb --eval 'const c = connect("mongodb://127.0.0.1:27017/admin"); c.auth("app", process.env.MONGO_INITDB_ROOT_PASSWORD); const a = c.getSiblingDB("app"); a.users.insertMany(Array.from({length: 5000}, (_, i) => ({n: i}))); a.users.createIndex({n: 1}); a.createCollection("odd name; x"); a.createView("v", "users", [])'`,
			count: []string{"bash", "-c", `mongosh --quiet --nodb --eval 'const c = connect("mongodb://127.0.0.1:27017/admin"); c.auth("app", process.env.MONGO_INITDB_ROOT_PASSWORD); const a = c.getSiblingDB("app"); print(a.users.countDocuments(), a.users.getIndexes().length)' `},
			want:  "2 collections", dump: []string{"echo", "this is no archive"},
			damage: `mongosh --quiet --nodb --eval 'const c = connect("mongodb://127.0.0.1:27017/admin"); c.auth("app", process.env.MONGO_INITDB_ROOT_PASSWORD); const a = c.getSiblingDB("app"); a.users.deleteMany({n: {$lt: 100}}); a.users.dropIndexes(); a.later.insertOne({})'`},
		{engine: databases.ClickHouse,
			ready: []string{"clickhouse-client", "-q", "SELECT 1"},
			seed: `clickhouse-client -q "CREATE DATABASE app" && clickhouse-client -q "CREATE TABLE app.users (n UInt64, s String) ENGINE = MergeTree ORDER BY n" &&
				clickhouse-client -q "INSERT INTO app.users SELECT number, toString(number) FROM numbers(5000)" &&
				clickhouse-client -q 'CREATE TABLE app.~odd name; x~ (n UInt8) ENGINE = Log' && clickhouse-client -q "CREATE VIEW app.v AS SELECT n FROM app.users"`,
			count: []string{"clickhouse-client", "-q", "SELECT count(), sum(n) FROM app.users"},
			want:  "3 tables", dump: []string{"echo", "this is no tar"},
			damage: `clickhouse-client -q "TRUNCATE TABLE app.users" && clickhouse-client -q "CREATE TABLE app.later (n UInt8) ENGINE = Log"`},
	} {
		t.Run(c.engine, func(t *testing.T) {
			b := make([]byte, 16)
			_, _ = rand.Read(b)
			inst := hex.EncodeToString(b)
			g := newRig(t)
			g.database(c.engine)
			g.bucketTarget()
			g.deps.MemAvailable = func() (uint64, bool) { return 64 << 30, true }
			ops := &itOps{Client: itAgent(t, inst, g.deps.S3Dial), t: t, inst: inst}
			g.deps.Ops = ops
			g.run.openKeyFn = nil

			tpl, _ := databases.TemplateFor(c.engine)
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
			args := []string{"run", "-d", "--network", "none", "--name", "sd-it-live-" + inst[:8]}
			for _, l := range []string{"managed=1", "instance=" + inst, "project=1", "service=1", "deploy=7", "attempt=1"} {
				args = append(args, "--label", "serverdock."+l)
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
			if c.engine == databases.Redis {
				args = append(args, "-e", "REDISCLI_AUTH="+live.Env[tpl.PassVar], tpl.Image, "redis-server", "--requirepass", live.Env[tpl.PassVar])
			} else {
				if mb := databases.MemoryLimitMB(c.engine); mb > 0 {
					args = append(args, "--memory", strconv.Itoa(mb)+"m", "--memory-swap", strconv.Itoa(mb)+"m")
				}
				args = append(append(args, tpl.Image), tpl.Command...)
			}
			cid := itDocker(t, args...)
			inLive := func(argv ...string) ([]byte, error) {
				return exec.Command("docker", append([]string{"exec", cid}, argv...)...).CombinedOutput()
			}
			for i := 0; ; i++ {
				if _, err := inLive(c.ready...); err == nil {
					break
				} else if i > 120 {
					t.Fatal("the live database did not start")
				}
				time.Sleep(time.Second)
			}
			if out, err := inLive("sh", "-c", strings.ReplaceAll(c.seed, "~", "`")); err != nil {
				t.Fatalf("seed: %v %s", err, out)
			}
			before, err := inLive(c.count...)
			if err != nil {
				t.Fatalf("count: %v %s", err, before)
			}

			// 1. A real backup passes.
			g.manualBackup()
			if err := g.test(map[string]any{}); err != nil {
				t.Fatal(err)
			}
			if l := g.lastTest(); l.State != "passed" || l.Detail != c.want {
				t.Fatalf("%+v", l)
			}
			ops.clean("after a pass")

			if c.damage != "" {
				if out, err := inLive("sh", "-c", c.damage); err != nil {
					t.Fatalf("damage: %v %s", err, out)
				}
				restore := func() error {
					out, err := g.call(admin(), "backups.restore", map[string]any{"service": "shop/db", "backup": 1}, "shop/db")
					if err != nil {
						t.Fatal(err)
					}
					return g.runJob(out.(QueuedOut).Job)
				}
				// A wrong password fails, and a refused restore changes nothing.
				damaged, _ := inLive(c.count...)
				ops.wrongRestore = true
				if err := restore(); err == nil {
					t.Error("a restore with a wrong password worked")
				}
				ops.wrongRestore, ops.wrongDump = false, true
				q, err := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
				if err != nil {
					t.Fatal(err)
				}
				if err := g.runJob(q.(QueuedOut).Job); err == nil {
					t.Error("a backup with a wrong password worked")
				}
				ops.wrongDump = false
				if now, err := inLive(c.count...); err != nil || string(now) != string(damaged) {
					t.Errorf("after the refused restore: %v, %q before, %q after", err, damaged, now)
				}
				if err := restore(); err != nil {
					t.Fatal(err)
				}
				if after, err := inLive(c.count...); err != nil || string(after) != string(before) {
					t.Errorf("after the restore: %v, %q before, %q after", err, before, after)
				}
				// What was made after the backup is gone with the dropped database.
				if out, _ := inLive(c.count...); strings.Contains(string(out), "later") {
					t.Errorf("%s", out)
				}
			}

			// 2. A damaged dump, whole in the bucket, fails.
			ops.dump = c.dump
			g.manualBackup()
			ops.dump = nil
			if err := g.test(map[string]any{}); err == nil {
				t.Fatal("a damaged dump passed")
			}
			// The damaged one is the newest backup.
			var newest int64
			g.st.R.QueryRow(`SELECT max(id) FROM backups`).Scan(&newest)
			if l := g.lastTest(); l.State != "failed" || l.Backup != newest || l.Detail == "" {
				t.Fatalf("%+v", l)
			} else {
				t.Logf("a damaged dump: %s", l.Detail) // expected
			}
			ops.clean("after a failure")

			// 3. ServerDock is killed while the dump is loaded.
			out, err := g.call(admin(), "backups.test_restore", map[string]any{"service": "shop/db", "backup": 1})
			if err != nil {
				t.Fatal(err)
			}
			job := out.(QueuedOut).Job
			j, err := g.sched.Store().Get(context.Background(), job)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			ops.noEnd, ops.onLoad = true, func() { cancel(jobs.ErrShutdown) }
			if err := g.run.Run(ctx, j); err == nil {
				t.Fatal("the interrupted test ended well")
			}
			ops.noEnd, ops.onLoad = false, nil
			if ops.left() == "" {
				t.Fatal("the interruption left nothing to find: this part tests nothing")
			}
			g.st.W.Exec(`UPDATE jobs SET state = 'running', boot_id = 'old' WHERE id = ?`, job)
			if _, err := deploy.ResolveInterrupted(context.Background(), g.st, "new", time.Now(), nil); err != nil {
				t.Fatal(err)
			}
			if l := g.lastTest(); l.State != "not_run" || l.Detail != deploy.RestoreTestInterrupted {
				t.Fatalf("%+v", l)
			}
			g.run.SweepRestoreTests(context.Background())
			ops.clean("after an interruption")

			if after, err := inLive(c.count...); err != nil || string(after) != string(before) {
				t.Errorf("the live database: %v, %q before, %q after", err, before, after)
			}
			if s := itDocker(t, "inspect", "-f", "{{.State.Running}} {{.RestartCount}}", cid); s != "true 0" {
				t.Errorf("the live container: %s", s)
			}
		})
	}
}
