//go:build integration

package localops

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
)

const convertPassword = "Sd42d-Convert-Pw-0123456789"

type helperRig struct {
	t      *testing.T
	h      map[string]agent.Handler
	inst   string
	target agentops.TargetArgs
}

func newHelperRig(t *testing.T) *helperRig {
	t.Helper()
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	inst := hex.EncodeToString(b)
	c := dockerapi.New(dockerapi.DefaultSocket)
	t.Cleanup(c.Close)
	dir := t.TempDir()
	marker, err := targets.Mark(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	d := agentops.Deps{Docker: c, Instance: inst, Log: slog.New(slog.DiscardHandler),
		OpenTarget: func(a agentops.TargetArgs) (stream.Target, error) {
			return targets.Open(a, targets.Env{CheckDir: func(string) error { return nil }})
		}}
	r := &helperRig{t: t, inst: inst, target: agentops.TargetArgs{Kind: agentops.TargetLocal, Local: &agentops.LocalTarget{Dir: dir, Marker: marker}},
		h: Handlers(Deps{Docker: c, Instance: inst, Helpers: &Helpers{Docker: c, Dumps: agentops.NewDumps(d)}})}
	t.Cleanup(func() {
		out, _ := exec.Command("docker", "ps", "-aq", "--filter", "label=serverdock.instance="+inst).Output()
		for _, id := range strings.Fields(string(out)) {
			_ = exec.Command("docker", "rm", "-f", "-v", id).Run()
		}
		for _, v := range []string{"old", "new"} {
			_ = exec.Command("docker", "volume", "rm", r.volume(v)).Run()
		}
	})
	return r
}

func (r *helperRig) volume(part string) string {
	return "sd-" + r.inst[:8] + "-s7-data-" + part
}

func (r *helperRig) createVolume(part string) string {
	docker(r.t, "volume", "create", "--label", "serverdock.managed=1", "--label", "serverdock.instance="+r.inst, "--label", "serverdock.service=7", r.volume(part))
	return r.volume(part)
}

// call runs an op with args as the client sends them.
func (r *helperRig) call(op string, args map[string]any) (any, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.h[op](context.Background(), raw, nil)
}

// seed runs a database as the live service would on the old volume, runs script in it and
// stops it cleanly.
func (r *helperRig) seed(image, dir string, env, cmd []string, ready, script string) {
	name := "sd-42d-seed-" + r.inst[:8]
	args := []string{"run", "-d", "--name", name, "--network", "none", "--label", "serverdock.instance=" + r.inst, "-v", r.volume("old") + ":" + dir}
	for _, e := range env {
		args = append(args, "-e", e)
	}
	docker(r.t, append(append(args, image), cmd...)...)
	for deadline := time.Now().Add(3 * time.Minute); exec.Command("docker", "exec", name, "sh", "-c", ready).Run() != nil; time.Sleep(time.Second) {
		if time.Now().After(deadline) {
			r.t.Fatal("the seed database did not start")
		}
	}
	docker(r.t, "exec", name, "sh", "-c", script)
	docker(r.t, "stop", "-t", "60", name)
	docker(r.t, "rm", "-v", name)
}

type upgradeCase struct {
	engine, from, to, oldImage, newImage, dir, ready, seed string
	env, cmd, dumpEnv, dump, restore                       []string
	items, rows                                            int64
}

func TestIntegrationConvertHelpers(t *testing.T) {
	cases := []upgradeCase{
		{engine: "postgres", from: "17", to: "17", oldImage: "postgres:17.6-alpine", newImage: "postgres:17.6-alpine", dir: "/var/lib/postgresql/data",
			env: []string{"POSTGRES_USER=app", "POSTGRES_PASSWORD=" + convertPassword, "POSTGRES_DB=app"}, dumpEnv: []string{"PGPASSWORD=" + convertPassword},
			ready:   `pg_isready -q -h 127.0.0.1`,
			seed:    `psql -v ON_ERROR_STOP=1 -U app -d app -c 'CREATE TABLE "A|b"(x int); INSERT INTO "A|b" SELECT generate_series(1,100); CREATE SCHEMA s; CREATE TABLE s.p(k int) PARTITION BY LIST (k); CREATE TABLE s.p1 PARTITION OF s.p FOR VALUES IN (1); INSERT INTO s.p VALUES (1),(1)' -c "ALTER ROLE app SET statement_timeout = '1ms'"`,
			dump:    []string{"pg_dump", "-Fc", "-U", "app", "-d", "app"},
			restore: agentops.PostgresEmptyLoadCmd("app", "app"), items: 3, rows: 102},
		{engine: "mysql", from: "8.4", to: "9.7", oldImage: "mysql:8.4.6", newImage: "mysql:9.7", dir: "/var/lib/mysql",
			env:     []string{"MYSQL_ROOT_PASSWORD=" + convertPassword, "MYSQL_USER=app", "MYSQL_PASSWORD=" + convertPassword, "MYSQL_DATABASE=app"},
			dumpEnv: []string{"MYSQL_PWD=" + convertPassword}, cmd: []string{"mysqld", "--event-scheduler=OFF"},
			ready: `MYSQL_PWD="$MYSQL_PASSWORD" mysqladmin -h127.0.0.1 --protocol=tcp -uapp ping`,
			seed: `export MYSQL_PWD="$MYSQL_ROOT_PASSWORD"; mysql -uroot app -e "CREATE TABLE \` + "`" + `it's\` + "`" + `(x int); INSERT INTO \` + "`" + `it's\` + "`" + ` VALUES (1),(2),(3); CREATE TABLE t(y int);
 CREATE TRIGGER tr BEFORE INSERT ON t FOR EACH ROW SET NEW.y = NEW.y; CREATE PROCEDURE p() SELECT 1; CREATE EVENT e ON SCHEDULE EVERY 1 SECOND DO INSERT INTO t VALUES (1);"`,
			dump:    []string{"mysqldump", "--single-transaction", "--routines", "--triggers", "--events", "--no-tablespaces", "-uroot", "--databases", "app"},
			restore: []string{"mysql", "-uroot", "app"}, items: 2, rows: 3},
		{engine: "redis", from: "7.4", to: "8.8", oldImage: "redis:7.4.5-alpine", newImage: "redis:8.8.6-alpine", dir: "/data",
			env: []string{"REDIS_PASSWORD=" + convertPassword}, dumpEnv: []string{"REDISCLI_AUTH=" + convertPassword},
			cmd:   []string{"redis-server", "--requirepass", convertPassword, "--appendonly", "no", "--save", ""},
			ready: `redis-cli ping`,
			seed:  `export REDISCLI_AUTH="$REDIS_PASSWORD"; redis-cli set a 1 && redis-cli set b 2 EX 100000 && redis-cli save`,
			dump:  []string{"redis-cli", "--no-auth-warning", "--rdb", "-"}},
	}
	for _, c := range cases {
		t.Run(c.engine, func(t *testing.T) {
			r := newHelperRig(t)
			r.createVolume("old")
			seedCmd := c.cmd
			if c.engine == "redis" {
				seedCmd = c.cmd[:5]
			}
			r.seed(c.oldImage, c.dir, c.env, seedCmd, c.ready, c.seed)
			start := func(deploy int, part, image, version string) (any, error) {
				return r.call(agent.OpConvertStart, map[string]any{"deploy": deploy, "service": 7, "volume": r.volume(part), "image": docker(t, "image", "inspect", "-f", "{{.Id}}", image),
					"version": version, "engine": c.engine, "command": c.cmd, "env": c.env, "memory_mb": 1024, "new": part == "new"})
			}
			end := func() {
				t.Helper()
				out, err := r.call(agent.OpConvertEnd, map[string]any{"service": 7, "deploy": 3})
				if err != nil || out.(agentops.ConvertEndResult).Removed != 1 {
					t.Fatal(out, err)
				}
			}
			if _, err := start(3, "old", c.oldImage, c.from); err != nil {
				t.Fatal(err)
			}
			// Nothing else gets this volume, or a second helper of the service.
			r.createVolume("new")
			if _, err := start(4, "new", c.newImage, c.to); !agentIs(err, agent.CodeConflict) {
				t.Fatal("a second helper:", err)
			}
			dataKey := base64.StdEncoding.EncodeToString(make([]byte, 32))
			key := "serverdock/sd-42d/" + strconv.FormatInt(time.Now().UnixNano(), 10) + ".sdb"
			out, err := r.call(agent.OpConvertDump, map[string]any{"deploy": 3, "service": 7, "target": r.target, "key": key, "data_key": dataKey,
				"wrapped_key": base64.StdEncoding.EncodeToString([]byte("wrapped")), "dump": agentops.DumpSpec{Engine: c.engine, Cmd: c.dump, Env: c.dumpEnv}})
			if err != nil {
				t.Fatal(err)
			}
			old := out.(agentops.ConvertDumpResult)
			if old.Compare.Items != c.items || old.Compare.Rows != c.rows || old.Backup.DumpBytes < 1 {
				t.Fatalf("old: %+v", old)
			}
			end()
			if _, err := start(3, "new", c.newImage, c.to); err != nil {
				t.Fatal(err)
			}
			out, err = r.call(agent.OpConvertLoad, map[string]any{"deploy": 3, "service": 7, "target": r.target, "key": key, "data_key": dataKey,
				"dump_bytes": old.Backup.DumpBytes, "dump_sha256": old.Backup.DumpSHA256, "raw_bytes": old.Backup.RawBytes, "dump": agentops.DumpSpec{Engine: c.engine, Cmd: c.restore, Env: c.dumpEnv}})
			if err != nil {
				t.Fatal(err)
			}
			if got := out.(agentops.ConvertLoadResult).Compare; got != old.Compare {
				t.Fatalf("new %+v, old %+v", got, old.Compare)
			}
			end()
			// Each volume says which version it holds.
			// Redis has not rewritten its file yet, so the new one still says the old version.
			toSays := c.to
			if c.engine == "redis" {
				toSays = c.from
			}
			for part, want := range map[string]string{"old": c.from, "new": toSays} {
				out, err := r.call(agent.OpVolumeVersion, map[string]any{"service": 7, "volume": r.volume(part), "engine": c.engine, "version": c.from,
					"image": docker(t, "image", "inspect", "-f", "{{.Id}}", c.newImage)})
				if err != nil {
					t.Fatal(err)
				}
				if got := out.(agentops.VolumeVersionResult).Version; got != want && !strings.HasPrefix(got, want+".") {
					t.Errorf("the %s volume says %q, want %s", part, got, want)
				}
			}
		})
	}
}

func agentIs(err error, code string) bool { return agentops.IsCode(err, code) }

// A volume with an old password gets today's: from another container the old one is refused
// for every host entry and the new one accepted.
func TestIntegrationSetPassword(t *testing.T) {
	const old, now = "Sd42d-Old-Pw-0123456789", `Sd42d-New 'Pw'\n"0123456789`
	mysqlEnv := func(pw string) []string {
		return []string{"MYSQL_ROOT_PASSWORD=" + pw, "MYSQL_USER=app", "MYSQL_PASSWORD=" + pw, "MYSQL_DATABASE=app"}
	}
	for _, c := range []struct {
		engine, version, image, dir, ready, seed, try, reader string
		env                                                   func(string) []string
		users                                                 []string
	}{
		{engine: "postgres", version: "17", image: "postgres:17.6-alpine", dir: "/var/lib/postgresql/data", ready: `pg_isready -q -h 127.0.0.1`, seed: `psql -U app -d app -v ON_ERROR_STOP=1 -c "CREATE ROLE serverdock_reader LOGIN" -c "GRANT pg_read_all_data TO serverdock_reader"`,
			reader: `psql -U app -d app -Atc "SELECT count(*) FROM pg_roles WHERE rolname = 'serverdock_reader'"`,
			env: func(pw string) []string {
				return []string{"POSTGRES_USER=app", "POSTGRES_PASSWORD=" + pw, "POSTGRES_DB=app"}
			},
			try: `PGPASSWORD="$PW" psql -h "$HOST" -U "$U" -d app -tAc 'select 1'`, users: []string{"app"}},
		{engine: "mysql", version: "8.4", image: "mysql:8.4.6", dir: "/var/lib/mysql",
			ready:  `MYSQL_PWD="$MYSQL_PASSWORD" mysqladmin -h127.0.0.1 --protocol=tcp -uapp ping`,
			seed:   `MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot -e "CREATE USER 'root'@'172.%' IDENTIFIED BY '` + old + `'; GRANT ALL ON *.* TO 'root'@'172.%'; CREATE USER 'serverdock_reader'@'localhost' IDENTIFIED BY 'x-reader-x'"`,
			reader: `MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot -N -e "SELECT count(*) FROM mysql.user WHERE user = 'serverdock_reader'"`,
			env:    mysqlEnv,
			try:    `MYSQL_PWD="$PW" mysql -h "$HOST" -u "$U" -e 'select 1'`, users: []string{"app", "root"}},
		{engine: "mongodb", version: "8.0", image: "mongo:8.0.40", dir: "/data/db",
			ready: `mongosh --quiet --eval 'db.adminCommand({ping:1})'`, seed: `sleep 5`,
			env: func(pw string) []string {
				return []string{"MONGO_INITDB_ROOT_USERNAME=app", "MONGO_INITDB_ROOT_PASSWORD=" + pw}
			},
			try: `mongosh --quiet "mongodb://$HOST:27017/admin" --eval 'if (!db.auth(process.env.U, process.env.PW)) quit(1)'`, users: []string{"app"}},
	} {
		t.Run(c.engine, func(t *testing.T) {
			r := newHelperRig(t)
			r.createVolume("old")
			r.seed(c.image, c.dir, c.env(old), nil, c.ready, c.seed)
			image := docker(t, "image", "inspect", "-f", "{{.Id}}", c.image)
			if _, err := r.call(agent.OpDBSetPassword, map[string]any{"deploy": 3, "service": 7, "volume": r.volume("old"), "image": image,
				"version": c.version, "engine": c.engine, "memory_mb": 1024, "env": c.env(now)}); err != nil {
				t.Fatal(err)
			}
			net, name := "sd-42d-net-"+r.inst[:8], "sd-42d-pw-"+r.inst[:8]
			docker(t, "network", "create", net)
			t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", net).Run() })
			docker(t, "run", "-d", "--name", name, "--network", net, "--label", "serverdock.instance="+r.inst, "-v", r.volume("old")+":"+c.dir, c.image)
			t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() })
			try := func(user, pw string) error {
				return exec.Command("docker", "run", "--rm", "--network", net, "-e", "HOST="+name, "-e", "U="+user, "-e", "PW="+pw, "--entrypoint", "sh", c.image, "-c", c.try).Run()
			}
			for deadline := time.Now().Add(3 * time.Minute); try(c.users[0], now) != nil; time.Sleep(2 * time.Second) {
				if time.Now().After(deadline) {
					t.Fatal("the new password is not accepted")
				}
			}
			// Plan 0047: the data explorer's account does not come back with the volume.
			if c.reader != "" {
				if n := docker(t, "exec", "-e", "MYSQL_ROOT_PASSWORD="+now, name, "sh", "-c", c.reader); n != "0" {
					t.Errorf("the reader account is left: %s", n)
				}
			}
			for _, u := range c.users {
				if try(u, old) == nil {
					t.Error(u, "still takes the old password")
				}
				if err := try(u, now); err != nil {
					t.Error(u, "does not take the new one", err)
				}
			}
		})
	}
}
