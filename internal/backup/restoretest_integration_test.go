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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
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
}

func (o *itOps) BackupRun(ctx context.Context, a agentops.BackupArgs) (agentops.BackupResult, error) {
	if o.dump != nil {
		a.Dump.Cmd = o.dump
	}
	return o.Client.BackupRun(ctx, a)
}

func (o *itOps) RestoreTestStart(ctx context.Context, a agentops.RestoreTestStartArgs) (string, error) {
	id, err := o.Client.RestoreTestStart(ctx, a)
	if err == nil {
		got := itDocker(o.t, "inspect", "-f", `{{.HostConfig.NetworkMode}} {{.HostConfig.RestartPolicy.Name}} {{len .HostConfig.PortBindings}} {{len .HostConfig.Binds}} {{.HostConfig.LogConfig.Type}} {{len .Config.Labels}}`, id)
		// The labels of the image, if it has any, are counted too: it must be ours only.
		if got != "none no 0 0 none 3" {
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
	ops, err := agentops.Handlers(agentops.Deps{Docker: docker, Instance: inst, CheckCreate: policy.CheckCreateAgent, Log: log,
		S3Dial: dial})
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
				args = append(args, tpl.Image)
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

			// 2. A damaged dump, whole in the bucket, fails.
			ops.dump = c.dump
			g.manualBackup()
			ops.dump = nil
			if err := g.test(map[string]any{}); err == nil {
				t.Fatal("a damaged dump passed")
			}
			if l := g.lastTest(); l.State != "failed" || l.Backup != 2 || l.Detail == "" {
				t.Fatalf("%+v", l)
			} else {
				t.Logf("a damaged dump: %s", l.Detail)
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
