//go:build integration

package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
)

// Plan 0057: an uploaded dump is hostile. These run it against real database containers,
// through the agent's ops, with no help from the first reading.

const loadTestPassword = "integration-only-password"

type loadBox struct {
	t    *testing.T
	ops  *agentops.Client
	name string
	args agentops.LoadArgs
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// newLoadBox starts a database as ServerDock would, and waits for it.
func newLoadBox(t *testing.T, engine string) *loadBox {
	t.Helper()
	inst := randHex(16)
	tpl, _ := databases.TemplateFor(engine)
	if env := os.Getenv("SD_IT_MYSQL"); env != "" && engine == databases.MySQL {
		tpl.Image = env
	}
	if exec.Command("docker", "image", "inspect", tpl.Image).Run() != nil {
		itDocker(t, "pull", "-q", tpl.Image)
	}
	b := &loadBox{t: t, ops: itAgent(t, inst, nil), name: "sd-it-load-" + inst[:8]}
	args := []string{"run", "-d", "--network", "none", "--name", b.name, "--security-opt", "no-new-privileges"}
	for _, l := range []string{"managed=1", "instance=" + inst, "project=1", "service=1", "deploy=7", "attempt=1"} {
		args = append(args, "--label", "serverdock."+l)
	}
	env := map[string]string{}
	b.args = agentops.LoadArgs{Service: 1, Engine: engine, DB: "app", User: "app", ID: randHex(16)}
	var cmd, ready []string
	switch engine {
	case databases.Postgres:
		env = map[string]string{"POSTGRES_USER": "app", "POSTGRES_PASSWORD": loadTestPassword, "POSTGRES_DB": "app"}
		b.args.Env = []string{"PGPASSWORD=" + loadTestPassword}
		ready = []string{"psql", "-h", "127.0.0.1", "-U", "app", "-d", "app", "-c", "SELECT 1"}
	case databases.MySQL:
		env = map[string]string{"MYSQL_USER": "app", "MYSQL_PASSWORD": loadTestPassword, "MYSQL_DATABASE": "app", "MYSQL_ROOT_PASSWORD": loadTestPassword}
		b.args.Env = []string{"MYSQL_PWD=" + loadTestPassword}
		ready = []string{"sh", "-c", `mysql -h127.0.0.1 --protocol=tcp -uroot -p"$MYSQL_ROOT_PASSWORD" -e "SELECT 1"`}
	case databases.MongoDB:
		env = map[string]string{"MONGO_INITDB_ROOT_USERNAME": "app", "MONGO_INITDB_ROOT_PASSWORD": loadTestPassword}
		b.args.Env = []string{"MONGO_INITDB_ROOT_PASSWORD=" + loadTestPassword, "SD_USER=app", "SD_DB=app"}
		ready = []string{"bash", "-c", `[ "$(cat /proc/1/comm)" = mongod ] && mongosh --quiet --nodb --eval 'const c = connect("mongodb://127.0.0.1:27017/admin"); c.auth("app", process.env.MONGO_INITDB_ROOT_PASSWORD)'`}
		cmd = tpl.Command
	case databases.Redis:
		env = map[string]string{"REDIS_PASSWORD": loadTestPassword, "REDISCLI_AUTH": loadTestPassword}
		b.args.Env = []string{"REDISCLI_AUTH=" + loadTestPassword}
		ready = []string{"sh", "-c", "redis-cli ping | grep PONG"}
		cmd = []string{"redis-server", "--requirepass", loadTestPassword, "--appendonly", "no"}
	}
	for k, v := range env {
		args = append(args, "-e", k+"="+v)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", b.name).Run() })
	b.args.Container = itDocker(t, append(append(args, tpl.Image), cmd...)...)
	for end := time.Now().Add(3 * time.Minute); ; time.Sleep(time.Second) {
		if exec.Command("docker", append([]string{"exec", b.name}, ready...)...).Run() == nil {
			return b
		}
		if time.Now().After(end) {
			t.Fatal(engine + " did not start: " + itDocker(t, "logs", "--tail", "30", b.name))
		}
	}
}

// sh runs a script in the container and returns its output.
func (b *loadBox) sh(script string) string {
	b.t.Helper()
	return itDocker(b.t, "exec", b.name, "sh", "-c", script)
}

func (b *loadBox) sql(db, q string) string {
	b.t.Helper()
	if b.args.Engine == databases.MySQL {
		return b.sh(`MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot -N -B ` + db + ` -e "` + q + `"`)
	}
	return itDocker(b.t, "exec", b.name, "psql", "-X", "-At", "-U", "app", "-d", db, "-c", q)
}

func (b *loadBox) step(step string) agentops.LoadInfo {
	b.t.Helper()
	a := b.args
	a.Step = step
	info, err := b.ops.DatabaseLoad(context.Background(), a)
	if err != nil {
		b.t.Fatalf("%s: %v", step, err)
	}
	return info
}

// load prepares the target and feeds it data, as the job does.
func (b *loadBox) load(kind string, data io.Reader) (agentops.LoadResult, error) {
	b.t.Helper()
	b.step(agentops.LoadPrepare)
	a := b.args
	a.Kind = kind
	return b.ops.DatabaseLoadIn(context.Background(), a, func(w io.Writer) error {
		_, err := io.Copy(w, data)
		return err
	})
}

type failingReader struct {
	data []byte
	err  error
}

func (f *failingReader) Read(p []byte) (int, error) {
	if len(f.data) == 0 {
		return 0, f.err
	}
	n := copy(p, f.data)
	f.data = f.data[n:]
	return n, nil
}

func TestIntegrationLoadHostilePostgres(t *testing.T) {
	b := newLoadBox(t, databases.Postgres)
	b.sql("app", "CREATE TABLE kept(n int); INSERT INTO kept VALUES (1)")
	old := func() {
		t.Helper()
		if got := b.sql("app", "SELECT count(*) FROM kept"); got != "1" {
			t.Errorf("the data that was there: %s", got)
		}
	}

	t.Run("a shell command does not run", func(t *testing.T) {
		for _, dump := range []string{
			"\\! id -u > /tmp/owned\n",
			"select 1; \\! id -u > /tmp/owned\n",
			"\\o |id -u > /tmp/owned\nselect 1;\n",
			"select 1 \\g |tee /tmp/owned\n",
		} {
			res, err := b.load("postgres_sql", strings.NewReader(dump))
			if err != nil {
				t.Fatal(err)
			}
			if got := b.sh("cat /tmp/owned 2>/dev/null; true"); got != "" {
				t.Errorf("%q ran a command (as uid %s)", dump, got)
				b.sh("rm -f /tmp/owned")
			}
			if res.Code == 0 {
				t.Errorf("%q was loaded", dump)
			}
		}
	})
	t.Run("a program that COPY runs is not root", func(t *testing.T) {
		res, err := b.load("postgres_sql", strings.NewReader("COPY (SELECT 1) TO PROGRAM 'id -u > /tmp/copied';\n"))
		if err != nil || res.Code != 0 {
			t.Fatalf("%v %+v", err, res)
		}
		if got := b.sh("cat /tmp/copied"); got == "0" {
			t.Error("a program of the database ran as root")
		}
	})
	t.Run("names without a schema load into public", func(t *testing.T) {
		res, err := b.load("postgres_sql", strings.NewReader("CREATE TYPE mood AS ENUM ('ok');\nCREATE TABLE plain(id serial PRIMARY KEY, m mood);\nINSERT INTO plain(m) VALUES ('ok');\n"))
		if err != nil || res.Code != 0 {
			t.Fatalf("%v %+v", err, res)
		}
		if got := b.sql("app_sdload", "SELECT count(*) FROM public.plain"); got != "1" {
			t.Errorf("rows: %s", got)
		}
		b.step(agentops.LoadDiscard)
		old()
	})
	t.Run("a superuser and a database beside are named", func(t *testing.T) {
		before := b.step(agentops.LoadInspect)
		res, err := b.load("postgres_sql", strings.NewReader("CREATE TABLE t(n int);\nCREATE ROLE evil SUPERUSER LOGIN PASSWORD 'known';\ncommit;\nCREATE DATABASE beside;\nnonsense;\n"))
		if err != nil || res.Code == 0 || res.Line != 5 {
			t.Fatalf("%v %+v", err, res)
		}
		after := b.step(agentops.LoadInspect)
		if !slices.ContainsFunc(after.Accounts, func(a agentops.Account) bool { return a.Name == "evil" && strings.Contains(a.Rights, "superuser") }) {
			t.Errorf("the new account is not listed: %+v", after.Accounts)
		}
		if len(after.Accounts) != len(before.Accounts)+1 || !slices.Contains(after.Databases, "beside") {
			t.Errorf("accounts %d to %d, databases %v", len(before.Accounts), len(after.Accounts), after.Databases)
		}
		old()
		b.step(agentops.LoadDiscard)
		b.sql("app", "DROP ROLE evil")
		b.sql("app", "DROP DATABASE beside")
	})
	t.Run("a cut stream leaves the old data", func(t *testing.T) {
		cut := errors.New("the dump program died")
		_, err := b.load("postgres_sql", &failingReader{[]byte("DROP TABLE IF EXISTS kept;\nCREATE TABLE half(n int);\n"), cut})
		if !errors.Is(err, cut) {
			t.Fatalf("a cut stream was taken as whole: %v", err)
		}
		b.step(agentops.LoadEnd)
		b.step(agentops.LoadDiscard)
		old()
		if got := b.sql("app", "SELECT count(*) FROM pg_database WHERE datname = 'app_sdload'"); got != "0" {
			t.Error("the database beside is still there")
		}
	})
	t.Run("the load goes beside, and the exchange is at once", func(t *testing.T) {
		res, err := b.load("postgres_sql", strings.NewReader("CREATE TABLE fresh(n int);\nINSERT INTO fresh VALUES (1), (2);\n"))
		if err != nil || res.Code != 0 {
			t.Fatalf("%v %+v", err, res)
		}
		old()
		if got := b.step(agentops.LoadCheck).Count; got != 1 {
			t.Errorf("tables: %d", got)
		}
		b.step(agentops.LoadExchange)
		b.step(agentops.LoadDropOld)
		if got := b.sql("app", "SELECT count(*) FROM fresh"); got != "2" {
			t.Errorf("fresh: %s", got)
		}
		if got := b.sql("app", "SELECT count(*) FROM pg_database WHERE datname LIKE 'app\\_sd%'"); got != "0" {
			t.Errorf("left behind: %s", got)
		}
	})
}

func TestIntegrationLoadHostileMySQL(t *testing.T) {
	b := newLoadBox(t, databases.MySQL)
	t.Run("a shell command does not run", func(t *testing.T) {
		for _, dump := range []string{
			"\\! id -u > /tmp/owned\n",
			"system id -u > /tmp/owned\n",
			"select 1; \\! id -u > /tmp/owned\n",
			"\\P cat > /tmp/owned\nselect 1;\n",
			"\\T /tmp/owned\nselect 1;\n",
			"source /etc/passwd\n",
		} {
			res, err := b.load("mysql_sql", strings.NewReader(dump))
			if err != nil {
				t.Fatal(err)
			}
			if got := b.sh("cat /tmp/owned 2>/dev/null; true"); got != "" {
				t.Errorf("%q ran a command or wrote a file: %s", dump, got)
				b.sh("rm -f /tmp/owned")
			}
			if res.Code == 0 {
				t.Errorf("%q was loaded", dump)
			}
		}
	})
	t.Run("a new account and a database beside are named", func(t *testing.T) {
		before := b.step(agentops.LoadInspect)
		res, err := b.load("mysql_sql", strings.NewReader("CREATE USER evil@'%' IDENTIFIED BY 'known';\nGRANT ALL ON *.* TO evil@'%';\nCREATE DATABASE `beside`;\n"))
		if err != nil || res.Code != 0 {
			t.Fatalf("%v %+v", err, res)
		}
		after := b.step(agentops.LoadInspect)
		if !slices.ContainsFunc(after.Accounts, func(a agentops.Account) bool { return a.Name == "evil@%" }) || len(after.Accounts) != len(before.Accounts)+1 || !slices.Contains(after.Databases, "beside") {
			t.Errorf("not listed: %+v %v", after.Accounts, after.Databases)
		}
		b.sql("", "DROP USER evil@'%'; DROP DATABASE beside")
	})
	t.Run("a current mariadb-dump file loads", func(t *testing.T) {
		dump, defaults := mariaDump(t)
		var none bytes.Buffer
		if _, err := filtered(t, "mysql_sql", defaults, &none); err == nil || !strings.Contains(err.Error(), "collation") {
			t.Errorf("a dump with MariaDB's own collation is not refused before the load: %v", err)
		}
		if !bytes.Contains(dump[:200], []byte("sandbox mode")) {
			t.Fatalf("this mariadb-dump writes no sandbox line: %q", dump[:200])
		}
		var given bytes.Buffer
		if _, err := filtered(t, "mysql_sql", dump, &given); err != nil {
			t.Fatal(err)
		}
		res, err := b.load("mysql_sql", &given)
		if err != nil || res.Code != 0 {
			t.Fatalf("%v %+v", err, res)
		}
		if got := b.sql("app", "SELECT count(*) FROM users"); got != "2" {
			t.Errorf("rows: %s", got)
		}
	})
}

// mariaDump is the dump of a current MariaDB.
func mariaDump(t *testing.T) (general, defaults []byte) {
	t.Helper()
	name := "sd-it-maria-" + randHex(4)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() })
	itDocker(t, "run", "-d", "--network", "none", "--name", name, "-e", "MARIADB_ROOT_PASSWORD=x", "-e", "MARIADB_DATABASE=shop", "mariadb:11.8")
	for end := time.Now().Add(3 * time.Minute); ; time.Sleep(time.Second) {
		if exec.Command("docker", "exec", name, "mariadb", "-h127.0.0.1", "-uroot", "-px", "-e", "SELECT 1").Run() == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("mariadb did not start")
		}
	}
	itDocker(t, "exec", name, "mariadb", "-uroot", "-px", "shop", "-e", "CREATE TABLE users(id int primary key, email varchar(90)) COLLATE utf8mb4_general_ci; INSERT INTO users VALUES (1,'a'),(2,'b'); CREATE VIEW v AS SELECT id FROM users")
	dump := func() []byte {
		out, err := exec.Command("docker", "exec", name, "mariadb-dump", "-uroot", "-px", "--single-transaction", "--routines", "--triggers", "shop").Output()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	general = dump()
	itDocker(t, "exec", name, "mariadb", "-uroot", "-px", "shop", "-e", "CREATE TABLE late(x varchar(9))")
	return general, dump()
}

