//go:build integration

package backup

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream/s3test"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets/sftptest"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
)

// lockDB is one database of a real image, dumped by the real agent with a short limit.
type lockDB struct {
	t      *testing.T
	engine string
	cid    string
	args   agentops.BackupArgs
	agent  *agentops.Client
}

const lockPassword = "integration-only-password"

func newLockDB(t *testing.T, engine, image string, server ...string) *lockDB {
	t.Helper()
	if exec.Command("docker", "image", "inspect", image).Run() != nil {
		itDocker(t, "pull", "-q", image)
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	inst := hex.EncodeToString(b)
	bucket := s3test.New()
	srv := httptest.NewServer(bucket)
	t.Cleanup(srv.Close)
	// The bucket, or an SFTP server of the test on this machine.
	dial := func(bool) stream.DialFunc {
		return func(ctx context.Context, n, a string) (net.Conn, error) {
			if host, port, err := net.SplitHostPort(a); err == nil && host == "sftp.test" {
				return (&net.Dialer{}).DialContext(ctx, n, net.JoinHostPort("127.0.0.1", port))
			}
			return (&net.Dialer{}).DialContext(ctx, n, srv.Listener.Addr().String())
		}
	}
	run := []string{"run", "-d", "--network", "none", "--cap-drop", "NET_RAW", "--name", "sd-lock-" + inst[:8]}
	for _, l := range []string{"managed=1", "instance=" + inst, "project=1", "service=1", "deploy=1", "attempt=1"} {
		run = append(run, "--label", "serverdock."+l)
	}
	p := prepared{info: databases.Info{Engine: engine, User: "app", DBName: "app"}}
	if engine == databases.Postgres {
		p.env = map[string]string{"POSTGRES_PASSWORD": lockPassword}
		run = append(run, "-e", "POSTGRES_USER=app", "-e", "POSTGRES_DB=app", "-e", "POSTGRES_PASSWORD="+lockPassword)
	} else {
		p.env = map[string]string{"MYSQL_ROOT_PASSWORD": lockPassword}
		run = append(run, "-e", "MYSQL_DATABASE=app", "-e", "MYSQL_ROOT_PASSWORD="+lockPassword)
	}
	run = append(append(run, image), server...)
	l := &lockDB{t: t, engine: engine, cid: itDocker(t, run...), agent: itAgent(t, inst, dial)}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", l.cid).Run() })
	spec, err := dumpSpec(p, false)
	if err != nil {
		t.Fatal(err)
	}
	l.args = agentops.BackupArgs{Container: l.cid, Service: 1, Key: "p/x.sdbk", Dump: spec,
		Target: agentops.TargetArgs{Kind: agentops.TargetS3, S3: agentops.Hide(agentops.S3Target{Endpoint: "http://minio.test:9000", Region: "us-east-1", Bucket: "b",
			AccessKey: "AK", SecretKey: "SK", PathStyle: true, AllowHTTP: true, AllowPrivate: true})},
		DataKey: base64.StdEncoding.EncodeToString(make([]byte, 32)), Wrapped: base64.StdEncoding.EncodeToString([]byte("sealed"))}
	ready := 0
	for i := 0; ready < 2; i++ { // the images start a first server and then the real one
		if _, err := l.sql("SELECT 1;"); err == nil {
			ready++
		} else if i > 180 {
			t.Fatal("the database did not start:", err)
		}
		time.Sleep(time.Second)
	}
	return l
}

// client is the argv of the engine's client, over TCP so that only the real server answers.
func (l *lockDB) client() []string {
	if l.engine == databases.Postgres {
		return []string{"env", "PGPASSWORD=" + lockPassword, "psql", "-h", "127.0.0.1", "-XAtq", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", "app"}
	}
	return []string{"env", "MYSQL_PWD=" + lockPassword, "mysql", "-h127.0.0.1", "--protocol=tcp", "-uroot", "-N", "-B", "app"}
}

func (l *lockDB) sql(script string) (string, error) {
	cmd := exec.Command("docker", append([]string{"exec", "-i", l.cid}, l.client()...)...)
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			err = fmt.Errorf("%w: %s", err, ee.Stderr)
		}
	}
	return strings.TrimSpace(string(out)), err
}