func TestIntegrationLoadHostileMongo(t *testing.T) {
	b := newLoadBox(t, databases.MongoDB)
	eval := func(script string) string {
		t.Helper()
		return b.sh(`mongosh --quiet --nodb --eval 'const c = connect("mongodb://127.0.0.1:27017/admin"); c.auth("app", process.env.MONGO_INITDB_ROOT_PASSWORD); ` + script + `'`)
	}
	eval(`c.getSiblingDB("shop").things.insertOne({n: 1}); c.getSiblingDB("second").secrets.insertOne({n: 2}); c.getSiblingDB("admin").createUser({user: "evil", pwd: "known", roles: ["root"]})`)
	// An archive of the whole server, users and all.
	archive, err := exec.Command("docker", "exec", b.name, "sh", "-c", `mongodump --quiet --username app --password "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin --archive`).Output()
	if err != nil {
		t.Fatal(err)
	}
	eval(`c.getSiblingDB("shop").dropDatabase(); c.getSiblingDB("second").dropDatabase(); c.getSiblingDB("admin").dropUser("evil")`)
	b.args.Source = "shop"
	res, err := b.load("mongodb_archive", bytes.NewReader(archive))
	if err != nil || res.Code != 0 {
		t.Fatalf("%v %+v", err, res)
	}
	after := b.step(agentops.LoadInspect)
	if slices.ContainsFunc(after.Accounts, func(a agentops.Account) bool { return strings.HasPrefix(a.Name, "evil") }) {
		t.Errorf("the archive's user was created: %+v", after.Accounts)
	}
	if slices.Contains(after.Databases, "second") || slices.Contains(after.Databases, "shop") {
		t.Errorf("databases beside were written: %v", after.Databases)
	}
	if got := eval(`print(c.getSiblingDB("app").things.countDocuments())`); got != "1" {
		t.Errorf("loaded: %s", got)
	}
}