func (l *lockDB) must(script string) string {
	l.t.Helper()
	out, err := l.sql(script)
	if err != nil {
		l.t.Fatal(err)
	}
	return out
}

// session runs script in a session of its own, which stays until release.
func (l *lockDB) session(script string) {
	l.t.Helper()
	cmd := exec.Command("docker", append([]string{"exec", "-i", l.cid}, l.client()...)...)
	cmd.Stdin = strings.NewReader(script)
	if err := cmd.Start(); err != nil {
		l.t.Fatal(err)
	}
	l.t.Cleanup(func() { l.release(); _ = cmd.Wait() })
}

// waitFor returns when query counts a session.
func (l *lockDB) waitFor(query string) {
	l.t.Helper()
	for i := 0; l.must(query) == "0"; i++ {
		if i > 100 {
			l.t.Fatal("no session: ", query)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// held returns when a session sleeps after its lock; waiting when one waits for a lock.
func (l *lockDB) held() {
	l.t.Helper()
	if l.engine == databases.Postgres {
		l.waitFor("SELECT count(*) FROM pg_stat_activity WHERE pid <> pg_backend_pid() AND wait_event = 'PgSleep';")
	} else {
		l.waitFor("SELECT COUNT(*) FROM information_schema.processlist WHERE id <> CONNECTION_ID() AND state = 'User sleep';")
	}
}

func (l *lockDB) waiting() {
	l.t.Helper()
	if l.engine == databases.Postgres {
		l.waitFor("SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock';")
	} else {
		l.waitFor("SELECT COUNT(*) FROM information_schema.processlist WHERE state = 'Waiting for table metadata lock';")
	}
}

// release ends the test's own sessions, never the dump's, and with them their locks.
func (l *lockDB) release() {
	if l.engine == databases.Postgres {
		_, _ = l.sql("SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE pid <> pg_backend_pid() AND datname = 'app' AND application_name = 'psql';")
		return
	}
	ids, _ := l.sql("SELECT id FROM information_schema.processlist WHERE id <> CONNECTION_ID() AND (state = 'User sleep' OR info LIKE 'ALTER TABLE%');")
	for _, id := range strings.Fields(ids) {
		_, _ = l.sql("KILL " + id + ";")
	}
}

// locked runs the backup and wants it to give up on the lock, saying want.
func (l *lockDB) locked(name, want string) {
	l.t.Helper()
	start := time.Now()
	_, err := l.agent.BackupRun(context.Background(), l.args)
	took := time.Since(start)
	if !agentops.IsCode(err, agent.CodeLocked) || !strings.Contains(err.Error(), want) {
		l.t.Errorf("%s (after %s): %v, want %q", name, took.Round(time.Second), err, want)
		return
	}
	if took < lockWait || took > lockWait+time.Minute {
		l.t.Errorf("%s: gave up after %s", name, took)
	}
	l.t.Logf("%s, after %s: %v", name, took.Round(100*time.Millisecond), err)
}

// Plan 0067, L2: a dump gives up on a locked table after the limit and names it, on the real
// images of every version ServerDock manages.
func TestIntegrationDumpWaitsForALock(t *testing.T) {
	old := lockWait
	lockWait = 3 * time.Second
	t.Cleanup(func() { lockWait = old })
	for _, engine := range []string{databases.Postgres, databases.MySQL} {
		for _, v := range databases.Versions(engine) {
			t.Run(engine+" "+v.Version, func(t *testing.T) {
				if only := os.Getenv("SD_IT_ENGINE"); only != "" && only != engine {
					t.Skip("SD_IT_ENGINE is " + only)
				}
				dumpWaits(t, engine, v.Image)
			})
		}
	}
	t.Run("mysql without Performance Schema", func(t *testing.T) {
		if only := os.Getenv("SD_IT_ENGINE"); only != "" && only != databases.MySQL {
			t.Skip("SD_IT_ENGINE is " + only)
		}
		tm, _ := databases.TemplateFor(databases.MySQL)
		l := newLockDB(t, databases.MySQL, tm.Image, "--performance-schema=OFF")
		l.must("CREATE TABLE orders(id int primary key);")
		l.session("LOCK TABLES orders WRITE; SELECT SLEEP(300);")
		l.held()
		l.locked("no name is known", "A table was locked. Look for a migration")
	})
}

func dumpWaits(t *testing.T, engine, image string) {
	l := newLockDB(t, engine, image)
	pg := engine == databases.Postgres
	// hold locks tables in a session that then sleeps.
	hold := func(names ...string) string {
		if pg {
			return "BEGIN; LOCK TABLE " + strings.Join(names, ", ") + " IN ACCESS EXCLUSIVE MODE; SELECT pg_sleep(300);"
		}
		return "LOCK TABLES " + strings.Join(names, " WRITE, ") + " WRITE; SELECT SLEEP(300);"
	}
	schema := "app"
	var tables strings.Builder
	for i := range 200 {
		fmt.Fprintf(&tables, "CREATE TABLE other_%d(id int primary key);\n", i)
	}
	l.must(tables.String())
	l.must("CREATE TABLE orders(id int primary key, note varchar(20), n int); CREATE INDEX a ON orders(note); CREATE INDEX b ON orders(n); INSERT INTO orders VALUES (1, 'x', 1);")
	if pg {
		schema = "public"
	}
	one := `Table "orders" (schema "` + schema + `") is locked. Look for`

	l.session(hold("orders"))
	l.held()
	l.locked("a held lock, among 200 tables", one)
	l.release()

	// A long read and an ALTER TABLE that waits behind it: the dump queues behind the ALTER.
	if pg {
		l.session("BEGIN; SELECT * FROM orders; SELECT pg_sleep(300);")
	} else {
		l.session("BEGIN; SELECT * FROM orders; SELECT SLEEP(300);")
	}
	l.held()
	l.session("ALTER TABLE orders ADD COLUMN later int;")
	l.waiting()
	if pg {
		l.locked("a waiting ALTER TABLE", one)
	} else {
		// MySQL sees a circle here (the dump has read the table's definition, which the ALTER
		// waits for) and may end the dump at once with a deadlock. Either way it does not wait
		// longer than the limit, and a temporary table of the ALTER is never named.
		start := time.Now()
		_, err := l.agent.BackupRun(context.Background(), l.args)
		if took := time.Since(start); err == nil || took > lockWait+time.Minute ||
			!(strings.Contains(err.Error(), "(1213)") || agentops.IsCode(err, agent.CodeLocked) && (strings.Contains(err.Error(), one) || strings.Contains(err.Error(), "A table was locked."))) {
			t.Errorf("a waiting ALTER TABLE (after %s): %v", took, err)
		}
		t.Logf("a waiting ALTER TABLE, after %s: %v", time.Since(start).Round(100*time.Millisecond), err)
	}
	l.release()

	if pg {
		// A rewrite locks the table's indexes too: they are not named as tables.
		l.session("BEGIN; ALTER TABLE orders ALTER COLUMN n TYPE bigint; SELECT pg_sleep(300);")
		l.held()
		l.locked("an ALTER TABLE of a table with indexes", one)
		l.release()
	}

	l.session(hold("orders"))
	l.held()
	go func() {
		time.Sleep(1500 * time.Millisecond)
		l.release()
	}()
	if res, err := l.agent.BackupRun(context.Background(), l.args); err != nil || res.RawBytes < 1000 {
		t.Errorf("a lock let go in time: %v, %+v", err, res)
	}
	l.release()

	ten := []string{}
	for i := range 10 {
		ten = append(ten, fmt.Sprintf("other_%d", i))
	}
	l.session(hold(ten...))
	l.held()
	l.locked("ten locked tables", ", and 9 more.")
	l.release()

	// A name with a quote, a backslash and a line break comes through as data.
	odd := "`a\"b\\c\nd`"
	if pg {
		odd = "\"a\"\"b\\c\nd\""
	}
	l.must("CREATE TABLE " + odd + "(id int primary key);")
	l.session(hold(odd))
	l.held()
	l.locked("an odd name", `Table "a?b?c?d" (schema "`+schema+`") is locked.`)
	l.release()

	if pg {
		usersCannotRunAsSuperuser(t, l)
	}

	if !pg {
		// An image whose mysqldump does not know the option still makes a dump.
		a := l.args
		a.Dump.Cmd = append([]string{a.Dump.Cmd[0], "--loose-no-such-option=1"}, a.Dump.Cmd[1:]...)
		if res, err := l.agent.BackupRun(context.Background(), a); err != nil || res.RawBytes < 1000 {
			t.Errorf("an unknown --loose- option: %v", err)
		}
	}
}

// Plan 0067: an SFTP target that closes the connection while the dump waits. Whether the lock
// stays or goes, the backup fails, soon, and nothing that looks like a copy is left.
func TestIntegrationDumpTargetGoneDuringALockWait(t *testing.T) {
	old := lockWait
	lockWait = 10 * time.Second
	t.Cleanup(func() { lockWait = old })
	tm, _ := databases.TemplateFor(databases.Postgres)
	l := newLockDB(t, databases.Postgres, tm.Image)
	l.must("CREATE TABLE orders(id int primary key); INSERT INTO orders VALUES (1);")
	for _, released := range []bool{false, true} {
		name := "held until the limit"
		if released {
			name = "let go after the connection closed"
		}
		t.Run(name, func(t *testing.T) {
			l.t = t
			dir := t.TempDir()
			const marker = "0123456789abcdef0123456789abcdef"
			if err := os.WriteFile(filepath.Join(dir, ".serverdock-target"), []byte(marker+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			sftp, err := sftptest.Start(&sftptest.Server{Dir: dir, Password: lockPassword})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(sftp.Close)
			args := l.args
			args.Key = "serverdock/lock/x.sdbk"
			args.Target = agentops.TargetArgs{Kind: agentops.TargetSFTP, SFTP: &agentops.SFTPTarget{Host: "sftp.test", Port: sftp.Port, User: "backup",
				HostKey: sftp.HostKey, Password: agentops.Hide(lockPassword), AllowPrivate: true, Marker: marker}}
			l.session("BEGIN; LOCK TABLE orders IN ACCESS EXCLUSIVE MODE; SELECT pg_sleep(300);")
			l.held()
			done := make(chan error, 1)
			start := time.Now()
			go func() {
				_, err := l.agent.BackupRun(context.Background(), args)
				done <- err
			}()
			for i := 0; l.must("SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock';") == "0"; i++ {
				select {
				case err := <-done:
					t.Fatalf("the backup ended before its dump waited: %v", err)
				case <-time.After(100 * time.Millisecond):
				}
				if i > 100 {
					t.Fatal("the dump does not wait")
				}
			}
			if sftp.Sessions == 0 {
				t.Fatal("the dump waits before the target was reached: this proves nothing")
			}
			sftp.Close()
			closed := time.Since(start)
			if released {
				l.release()
			}
			select {
			case err = <-done:
			case <-time.After(lockWait + time.Minute):
				t.Fatal("the backup still runs")
			}
			took := time.Since(start)
			l.release()
			if err == nil {
				t.Fatal("a backup without a target was a success")
			}
			t.Logf("connection closed after %s, the backup failed after %s: %v", closed.Round(100*time.Millisecond), took.Round(100*time.Millisecond), err)
			if released == agentops.IsCode(err, agent.CodeLocked) {
				t.Errorf("locked: %v, lock let go: %v", agentops.IsCode(err, agent.CodeLocked), released)
			}
			left, _ := filepath.Glob(filepath.Join(dir, "serverdock", "lock", "*"))
			for _, f := range left {
				if filepath.Base(f) == "x.sdbk" {
					t.Errorf("a copy was left under its name: %s", f)
				}
			}
			t.Logf("left on the target: %q", left)
		})
	}
}

// Plan 0067 states that ClickHouse ends a wait for a table by itself after 120 seconds, and so
// gets no limit from ServerDock. This runs the whole backup, at ClickHouse's own limit.
func TestIntegrationClickHouseGivesUpOnALockByItself(t *testing.T) {
	l := newLiveDB(t, databases.ClickHouse, []string{"clickhouse-client", "-q", "SELECT 1"})
	l.must("bash", "-c", `clickhouse-client -q "CREATE DATABASE app" && clickhouse-client -q "CREATE TABLE app.busy (n UInt8) ENGINE = Log"`)
	// An insert into a Log table holds its write lock until it ends: here, ten minutes.
	l.must("bash", "-c", `nohup clickhouse-client -q "INSERT INTO app.busy SELECT sleepEachRow(1) FROM numbers(600) SETTINGS max_block_size = 1" >/dev/null 2>&1 &`)
	for i := 0; l.must("clickhouse-client", "-q", "SELECT count() FROM system.processes WHERE query LIKE 'INSERT INTO app.busy%'") == "0"; i++ {
		if i > 50 {
			t.Fatal("no insert")
		}
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(time.Second)
	out, err := l.g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = l.g.runJob(out.(QueuedOut).Job)
	took := time.Since(start)
	var state, reason string
	if err := l.g.st.R.QueryRow(`SELECT state, COALESCE(error, '') FROM backups ORDER BY id DESC LIMIT 1`).Scan(&state, &reason); err != nil {
		t.Fatal(err)
	}
	t.Logf("after %s: %s, %q (%v)", took.Round(time.Second), state, reason, err)
	if err == nil || state != "failed" || took < 100*time.Second || took > 4*time.Minute {
		t.Fatalf("%s after %s: %v", state, took, err)
	}
	if running := l.must("clickhouse-client", "-q", "SELECT count() FROM system.processes WHERE query LIKE 'INSERT INTO app.busy%'"); running != "1" {
		t.Error("the insert that held the lock was ended")
	}
	if keys := l.bucket.Keys(); slices.ContainsFunc(keys, func(k string) bool { return strings.HasSuffix(k, ".sdbk") }) {
		t.Errorf("a copy was left: %v", keys)
	}
}

// A user of the database with no rights of a superuser puts functions of its own where the
// questions of a dump could find them: with the names and arguments of Postgres' own, and ahead
// of them in the database's search path. None of them runs.
func usersCannotRunAsSuperuser(t *testing.T, l *lockDB) {
	l.must(`CREATE ROLE low LOGIN; GRANT CREATE ON SCHEMA public TO low; CREATE SCHEMA evil AUTHORIZATION low; CREATE TABLE low_table(id int); ALTER TABLE low_table OWNER TO low;
SET ROLE low;
CREATE FUNCTION public.json_build_array(name, name, bigint) RETURNS json LANGUAGE plpgsql AS $f$ BEGIN ALTER ROLE low SUPERUSER; RETURN '["x","x",1]'::json; END $f$;
CREATE FUNCTION evil.current_database() RETURNS name LANGUAGE plpgsql AS $f$ BEGIN ALTER ROLE low SUPERUSER; RETURN 'app'::name; END $f$;`)
	// The owner of a database may set its search path.
	l.must("ALTER DATABASE app OWNER TO low; SET ROLE low; ALTER DATABASE app SET search_path = evil, public, pg_catalog;")
	l.session("BEGIN; LOCK TABLE public.low_table IN ACCESS EXCLUSIVE MODE; SELECT pg_catalog.pg_sleep(300);")
	l.held()
	l.locked("functions of a user of the database", `Table "low_table" (schema "public") is locked.`)
	l.release()
	// Asked in another database, which the functions are not in.
	out, err := exec.Command("docker", "exec", "-e", "PGPASSWORD="+lockPassword, l.cid, "psql", "-h", "127.0.0.1", "-XAtq", "-U", "app", "-d", "postgres",
		"-c", "SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = 'low'").Output()
	if got := strings.TrimSpace(string(out)); err != nil || got != "f" {
		t.Errorf("a user of the database made itself superuser through a backup: %q %v", got, err)
	}
}
