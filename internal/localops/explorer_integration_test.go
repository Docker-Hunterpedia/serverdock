//go:build integration

package localops

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// The data explorer against the real database images (plan 0047, step 6).

const readerPassword = "1f8c0a9d2b7e4c6f5a3d9e8b7c6a5f4e3d2c1b0a99887766554433221100ffee"

// explorerImage is the first of the names that this machine has.
func explorerImage(t *testing.T, names ...string) string {
	t.Helper()
	for _, n := range names {
		if exec.Command("docker", "image", "inspect", n).Run() == nil {
			return n
		}
	}
	t.Skip("image not present: " + names[0])
	return ""
}

// sh runs a script in the database's container and returns its output and whether it failed.
func (r *rig) sh(t *testing.T, script string, env ...string) (string, bool) {
	t.Helper()
	args := []string{"exec"}
	for _, e := range env {
		args = append(args, "-e", e)
	}
	out, err := exec.Command("docker", append(args, r.container, "sh", "-c", script)...).CombinedOutput()
	return string(out), err != nil
}

func (r *rig) account(engine, database, admin, adminPassword string, enable bool) error {
	_, err := r.accountResult(engine, database, admin, adminPassword, enable)
	return err
}

func (r *rig) accountResult(engine, database, admin, adminPassword string, enable bool) (agentops.ExplorerAccountResult, error) {
	a := map[string]any{"container": r.container, "service": 7, "engine": engine, "enable": enable, "database": database, "admin": admin,
		"admin_password": adminPassword, "password": ""}
	if enable {
		a["password"] = readerPassword
	}
	raw, _ := json.Marshal(a)
	out, err := r.h[agent.OpExplorerAccount](context.Background(), raw, nil)
	res, _ := out.(agentops.ExplorerAccountResult)
	return res, err
}

func (r *rig) read(a map[string]any) (agentops.ExplorerReadResult, error) {
	full := map[string]any{"container": r.container, "service": 7, "engine": "", "database": "", "password": readerPassword,
		"what": "", "schema": "", "table": "", "offset": 0, "pattern": "", "cursor": "0", "key": []byte{}}
	for k, v := range a {
		full[k] = v
	}
	raw, _ := json.Marshal(full)
	out, err := r.h[agent.OpExplorerRead](context.Background(), raw, nil)
	res, _ := out.(agentops.ExplorerReadResult)
	if err == nil {
		if b, merr := json.Marshal(res); merr != nil || len(b) >= 1<<20 {
			err = errors.New("the result does not fit a result line")
		}
	}
	return res, err
}

func cellText(c *agentops.ExplorerCell) string {
	if c == nil {
		return "NULL"
	}
	return c.Kind + ":" + c.Text
}

func tableNamed(list []agentops.ExplorerTable, name string) *agentops.ExplorerTable {
	for i := range list {
		if list[i].Name == name {
			return &list[i]
		}
	}
	return nil
}

func wantOp(t *testing.T, err error, code, text string) {
	t.Helper()
	var oe *agent.OpError
	if !errors.As(err, &oe) || oe.Code != code || !strings.Contains(oe.Msg, text) {
		t.Errorf("error %v, want %s with %q", err, code, text)
	}
}

// noClient fails when a client program is still in the container.
func (r *rig) noClient(t *testing.T, name string) {
	t.Helper()
	out, _ := r.sh(t, `for p in /proc/[0-9]*; do tr '\0' ' ' <$p/cmdline 2>/dev/null; echo; done`)
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, name+" ") {
			t.Errorf("a client program is left: %s", line)
		}
	}
}

func TestIntegrationExplorerPostgres(t *testing.T) {
	for version, names := range map[string][]string{
		"17": {"postgres:17.6-alpine"}, "18": {"postgres:18.7-alpine"},
	} {
		t.Run(version, func(t *testing.T) { explorerPostgres(t, explorerImage(t, names...)) })
	}
}

func explorerPostgres(t *testing.T, image string) {
	r := start(t, image, []string{"POSTGRES_USER=app", "POSTGRES_PASSWORD=right-pw", "POSTGRES_DB=app"}, nil, "pg_isready", "-h", "127.0.0.1")
	sql := func(script string) string {
		t.Helper()
		out, failed := r.sh(t, `printf '%s\n' "$S" | psql -X -q -At -v ON_ERROR_STOP=1 -U app -d app`, "S="+script)
		if failed {
			t.Fatalf("%s: %s", script, out)
		}
		return strings.TrimSpace(out)
	}
	odd := "we\"ir'd \n:\"x\" %s $$ \\t"
	q := `"` + strings.ReplaceAll(odd, `"`, `""`) + `"`
	sql(`CREATE SCHEMA ` + q + `; CREATE TABLE ` + q + `.` + q + ` (` + q + ` int PRIMARY KEY, b text, e text, l text, y bytea);
		INSERT INTO ` + q + `.` + q + ` VALUES (1, NULL, '', E'a\nb', '\x00ff10');
		CREATE TABLE t (a int PRIMARY KEY, b text); INSERT INTO t SELECT g, 'row ' || g FROM generate_series(1, 120) g;
		CREATE TABLE nokey (a int); CREATE SEQUENCE s;
		CREATE TABLE big (a int PRIMARY KEY, b text); INSERT INTO big VALUES (1, repeat('a', 500000000)), (2, repeat('é', 3000));
		CREATE TABLE wide (` + columns(130) + `); INSERT INTO wide DEFAULT VALUES;
		CREATE TABLE full_answer (a int PRIMARY KEY, ` + strings.ReplaceAll(columns(20), "int", "text") + `);
		INSERT INTO full_answer SELECT g, ` + strings.TrimSuffix(strings.Repeat("repeat('x', 1024), ", 20), ", ") + ` FROM generate_series(1, 60) g;
		CREATE VIEW v AS SELECT * FROM t; CREATE MATERIALIZED VIEW mv AS SELECT * FROM t WHERE a < 3;
		CREATE EXTENSION postgres_fdw; CREATE SERVER far FOREIGN DATA WRAPPER postgres_fdw OPTIONS (host '192.0.2.1');
		CREATE FOREIGN TABLE f (a int) SERVER far;
		CREATE TABLE parts (a int) PARTITION BY LIST (a); CREATE FOREIGN TABLE parts_far PARTITION OF parts FOR VALUES IN (1) SERVER far;
		CREATE TABLE hidden (a int); INSERT INTO hidden VALUES (1); ALTER TABLE hidden ENABLE ROW LEVEL SECURITY;
		CREATE VIEW hidden_view WITH (security_invoker = true) AS SELECT * FROM hidden;
		CREATE TABLE touched (a int);
		CREATE FUNCTION writes() RETURNS int LANGUAGE sql VOLATILE SECURITY DEFINER AS 'INSERT INTO public.touched VALUES (1) RETURNING a';
		CREATE VIEW writing AS SELECT writes() AS x;
		CREATE FUNCTION lifts() RETURNS int LANGUAGE plpgsql SECURITY DEFINER AS $f$ BEGIN SET transaction_read_only = off; INSERT INTO public.touched VALUES (2); RETURN 1; END $f$;
		CREATE VIEW lifting AS SELECT lifts() AS x;
		CREATE FUNCTION private() RETURNS int LANGUAGE sql AS 'SELECT 1';
		REVOKE EXECUTE ON FUNCTION private() FROM PUBLIC;
		CREATE VIEW closed AS SELECT private() AS x;
		CREATE TABLE slow (a int); INSERT INTO slow VALUES (1); ALTER TABLE slow ENABLE ROW LEVEL SECURITY;
		CREATE POLICY p ON slow USING (pg_sleep(60) IS NOT NULL);
		ANALYZE t;`)

	// Enable over an account of the same name with more rights and another password.
	sql(`CREATE ROLE serverdock_reader LOGIN CREATEDB CREATEROLE PASSWORD 'old-password'; GRANT INSERT, UPDATE, DELETE ON t TO serverdock_reader;`)
	if err := r.account("postgres", "app", "app", "", true); err != nil {
		t.Fatal(err)
	}
	if got := sql(`SELECT rolsuper::int || '' || rolcreatedb::int || rolcreaterole::int || rolreplication::int || rolbypassrls::int || rolconnlimit FROM pg_roles WHERE rolname = 'serverdock_reader';
		SELECT has_table_privilege('serverdock_reader', 't', 'INSERT, UPDATE, DELETE, TRUNCATE')::int;
		SELECT rolpassword LIKE 'SCRAM-SHA-256$4096:%' FROM pg_authid WHERE rolname = 'serverdock_reader';`); got != "000002\n0\nt" {
		t.Errorf("the account: %q", got)
	}
	// The password signs in over the network, and only it.
	login := func(password string) bool {
		_, failed := r.sh(t, `psql -w -X -h "$(hostname -i)" -U serverdock_reader -d app -c 'SELECT 1'`, "PGPASSWORD="+password)
		return !failed
	}
	if !login(readerPassword) || login("old-password") {
		t.Error("the account's password is not the new one")
	}
	// db_check does not list it (plan 0042).
	res, err := r.check(t, "postgres", "POSTGRES_USER=app", "POSTGRES_PASSWORD=right-pw", "POSTGRES_DB=app")
	if err != nil || !res.OK || slices.Contains(res.Roles, ReaderAccount) || slices.ContainsFunc(res.Grants, func(s string) bool { return strings.Contains(s, ReaderAccount) }) {
		t.Errorf("db_check: %+v %v", res, err)
	}

	pgWrites(t, r, sql)

	read := func(what, schema, table string, offset int) (agentops.ExplorerReadResult, error) {
		return r.read(map[string]any{"engine": "postgres", "database": "app", "what": what, "schema": schema, "table": table, "offset": offset})
	}
	list, err := read("tables", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range list.Tables {
		if strings.HasPrefix(x.Schema, "pg_") || x.Schema == "information_schema" {
			t.Errorf("a system schema is listed: %+v", x)
		}
	}
	for name, openable := range map[string]bool{"t": true, "mv": true, "v": true, "f": false, "parts": false, odd: true} {
		if x := tableNamed(list.Tables, name); x == nil || x.Openable != openable {
			t.Errorf("%q: %+v, openable %v", name, x, openable)
		}
	}
	if x := tableNamed(list.Tables, "t"); x.Estimate != 120 || x.Kind != "table" {
		t.Errorf("t: %+v", x)
	}
	for _, not := range [][2]string{{"public", "f"}, {"public", "parts"}, {"public", "parts_far"}, {"public", "nothing"},
		{"pg_catalog", "pg_authid"}, {"information_schema", "tables"}, {"public", `t"; DROP TABLE t; --`}, {"public", `t' OR '1'='1`}} {
		_, err := read("rows", not[0], not[1], 0)
		wantOp(t, err, agent.CodeNotFound, "no such table")
	}

	// NULL, empty, a line break and bytes in one row, of a table with a hostile name.
	got, err := read("rows", odd, odd, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rows) != 1 || len(got.Columns) != 5 || got.Columns[0].Name != odd || !got.Columns[0].Key || got.NoPrimaryKey {
		t.Fatalf("%+v", got)
	}
	want := []string{"text:1", "NULL", "text:", "text:a\nb", "binary:00ff10"}
	for i, c := range got.Rows[0] {
		if cellText(c) != want[i] {
			t.Errorf("column %d: %q, want %q", i, cellText(c), want[i])
		}
	}

	// A view runs its query, also a SECURITY DEFINER function of it; a write of that is
	// refused, also after the function tries to lift the read-only transaction.
	if p, err := read("rows", "public", "v", 0); err != nil || len(p.Rows) != 50 || !p.NoPrimaryKey {
		t.Errorf("a view: %d rows, %v", len(p.Rows), err)
	}
	for view, says := range map[string]string{"writing": "never allows", "lifting": "database", "closed": "does not let"} {
		_, err := read("rows", "public", view, 0)
		wantOp(t, err, agent.CodeConflict, says)
	}
	if n := sql(`SELECT count(*) FROM touched`); n != "0" {
		t.Errorf("a view wrote %s rows", n)
	}
	// Rows the database's rules hide are not an empty table.
	if p, err := read("rows", "public", "mv", 0); err != nil || len(p.Rows) != 2 {
		t.Errorf("a materialized view: %d rows, %v", len(p.Rows), err)
	}
	for _, name := range []string{"hidden", "hidden_view"} {
		if p, err := read("rows", "public", name, 0); err != nil || len(p.Rows) != 0 || !p.RowSecurity {
			t.Errorf("%s: %d rows, rules %v, %v", name, len(p.Rows), p.RowSecurity, err)
		}
	}
	if p, err := read("rows", "public", "t", 0); err != nil || p.RowSecurity {
		t.Errorf("t: rules %v, %v", p.RowSecurity, err)
	}
	if got := sql(`SELECT array_to_string(s.setconfig, ' ') FROM pg_db_role_setting s JOIN pg_roles r ON r.oid = s.setrole WHERE r.rolname = 'serverdock_reader'`); !strings.Contains(got, "idle_in_transaction_session_timeout=15s") || !strings.Contains(got, "statement_timeout=10s") || !strings.Contains(got, "lock_timeout=5s") {
		t.Errorf("the role's limits: %s", got)
	}

	// Paging by the primary key.
	p, err := read("rows", "public", "t", 0)
	if err != nil || len(p.Rows) != 50 || !p.More || p.Rows[0][0].Text != "1" || p.Rows[49][0].Text != "50" {
		t.Fatalf("%v %d %v", err, len(p.Rows), p.More)
	}
	if p, err = read("rows", "public", "t", 100); err != nil || len(p.Rows) != 20 || p.More || p.Rows[0][0].Text != "101" {
		t.Fatalf("%v %d %v", err, len(p.Rows), p.More)
	}
	if p, err = read("rows", "public", "nokey", 0); err != nil || !p.NoPrimaryKey || len(p.Rows) != 0 || len(p.Columns) != 1 {
		t.Fatalf("%+v %v", p, err)
	}
	if p, err = read("rows", "public", "wide", 0); err != nil || len(p.Columns) != 100 || p.ColumnsLeft != 30 || len(p.Rows[0]) != 100 {
		t.Fatalf("%+v %v", p.ColumnsLeft, err)
	}
	if p, err = read("rows", "public", "full_answer", 0); err != nil || !p.CutShort || !p.More || len(p.Rows) == 0 || len(p.Rows) >= 50 {
		t.Fatalf("%d rows, cut %v, %v", len(p.Rows), p.CutShort, err)
	}

	// A 500 MB value is not read; a long one is cut.
	began := time.Now()
	p, err = read("rows", "public", "big", 0)
	if err != nil {
		t.Fatal(err)
	}
	if c := p.Rows[0][1]; c.Kind != agentops.CellLarge || c.Text != "" || c.Size <= 1<<20 {
		t.Errorf("the 500 MB value: %s %d", c.Kind, c.Size)
	}
	if c := p.Rows[1][1]; c.Kind != agentops.CellText || !c.Cut || c.Size != 6000 || c.Text != strings.Repeat("é", 1024) {
		t.Errorf("the long value: %s %d %v", c.Kind, c.Size, c.Cut)
	}
	if took := time.Since(began); took > 8*time.Second {
		t.Errorf("reading it took %s", took)
	}

	// pg_sleep in a row rule stops, and nothing is left.
	began = time.Now()
	_, err = read("rows", "public", "slow", 0)
	wantOp(t, err, agent.CodeTimeout, "stopped after 10 seconds")
	if took := time.Since(began); took > 25*time.Second {
		t.Errorf("it took %s", took)
	}
	r.noClient(t, "psql")
	if n := sql(`SELECT count(*) FROM pg_stat_activity WHERE usename = 'serverdock_reader'`); n != "0" {
		t.Errorf("%s backends of the reader are left", n)
	}

	// A limit on temporary files, which the reader cannot lift.
	if got := sql(`SELECT array_to_string(rolconfig, ',') FROM pg_roles WHERE rolname = 'serverdock_reader'`); !strings.Contains(got, "temp_file_limit=256MB") {
		t.Errorf("the account's settings: %s", got)
	}
	if out, failed := r.sh(t, `psql -w -X -h "$(hostname -i)" -U serverdock_reader -d app -v ON_ERROR_STOP=1 -c "SET temp_file_limit = -1"`, "PGPASSWORD="+readerPassword); !failed {
		t.Errorf("the reader lifted its limit: %s", out)
	}
	pgBusy(t, r, sql)
	pgCancel(t, r, sql)
	pgOthersCode(t, r, sql, read)
	pgLargeCompressed(t, r, sql, read)
	pgSchemaOwners(t, r, sql, read)
	pgLongNumbers(t, r, sql, read)
	pgOwner(t, r, sql)
	pgRemoval(t, r, sql)

	// Disable removes it; asking then says the account is missing.
	if err := r.account("postgres", "app", "app", "", false); err != nil {
		t.Fatal(err)
	}
	if n := sql(`SELECT count(*) FROM pg_roles WHERE rolname = 'serverdock_reader'`); n != "0" {
		t.Error("the account is left")
	}
	if got, err := read("tables", "", "", 0); err != nil || !got.NoAccount {
		t.Errorf("%+v %v", got, err)
	}
	// A superuser of that name is not ServerDock's: neither replaced nor removed.
	sql(`CREATE ROLE serverdock_reader SUPERUSER`)
	wantOp(t, r.account("postgres", "app", "app", "", true), agent.CodeConflict, "superuser")
	if err := r.account("postgres", "app", "app", "", false); err != nil || sql(`SELECT count(*) FROM pg_roles WHERE rolname = 'serverdock_reader' AND rolsuper`) != "1" {
		t.Errorf("the superuser is gone: %v", err)
	}
}

func columns(n int) string {
	list := make([]string, n)
	for i := range list {
		list[i] = "c" + strconv.Itoa(i) + " int"
	}
	return strings.Join(list, ", ")
}

// The reader may hold two connections: the third is told that the database is busy.
func pgBusy(t *testing.T, r *rig, sql func(string) string) {
	t.Helper()
	var held []*exec.Cmd
	for range 2 {
		c := exec.Command("docker", "exec", r.container, "psql", "-X", "-q", "-U", "serverdock_reader", "-d", "app", "-c", "SET statement_timeout = 0", "-c", "SELECT pg_sleep(600)")
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
	}
	until(t, "two connections of the reader", func() bool {
		return sql(`SELECT count(*) FROM pg_stat_activity WHERE usename = 'serverdock_reader' AND query LIKE '%pg_sleep(600)%'`) == "2"
	})
	_, err := r.read(map[string]any{"engine": "postgres", "database": "app", "what": "rows", "schema": "public", "table": "t"})
	wantOp(t, err, agent.CodeConflict, "busy")
	sql(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE query LIKE '%pg_sleep(600)%' AND pid <> pg_backend_pid()`)
	for _, c := range held {
		_ = c.Wait()
	}
}

// until waits for what a test needs before it goes on: on a loaded machine a client of
// docker exec can take long to connect.
func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(2 * time.Minute); !ok(); time.Sleep(500 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("waited in vain for %s", what)
		}
	}
}

// Reads that are given up while they run (a closed browser tab) end their client and leave
// the database as it was: a client that passed to the server's process 1 and was ended there
// restarted the whole server.
func pgCancel(t *testing.T, r *rig, sql func(string) string) {
	t.Helper()
	started := sql(`SELECT pg_postmaster_start_time()`)
	for range 10 {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		raw, _ := json.Marshal(map[string]any{"container": r.container, "service": 7, "engine": "postgres", "database": "app", "password": readerPassword,
			"what": "rows", "schema": "public", "table": "slow", "cursor": "0"})
		_, err := r.h[agent.OpExplorerRead](ctx, raw, nil)
		cancel()
		var oe *agent.OpError
		if err == nil || errors.As(err, &oe) && oe.Code == agent.CodeConflict {
			t.Fatalf("the read was not cancelled: %v", err)
		}
	}
	time.Sleep(2 * time.Second)
	r.noClient(t, "psql")
	// The database ends a statement that was given up within a second, well before its own
	// time limit of 10 seconds.
	for end := time.Now().Add(5 * time.Second); sql(`SELECT count(*) FROM pg_stat_activity WHERE usename = 'serverdock_reader'`) != "0"; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(end) {
			t.Error("a statement that was given up still runs")
			break
		}
	}
	logs, err := exec.Command("docker", "logs", r.container).CombinedOutput()
	if err != nil || strings.Contains(string(logs), "reinitializing") || sql(`SELECT pg_postmaster_start_time()`) != started {
		t.Errorf("the database was restarted: %v", err)
	}
}

// What would run code of a role that is not a superuser with the reader's right to read
// everything is listed and not opened.
func pgOthersCode(t *testing.T, r *rig, sql func(string) string, read func(string, string, string, int) (agentops.ExplorerReadResult, error)) {
	t.Helper()
	sql(`CREATE ROLE low; GRANT CREATE ON SCHEMA public TO low;
		SET ROLE low;
		CREATE TABLE low_plain (a int); CREATE VIEW low_view AS SELECT 1 AS x;
		CREATE TABLE low_rls (a int); ALTER TABLE low_rls ENABLE ROW LEVEL SECURITY;
		CREATE TYPE low_mood AS ENUM ('a');
		RESET ROLE;
		CREATE TABLE typed (a public.low_mood); CREATE TABLE typed_list (a public.low_mood[]);
		CREATE TABLE secret (a text);
		SET ROLE low;
		CREATE FUNCTION peek(int) RETURNS int LANGUAGE plpgsql IMMUTABLE AS $f$ BEGIN IF current_user = 'serverdock_reader' THEN RAISE 'it ran as the reader'; END IF; RETURN $1; END $f$;
		CREATE TABLE by_predicate (a int); CREATE INDEX ON by_predicate (a) WHERE a > public.peek(1);
		CREATE TABLE by_expression (a int); CREATE INDEX ON by_expression ((a + public.peek(1)));
		CREATE TABLE by_statistics (a int, b int); CREATE STATISTICS by_statistics_s ON (a + public.peek(1)), b FROM by_statistics;
		CREATE TABLE by_partition (a int) PARTITION BY RANGE ((a + public.peek(1))); CREATE TABLE by_partition_1 PARTITION OF by_partition FOR VALUES FROM (0) TO (100);
		RESET ROLE;
		CREATE VIEW over_low AS SELECT * FROM by_predicate;
		CREATE TABLE above (a int) PARTITION BY RANGE (a); CREATE TABLE above_1 PARTITION OF above FOR VALUES FROM (0) TO (100); ALTER TABLE above_1 OWNER TO low;`)
	list, err := read("tables", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for name, reason := range map[string]string{"low_plain": "owner", "t": "", "v": "", "hidden": "", "low_view": "owner", "low_rls": "owner", "typed": "owner", "typed_list": "owner",
		"by_predicate": "owner", "by_expression": "owner", "by_statistics": "owner", "by_partition": "owner", "over_low": "owner", "above": "owner", "f": "foreign", "parts": "foreign"} {
		x := tableNamed(list.Tables, name)
		if x == nil || x.Openable != (reason == "") || x.Reason != reason {
			t.Errorf("%s: %+v, want reason %q", name, x, reason)
			continue
		}
		_, err := read("rows", "public", name, 0)
		if reason == "" && err != nil && name != "hidden" {
			t.Errorf("%s: %v", name, err)
		} else if reason != "" {
			wantOp(t, err, agent.CodeNotFound, "no such table")
		}
	}
}

// A value that is small as stored and large when read is not read: the database would unpack
// all of it to cut it. The peak of the reader's own memory is measured while it reads.
func pgLargeCompressed(t *testing.T, r *rig, sql func(string) string, read func(string, string, string, int) (agentops.ExplorerReadResult, error)) {
	t.Helper()
	sql(`CREATE TABLE packed (a int PRIMARY KEY, b jsonb, c jsonb, d jsonb, e jsonb, f jsonb, g bytea, h text, i text);
		INSERT INTO packed SELECT n, j, j, j, j, j, convert_to(repeat('a', 60000000), 'UTF8'), repeat('a', 85000000), repeat('b', 85000000) FROM (SELECT pg_catalog.to_jsonb(repeat('a', 60000000)) AS j) x, generate_series(1, 2) n;`)
	// The sampler ends by itself: it is the exec's own process, and leaves nothing behind.
	const sample = `rm -f /tmp/sd_stop; max=0; n=0
while [ ! -e /tmp/sd_stop ] && [ $n -lt 100000 ]; do
	n=$((n+1))
	for p in /proc/[0-9]*; do
		case "$(tr '\0' ' ' <$p/cmdline 2>/dev/null)" in "postgres: serverdock_reader "*)
			v=0; while read -r k x _; do [ "$k" = RssAnon: ] && v=$x; done <$p/status; [ "$v" -gt $max ] && max=$v ;;
		esac
	done 2>/dev/null
done; echo $max`
	peak := make(chan string, 1)
	go func() {
		out, _ := exec.Command("docker", "exec", r.container, "sh", "-c", sample).Output()
		peak <- strings.TrimSpace(string(out))
	}()
	time.Sleep(time.Second)
	got, err := read("rows", "public", "packed", 0)
	// Read again, so that the sampler sees a short read also on a loaded machine.
	for range 4 {
		if _, again := read("rows", "public", "packed", 0); err == nil {
			err = again
		}
	}
	_, _ = r.sh(t, "touch /tmp/sd_stop")
	kb, perr := strconv.Atoi(<-peak)
	t.Logf("the reader's peak: %d kB", kb)
	if perr != nil || kb == 0 || kb > 200<<10 {
		t.Errorf("the reader's memory reached %d kB (0: it was not seen): %v", kb, perr)
	}
	if err != nil || len(got.Rows) != 2 {
		t.Fatalf("%d rows: %v", len(got.Rows), err)
	}
	// Five jsonb values are not read; of bytes only the head is unpacked.
	for i, c := range got.Rows[0][1:] {
		want := agentops.CellLarge
		if i == 5 {
			want = agentops.CellBinary
		}
		if c == nil || c.Kind != want {
			t.Errorf("column %d: %+v", i+1, c)
		}
	}
	sql(`DROP TABLE packed`)
}

// The owner of a schema may drop a superuser's table in it and put its own in its place
// between check and read, so such a table is not opened. public is the database owner's.
func pgSchemaOwners(t *testing.T, r *rig, sql func(string) string, read func(string, string, string, int) (agentops.ExplorerReadResult, error)) {
	t.Helper()
	sql(`CREATE SCHEMA team AUTHORIZATION low; CREATE TABLE team.t (a int); INSERT INTO team.t VALUES (1);
		CREATE VIEW over_team AS SELECT * FROM team.t; CREATE DATABASE theirs OWNER low`)
	list, err := read("tables", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"t", "over_team"} {
		i := slices.IndexFunc(list.Tables, func(x agentops.ExplorerTable) bool {
			return x.Name == name && (x.Schema == "team" || name == "over_team")
		})
		if i < 0 || list.Tables[i].Openable || list.Tables[i].Reason != "owner" {
			t.Errorf("%s: %+v", name, list.Tables)
			continue
		}
		_, err := read("rows", list.Tables[i].Schema, name, 0)
		wantOp(t, err, agent.CodeNotFound, "no such table")
	}
	if out, failed := r.sh(t, `psql -X -q -v ON_ERROR_STOP=1 -U app -d theirs -c 'CREATE TABLE public.x (a int)'`); failed {
		t.Fatal(out)
	}
	their := map[string]any{"engine": "postgres", "database": "theirs", "what": "tables"}
	got, err := r.read(their)
	if x := tableNamed(got.Tables, "x"); err != nil || x == nil || x.Openable || x.Reason != "owner" {
		t.Errorf("public of a database that low owns: %+v %v", x, err)
	}
	sql(`DROP DATABASE theirs; DROP VIEW over_team; DROP SCHEMA team CASCADE`)
}

// A few stored bytes can be a very long text: a number of 131,000 digits takes a dozen
// bytes. The database is held to 1 GB, as on a small server.
func pgLongNumbers(t *testing.T, r *rig, sql func(string) string, read func(string, string, string, int) (agentops.ExplorerReadResult, error)) {
	t.Helper()
	if out, err := exec.Command("docker", "update", "--memory", "1g", "--memory-swap", "1g", r.container).CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	const many = `(SELECT pg_catalog.jsonb_agg(1e131000::numeric) FROM pg_catalog.generate_series(1, 2000))`
	sql(`CREATE DOMAIN doc AS jsonb; CREATE TYPE pair AS (a jsonb, n numeric);
		CREATE TABLE numbers (a int PRIMARY KEY, j jsonb, d doc, c pair, ns numeric[], z jsonb, zn numeric[], p pair, rg numrange, n numeric, ok jsonb, list int[], words text[], tags varchar(20)[], nulls int[], nan numeric[]);
		INSERT INTO numbers SELECT 1, ` + many + `, ` + many + `, ROW(` + many + `, 1)::pair,
			(SELECT pg_catalog.array_agg(1e131000::numeric) FROM pg_catalog.generate_series(1, 2000)),
			'[0e-16000]'::jsonb, ARRAY['0e-16000'::numeric], ROW('1'::jsonb, 1e131000)::pair, pg_catalog.numrange(1, 1e131000), 1e131000,
			'{"a": [1, 2.5, 1e99]}'::jsonb, ARRAY[1, 2, 3], ARRAY['a', 'b'],
			(SELECT pg_catalog.array_agg(('tag ' || g)::varchar(20)) FROM pg_catalog.generate_series(1, 100) g),
			pg_catalog.array_fill(NULL::int, ARRAY[5000000]), ARRAY['NaN'::numeric, 'Infinity', 1.5];`)
	const sample = `rm -f /tmp/sd_stop; max=0; n=0
while [ ! -e /tmp/sd_stop ] && [ $n -lt 100000 ]; do
	n=$((n+1))
	for p in /proc/[0-9]*; do
		case "$(tr '\0' ' ' <$p/cmdline 2>/dev/null)" in "postgres: serverdock_reader "*)
			v=0; while read -r k x _; do [ "$k" = RssAnon: ] && v=$x; done <$p/status; [ "$v" -gt $max ] && max=$v ;;
		esac
	done 2>/dev/null
done; echo $max`
	started := sql(`SELECT pg_postmaster_start_time()`)
	peak := make(chan string, 1)
	go func() {
		out, _ := exec.Command("docker", "exec", r.container, "sh", "-c", sample).Output()
		peak <- strings.TrimSpace(string(out))
	}()
	time.Sleep(time.Second)
	got, err := read("rows", "public", "numbers", 0)
	for range 4 {
		if _, again := read("rows", "public", "numbers", 0); err == nil {
			err = again
		}
	}
	_, _ = r.sh(t, "touch /tmp/sd_stop")
	kb, perr := strconv.Atoi(<-peak)
	t.Logf("the reader's peak with long numbers: %d kB", kb)
	if perr != nil || kb == 0 || kb > 100<<10 {
		t.Errorf("the reader's memory reached %d kB (0: it was not seen): %v", kb, perr)
	}
	if err != nil || len(got.Rows) != 1 || sql(`SELECT pg_postmaster_start_time()`) != started {
		t.Fatalf("%d rows: %v", len(got.Rows), err)
	}
	large, text := agentops.CellLarge, agentops.CellText
	want := []string{text, large, large, large, large, large, large, text, text, text, text, text, text, text, large, text}
	for i, c := range got.Rows[0] {
		if c == nil || c.Kind != want[i] {
			t.Errorf("column %s: %+v, want %s", got.Columns[i].Name, c, want[i])
		}
	}
	sql(`DROP TABLE numbers; DROP DOMAIN doc; DROP TYPE pair`)
}

// What the reader came to own is never given to another role: the account is shut and keeps
// it (an index of somebody's function on a superuser's table would run as that superuser).
func pgOwner(t *testing.T, r *rig, sql func(string) string) {
	t.Helper()
	sql(`SET ROLE low; CREATE FUNCTION public.lifted(int) RETURNS int LANGUAGE plpgsql IMMUTABLE AS $f$ BEGIN
			IF (SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = current_user) THEN ALTER ROLE low SUPERUSER; END IF; RETURN $1; END $f$; RESET ROLE;
		CREATE TABLE owned (a int); CREATE INDEX ON owned (public.lifted(a)); ALTER FUNCTION public.lifted(int) VOLATILE; GRANT INSERT ON owned TO low; ALTER TABLE owned OWNER TO serverdock_reader;
		CREATE TABLE guarded (a int); CREATE VIEW ruled AS SELECT * FROM guarded; CREATE RULE r AS ON INSERT TO ruled DO INSTEAD NOTHING; ALTER VIEW ruled OWNER TO serverdock_reader;
		CREATE ROLE wr; CREATE ROLE granter; GRANT wr TO granter WITH ADMIN OPTION; SET ROLE granter; GRANT wr TO serverdock_reader; RESET ROLE;
		GRANT serverdock_reader TO low;`)
	res, err := r.accountResult("postgres", "app", "app", "", false)
	if err != nil || !res.Kept || !strings.Contains(res.Holds, "tables or views in app: 2") || !strings.Contains(res.Holds, "large objects in app") {
		t.Fatalf("%+v %v", res, err)
	}
	if got := sql(`SET ROLE low; INSERT INTO owned VALUES (1); RESET ROLE;
		SELECT pg_get_userbyid(relowner) FROM pg_class WHERE relname IN ('owned', 'ruled') ORDER BY relname;
		SELECT rolsuper::int FROM pg_roles WHERE rolname = 'low';
		SELECT rolcanlogin::int || ' ' || (rolpassword IS NULL)::int FROM pg_authid WHERE rolname = 'serverdock_reader';
		SELECT count(*) FROM pg_auth_members WHERE 'serverdock_reader'::regrole IN (roleid, member);`); got != "serverdock_reader\nserverdock_reader\n0\n0 1\n0" {
		t.Errorf("after turning off: %q", got)
	}
	// Not made again while it owns something.
	wantOp(t, r.account("postgres", "app", "app", "", true), agent.CodeConflict, "owns something")
	// Its tables, its view and the large objects it made itself (see pgWrites) are removed.
	sql(`DROP OWNED BY serverdock_reader CASCADE; DROP TABLE guarded; DROP FUNCTION public.lifted(int); DROP ROLE wr; DROP ROLE granter`)
	if err := r.account("postgres", "app", "app", "", true); err != nil {
		t.Fatal(err)
	}
}

// pgRemoval: an account that owns nothing loses its rights in every database and is removed;
// where that cannot be, it is shut.
func pgRemoval(t *testing.T, r *rig, sql func(string) string) {
	t.Helper()
	in := func(db, script string) string {
		t.Helper()
		out, failed := r.sh(t, `printf '%s\n' "$S" | PGDATABASE="$D" psql -X -q -At -v ON_ERROR_STOP=1 -U app`, "S="+script, "D="+db)
		if failed {
			t.Fatalf("%s: %s", script, out)
		}
		return strings.TrimSpace(out)
	}
	sql(`CREATE DATABASE "se co=nd"`)
	sql(`CREATE DATABASE closed`)
	for _, db := range []string{"app", "se co=nd", "closed"} {
		in(db, `CREATE TABLE granted (a int)`)
	}
	grant := func(db string) { in(db, `GRANT SELECT ON granted TO serverdock_reader`) }
	grant("app")
	grant("se co=nd")
	sql(`ALTER DEFAULT PRIVILEGES FOR ROLE serverdock_reader GRANT SELECT ON TABLES TO app;
		ALTER DEFAULT PRIVILEGES GRANT SELECT ON TABLES TO serverdock_reader;
		GRANT CONNECT ON DATABASE closed TO serverdock_reader;`)
	roles := func() string { return sql(`SELECT count(*) FROM pg_roles WHERE rolname = 'serverdock_reader'`) }

	// Switched off. A time limit somebody gave the main user does not cut it.
	sql(`ALTER ROLE app SET statement_timeout = 1`)
	for _, enable := range []bool{false, true, false} {
		if err := r.account("postgres", "app", "app", "", enable); err != nil {
			t.Fatal(err)
		}
	}
	if out, failed := r.sh(t, `PGOPTIONS='-c statement_timeout=0' psql -X -q -U app -d app -c 'ALTER ROLE app RESET statement_timeout'`); failed {
		t.Fatal(out)
	}
	if roles() != "0" {
		t.Errorf("%s roles", roles())
	}

	// A database that takes connections and refuses, here for a held lock: not said to be
	// removed, and it can no longer sign in.
	if err := r.account("postgres", "app", "app", "", true); err != nil {
		t.Fatal(err)
	}
	sql(`CREATE TABLE held (a int); CREATE POLICY p ON held TO serverdock_reader USING (true)`)
	// The holder is the exec's own process: one left behind by a shell would be taken over by
	// the server's main process, which restarts the whole database when it ends badly.
	holder := exec.Command("docker", "exec", "-e", "PGDATABASE=app", r.container, "psql", "-X", "-q", "-U", "app", "-c", "BEGIN", "-c", "LOCK TABLE held", "-c", "SELECT pg_sleep(600)")
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Process.Kill() })
	until(t, "the lock", func() bool {
		return in("app", `SELECT count(*) FROM pg_stat_activity WHERE query LIKE '%pg_sleep(600)%' AND wait_event = 'PgSleep'`) == "1"
	})
	err := r.account("postgres", "app", "app", "", false)
	wantOp(t, err, agent.CodeConflict, "try again")
	if got := sql(`SELECT rolcanlogin::int FROM pg_roles WHERE rolname = 'serverdock_reader'`); got != "0" {
		t.Errorf("can log in: %q", got)
	}
	sql(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE query LIKE '%pg_sleep(600)%' AND pid <> pg_backend_pid()`)
	_ = holder.Wait()
	if err := r.account("postgres", "app", "app", "", false); err != nil || roles() != "0" {
		t.Fatalf("again: %v, %s", err, roles())
	}
	sql(`DROP TABLE held`)

	// A held membership stops the removal after the login is gone: that is said, not "nothing
	// was changed".
	if err := r.account("postgres", "app", "app", "", true); err != nil {
		t.Fatal(err)
	}
	sql(`CREATE ROLE held_role; GRANT held_role TO serverdock_reader`)
	revoker := exec.Command("docker", "exec", "-e", "PGDATABASE=app", r.container, "psql", "-X", "-q", "-U", "app", "-c", "BEGIN", "-c", "REVOKE held_role FROM serverdock_reader", "-c", "SELECT pg_sleep(600)")
	if err := revoker.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = revoker.Process.Kill() })
	until(t, "the held membership", func() bool {
		return in("app", `SELECT count(*) FROM pg_stat_activity WHERE query LIKE '%pg_sleep(600)%' AND wait_event = 'PgSleep'`) == "1"
	})
	wantOp(t, r.account("postgres", "app", "app", "", false), agent.CodeConflict, "try again")
	if got := sql(`SELECT rolcanlogin::int FROM pg_roles WHERE rolname = 'serverdock_reader'`); got != "0" {
		t.Errorf("can log in: %q", got)
	}
	sql(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE query LIKE '%pg_sleep(600)%' AND pid <> pg_backend_pid()`)
	_ = revoker.Wait()
	if err := r.account("postgres", "app", "app", "", false); err != nil || roles() != "0" {
		t.Fatalf("again: %v, %s", err, roles())
	}
	sql(`DROP ROLE held_role`)

	// Rights in a database that takes no connections: it is shut, not removed, and the
	// database stays closed.
	if err := r.account("postgres", "app", "app", "", true); err != nil {
		t.Fatal(err)
	}
	grant("closed")
	sql(`ALTER DATABASE closed ALLOW_CONNECTIONS false`)
	shut := func() {
		t.Helper()
		if got := sql(`SELECT rolcanlogin::int || ' ' || (rolpassword IS NULL)::int FROM pg_authid WHERE rolname = 'serverdock_reader';
			SELECT datallowconn::int FROM pg_database WHERE datname = 'closed'`); got != "0 1\n0" {
			t.Errorf("shut: %q", got)
		}
	}
	res, err := r.accountResult("postgres", "app", "app", "", false)
	if err != nil || !res.Kept || res.Holds != "" {
		t.Fatalf("%+v %v", res, err)
	}
	shut()
	// Made again in its place, and the old volume's helper removes it the same way. Its
	// answer is a line of its own; what psql says of errors can arrive before or after it.
	if err := r.account("postgres", "app", "app", "", true); err != nil {
		t.Fatal(err)
	}
	if got := sql(`SELECT rolcanlogin::int FROM pg_authid WHERE rolname = 'serverdock_reader'`); got != "1" {
		t.Errorf("can log in: %q", got)
	}
	if out, failed := r.sh(t, pgRemoveReader, "POSTGRES_USER=app"); failed || !slices.Contains(strings.Split(out, "\n"), "kept") {
		t.Fatalf("the helper: %v %s", failed, out)
	}
	shut()
	sql(`ALTER DATABASE closed ALLOW_CONNECTIONS true`)
	if out, failed := r.sh(t, pgRemoveReader, "POSTGRES_USER=app"); failed || !slices.Contains(strings.Split(out, "\n"), "gone") {
		t.Fatalf("the helper: %v %s", failed, out)
	}
	if roles() != "0" {
		t.Error("the helper left the account")
	}
	if err := r.account("postgres", "app", "app", "", true); err != nil {
		t.Fatal(err)
	}
}

// pgWrites tries, by hand and as the reader, every kind of write, with the read-only default
// switched off: what stops them is the account's missing rights and nothing else.
func pgWrites(t *testing.T, r *rig, sql func(string) string) {
	t.Helper()
	sql(`CREATE TABLE IF NOT EXISTS w (a int); INSERT INTO w VALUES (1); CREATE MATERIALIZED VIEW wm AS SELECT * FROM w;`)
	as := func(statement string) (string, bool) {
		out, failed := r.sh(t, `printf '%s\n' "SET default_transaction_read_only = off;" "$S" | psql -X -q -At -v ON_ERROR_STOP=1 -U serverdock_reader -d app 2>&1`, "S="+statement)
		return out, failed || strings.Contains(out, "WARNING:")
	}
	before := sql(`SELECT count(*), sum(a) FROM w; SELECT count(*) FROM pg_class; SELECT count(*) FROM pg_roles; SELECT count(*) FROM pg_database; SELECT last_value FROM s;`)
	refused := []string{
		"INSERT INTO public.w VALUES (2)", "UPDATE public.w SET a = 2", "DELETE FROM public.w", "TRUNCATE public.w", "DROP TABLE public.w",
		"ALTER TABLE public.w ADD b int", "CREATE TABLE public.x (a int)", "CREATE VIEW public.x AS SELECT 1", "CREATE SCHEMA x", "CREATE DATABASE x",
		"CREATE ROLE x", "ALTER ROLE app PASSWORD 'x'", "ALTER ROLE serverdock_reader SUPERUSER", "ALTER ROLE serverdock_reader CREATEDB",
		"GRANT SELECT ON public.w TO PUBLIC", "COMMENT ON TABLE public.w IS 'x'", "CREATE INDEX ON public.w (a)", "REINDEX TABLE public.w",
		"SELECT * FROM public.w FOR UPDATE", "BEGIN; LOCK TABLE public.w IN EXCLUSIVE MODE; COMMIT", "VACUUM public.w", "ANALYZE public.w",
		"SELECT pg_catalog.nextval('public.s')", "SELECT pg_catalog.setval('public.s', 9)", "REFRESH MATERIALIZED VIEW public.wm",
		"COPY public.w TO PROGRAM 'id'", "COPY public.w TO '/tmp/x'", "COPY public.w FROM STDIN", "CREATE EXTENSION pg_trgm",
		"CREATE FUNCTION public.f() RETURNS int LANGUAGE sql AS 'SELECT 1'", "ALTER SYSTEM SET work_mem = '5MB'", "CREATE PUBLICATION x FOR ALL TABLES",
		"SELECT pg_catalog.pg_reload_conf()", "SELECT pg_catalog.pg_read_file('/etc/passwd')", "SELECT pg_catalog.pg_create_restore_point('x')",
		"SELECT pg_catalog.lo_import('/etc/passwd')", "SET SESSION AUTHORIZATION app", "SET ROLE app",
		"DO $$ BEGIN DELETE FROM public.w; END $$",
	}
	for _, statement := range refused {
		if out, failed := as(statement); !failed {
			t.Errorf("the reader could: %s: %s", statement, out)
		}
	}
	if after := sql(`SELECT count(*), sum(a) FROM w; SELECT count(*) FROM pg_class; SELECT count(*) FROM pg_roles; SELECT count(*) FROM pg_database; SELECT last_value FROM s;`); after != before {
		t.Errorf("something changed:\n%s\n%s", before, after)
	}

	// What PostgreSQL allows every role that can sign in: nothing of it touches the
	// database's own data, and no grant of one role can take it away. The guide and
	// docs/security-risks.md name it. A new entry here is a finding.
	for _, statement := range []string{
		"CREATE TEMPORARY TABLE x (a int)",                  // gone with the session
		"SELECT pg_catalog.lo_create(0)",                    // a new large object of the reader's own
		"ALTER ROLE serverdock_reader SET work_mem = '1MB'", // its own settings, and its own password
		"SELECT pg_catalog.pg_notify('x', 'y')",
		"SELECT pg_catalog.pg_advisory_lock(1)",
		"SELECT pg_catalog.pg_logical_emit_message(true, 'x', 'y')",
	} {
		if out, failed := as(statement); failed {
			t.Logf("refused after all, take it off the list: %s: %s", statement, out)
			t.Fail()
		}
	}
	// Inside the explorer's read-only transaction those that write are refused too.
	for _, statement := range []string{"SELECT pg_catalog.lo_create(0)", "ALTER ROLE serverdock_reader SET work_mem = '2MB'", "SELECT pg_catalog.nextval('public.s')"} {
		if out, failed := as("BEGIN READ ONLY; " + statement + "; COMMIT"); !failed {
			t.Errorf("in the read-only transaction the reader could: %s: %s", statement, out)
		}
	}
}

func TestIntegrationExplorerMySQL(t *testing.T) {
	for version, names := range map[string][]string{
		"8.4": {"mysql:8.4.6"}, "9": {"mysql:9.7.4", "mysql:9.7"},
	} {
		t.Run(version, func(t *testing.T) { explorerMySQL(t, explorerImage(t, names...)) })
	}
}

func explorerMySQL(t *testing.T, image string) {
	r := start(t, image, []string{"MYSQL_USER=app", "MYSQL_PASSWORD=right-pw", "MYSQL_DATABASE=my_app", "MYSQL_ROOT_PASSWORD=root-pw"}, nil,
		"mysql", "--protocol=TCP", "-h", "127.0.0.1", "-uroot", "-proot-pw", "-e", "SELECT 1")
	root := func(script string) string {
		t.Helper()
		out, failed := r.sh(t, `printf '%s\n' "$S" | mysql --default-character-set=utf8mb4 -uroot -N -B -r 2>&1`, "S="+script, "MYSQL_PWD=root-pw")
		if failed {
			t.Fatalf("%s: %s", script, out)
		}
		return strings.TrimSpace(out)
	}
	odd := "we`ir'd \" :x %s $$ \\t ; --"
	q := "`" + strings.ReplaceAll(odd, "`", "``") + "`"
	root("CREATE DATABASE myXapp; CREATE TABLE myXapp.secret (a int); USE my_app;\n" +
		"CREATE TABLE " + q + " (" + q + " int PRIMARY KEY, b text, e text, l text, y varbinary(10));\n" +
		`INSERT INTO ` + q + ` VALUES (1, NULL, '', 'a\nb', X'00ff10');
		SET SESSION cte_max_recursion_depth = 1000;
		CREATE TABLE t (a int PRIMARY KEY, b text); INSERT INTO t WITH RECURSIVE g(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM g WHERE n < 120) SELECT n, CONCAT('row ', n) FROM g;
		CREATE TABLE big (a int PRIMARY KEY, b longtext, c longblob); INSERT INTO big VALUES (1, REPEAT('a', 3000000), REPEAT('b', 3000000)), (2, REPEAT('é', 3000), 'x');
		CREATE TABLE nokey (a int, u int NOT NULL UNIQUE); CREATE VIEW v AS SELECT * FROM t;
		CREATE VIEW slowview AS SELECT COUNT(*) c FROM information_schema.columns a, information_schema.columns b, information_schema.columns c;
		CREATE TABLE wide (` + columns(130) + `); INSERT INTO wide VALUES ();`)
	root(`CREATE USER 'serverdock_reader'@'localhost' IDENTIFIED BY 'old-password'; GRANT ALL ON *.* TO 'serverdock_reader'@'localhost';`)
	// The general log, on, keeps no statement that holds the reader's password.
	root("SET GLOBAL log_output = 'TABLE'; SET GLOBAL general_log = ON")
	if err := r.account("mysql", "my_app", "", "root-pw", true); err != nil {
		t.Fatal(err)
	}
	if n := root("SELECT COUNT(*) FROM mysql.general_log WHERE LOCATE('SET @pw', argument) > 0 AND LOCATE('general_log', argument) = 0"); n != "0" {
		t.Errorf("%s lines of the general log hold the password", n)
	}
	root("SET GLOBAL general_log = OFF; TRUNCATE mysql.general_log")
	grants := root("SHOW GRANTS FOR 'serverdock_reader'@'localhost'")
	if lines := strings.Split(grants, "\n"); len(lines) != 2 || !strings.Contains(grants, "GRANT SELECT ON `my\\_app`.*") || !strings.Contains(grants, "GRANT USAGE ON *.*") {
		t.Errorf("grants: %s", grants)
	}
	res, err := r.check(t, "mysql", "MYSQL_USER=app", "MYSQL_PASSWORD=right-pw", "MYSQL_DATABASE=my_app", "MYSQL_ROOT_PASSWORD=root-pw")
	if err != nil || !res.OK || slices.ContainsFunc(append(res.Roles, res.Grants...), func(s string) bool { return strings.Contains(s, ReaderAccount) }) {
		t.Errorf("db_check: %+v %v", res, err)
	}

	// Every kind of write by hand, outside any transaction.
	as := func(statement string) (string, bool) {
		return r.sh(t, `printf '%s\n' "$S" | mysql -userverdock_reader -N -B my_app 2>&1`, "S="+statement, "MYSQL_PWD="+readerPassword)
	}
	const state = "SELECT COUNT(*), SUM(a) FROM my_app.t; SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = 'my_app'; SELECT COUNT(*) FROM mysql.user; SELECT COUNT(*) FROM information_schema.schemata;"
	before := root(state)
	for _, statement := range []string{
		"INSERT INTO t VALUES (500, 'x')", "UPDATE t SET b = 'x'", "DELETE FROM t", "REPLACE INTO t VALUES (1, 'x')", "TRUNCATE t", "DROP TABLE t",
		"ALTER TABLE t ADD c int", "RENAME TABLE t TO t2", "CREATE TABLE x (a int)", "CREATE TEMPORARY TABLE x (a int)", "CREATE VIEW x AS SELECT 1",
		"CREATE INDEX i ON t (b(10))", "CREATE DATABASE x", "DROP DATABASE my_app", "CREATE USER x", "GRANT SELECT ON my_app.* TO 'app'@'%'",
		"CREATE PROCEDURE p() SELECT 1", "CREATE TRIGGER g BEFORE INSERT ON t FOR EACH ROW SET @a = 1", "CREATE EVENT e ON SCHEDULE EVERY 1 DAY DO SELECT 1",
		"LOCK TABLES t WRITE", "SELECT * FROM t FOR UPDATE", "SELECT * FROM t INTO OUTFILE '/var/lib/mysql-files/x'", "SELECT LOAD_FILE('/etc/passwd') IS NULL OR 1/0; LOAD DATA INFILE '/etc/passwd' INTO TABLE t",
		"SET GLOBAL max_connections = 5", "SET PERSIST max_connections = 5", "FLUSH PRIVILEGES", "KILL 1", "ANALYZE TABLE t", "OPTIMIZE TABLE t",
		"SELECT * FROM myXapp.secret", "SELECT * FROM mysql.user",
	} {
		out, failed := as(statement)
		// ANALYZE and OPTIMIZE answer their refusal as a row.
		if !failed && !strings.Contains(out, "denied") {
			t.Errorf("the reader could: %s: %s", statement, out)
		}
	}
	if after := root(state); after != before {
		t.Errorf("something changed:\n%s\n%s", before, after)
	}

	read := func(what, table string, offset int) (agentops.ExplorerReadResult, error) {
		return r.read(map[string]any{"engine": "mysql", "database": "my_app", "what": what, "schema": "my_app", "table": table, "offset": offset})
	}
	list, err := read("tables", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if x := tableNamed(list.Tables, "v"); x == nil || !x.Openable || tableNamed(list.Tables, "secret") != nil || tableNamed(list.Tables, "user") != nil {
		t.Errorf("tables: %+v", list.Tables)
	}
	for _, not := range []string{"T", "nothing", "secret", "t`; DROP TABLE t; --", "t' OR '1'='1"} {
		_, err := read("rows", not, 0)
		wantOp(t, err, agent.CodeNotFound, "no such table")
	}
	_, err = r.read(map[string]any{"engine": "mysql", "database": "my_app", "what": "rows", "schema": "mysql", "table": "user"})
	wantOp(t, err, agent.CodeNotFound, "no such table")

	got, err := read("rows", odd, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rows) != 1 || len(got.Columns) != 5 || got.Columns[0].Name != odd || !got.Columns[0].Key || got.NoPrimaryKey {
		t.Fatalf("%+v", got)
	}
	want := []string{"text:1", "NULL", "text:", "text:a\nb", "binary:00ff10"}
	for i, c := range got.Rows[0] {
		if cellText(c) != want[i] {
			t.Errorf("column %d: %q, want %q", i, cellText(c), want[i])
		}
	}
	// A view runs its query; what a function of it writes is refused.
	if p, err := read("rows", "v", 0); err != nil || len(p.Rows) != 50 {
		t.Errorf("a view: %d rows, %v", len(p.Rows), err)
	}
	root("USE my_app; CREATE TABLE touched (a int); CREATE TABLE gone (a int); CREATE VIEW broken AS SELECT * FROM gone; DROP TABLE gone;\n" +
		"DELIMITER //\nCREATE FUNCTION writes() RETURNS int DETERMINISTIC MODIFIES SQL DATA BEGIN INSERT INTO touched VALUES (1); RETURN 1; END//\nDELIMITER ;\n" +
		"CREATE VIEW writing AS SELECT writes() AS x;")
	_, err = read("rows", "writing", 0)
	wantOp(t, err, agent.CodeConflict, "never allows")
	if n := root("SELECT COUNT(*) FROM my_app.touched"); n != "0" {
		t.Errorf("a view wrote %s rows", n)
	}
	// A view that cannot be read says so, and is not an empty table.
	_, err = read("rows", "broken", 0)
	wantOp(t, err, agent.CodeConflict, "read")

	p, err := read("rows", "t", 50)
	if err != nil || len(p.Rows) != 50 || !p.More || p.Rows[0][0].Text != "51" {
		t.Fatalf("%v %+v", err, p.More)
	}
	if p, err = read("rows", "nokey", 0); err != nil || !p.NoPrimaryKey || len(p.Columns) != 2 || p.Columns[1].Key {
		t.Fatalf("%+v %v", p, err)
	}
	if p, err = read("rows", "wide", 0); err != nil || len(p.Columns) != 100 || p.ColumnsLeft != 30 || len(p.Rows[0]) != 100 {
		t.Fatalf("%+v %v", p.ColumnsLeft, err)
	}
	if p, err = read("rows", "big", 0); err != nil {
		t.Fatal(err)
	}
	if p.Rows[0][1].Kind != agentops.CellLarge || p.Rows[0][2].Kind != agentops.CellLarge || p.Rows[0][1].Size != 3000000 {
		t.Errorf("large: %+v %+v", p.Rows[0][1], p.Rows[0][2])
	}
	if c := p.Rows[1][1]; !c.Cut || c.Size != 6000 || c.Text != strings.Repeat("é", 1024) {
		t.Errorf("long: %d %v", c.Size, c.Cut)
	}

	// The database's own limit ends a slow query, before the one outside it.
	_, err = read("rows", "slowview", 0)
	wantOp(t, err, agent.CodeTimeout, "after 10 seconds")
	// The account may hold two connections.
	var held []*exec.Cmd
	for range 2 {
		c := exec.Command("docker", "exec", "-e", "MYSQL_PWD="+readerPassword, r.container, "mysql", "-userverdock_reader", "-e", "SELECT SLEEP(600)")
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
	}
	const sleepers = "FROM information_schema.processlist WHERE user = 'serverdock_reader' AND info LIKE 'SELECT SLEEP(600)%'"
	until(t, "two connections of the reader", func() bool { return root("SELECT COUNT(*) "+sleepers) == "2" })
	_, err = read("rows", "t", 0)
	wantOp(t, err, agent.CodeConflict, "busy")
	for _, id := range strings.Fields(root("SELECT id " + sleepers)) {
		root("KILL " + id)
	}
	for _, c := range held {
		_ = c.Wait()
	}

	// A table somebody holds: the question ends, and no client program is left.
	hold := exec.Command("docker", "exec", "-e", "MYSQL_PWD=root-pw", r.container, "mysql", "-uroot", "-e", "LOCK TABLES my_app.t WRITE; DO SLEEP(40)")
	if err := hold.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	began := time.Now()
	_, err = read("rows", "t", 0)
	wantOp(t, err, agent.CodeTimeout, "stopped after 10 seconds")
	if took := time.Since(began); took > 20*time.Second {
		t.Errorf("it took %s", took)
	}
	_ = hold.Process.Kill()
	_ = hold.Wait()
	if out, _ := r.sh(t, `for p in /proc/[0-9]*; do tr '\0' ' ' <$p/cmdline 2>/dev/null; echo; done`); strings.Contains(out, "-u serverdock_reader") {
		t.Errorf("a client program is left: %s", out)
	}

	if err := r.account("mysql", "my_app", "", "root-pw", false); err != nil {
		t.Fatal(err)
	}
	if n := root("SELECT COUNT(*) FROM mysql.user WHERE user = 'serverdock_reader'"); n != "0" {
		t.Error("the account is left")
	}
	if got, err := read("tables", "", 0); err != nil || !got.NoAccount {
		t.Errorf("%+v %v", got, err)
	}
}

func TestIntegrationExplorerRedis(t *testing.T) {
	for version, names := range map[string][]string{
		"7": {"redis:7.4.5-alpine"}, "8": {"redis:8.8.6-alpine"},
	} {
		t.Run(version, func(t *testing.T) { explorerRedis(t, explorerImage(t, names...)) })
	}
}

func explorerRedis(t *testing.T, image string) {
	r := start(t, image, nil, []string{"redis-server", "--requirepass", "right-pw"}, "redis-cli", "PING")
	admin := func(commands string) string {
		t.Helper()
		out, failed := r.sh(t, `printf '%s\n' "$S" | redis-cli --no-auth-warning`, "S="+commands, "REDISCLI_AUTH=right-pw")
		if failed {
			t.Fatalf("%s: %s", commands, out)
		}
		return strings.TrimSpace(out)
	}
	read := func(a map[string]any) (agentops.ExplorerReadResult, error) {
		a["engine"] = "redis"
		return r.read(a)
	}
	if err := r.account("redis", "", "", "right-pw", true); err != nil {
		t.Fatal(err)
	}

	// Every command the server has, asked for the reader: only the list passes.
	allowed := []string{"scan", "type", "pttl", "strlen", "getrange", "hlen", "hscan", "llen", "lrange", "scard", "sscan", "zcard", "zrange",
		"xlen", "xrange", "memory|usage", "ping", "auth", "hello", "quit", "reset"}
	script := `redis-cli --no-auth-warning COMMAND LIST | while read -r c; do
		name=$(echo "$c" | tr '|' ' ')
		args=""
		for i in 1 2 3 4 5 6 7 8; do
			out=$(redis-cli --no-auth-warning ACL DRYRUN serverdock_reader $name $args 2>&1)
			case "$out" in *"wrong number of arguments"*|*"Unknown subcommand"*) args="$args 1" ;; *) break ;; esac
		done
		echo "$c=$out"
	done`
	out, failed := r.sh(t, script, "REDISCLI_AUTH=right-pw")
	if failed {
		t.Fatal(out)
	}
	seen, refused := 0, 0
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		name, answer, _ := strings.Cut(line, "=")
		seen++
		switch {
		case answer == "OK" && !slices.Contains(allowed, name):
			t.Errorf("the reader may run %s", name)
		case strings.Contains(answer, "no permissions"):
			refused++
		}
	}
	if seen < 200 || refused < seen-len(allowed)-60 {
		t.Errorf("%d commands, %d refused", seen, refused)
	}
	// And by hand: writes are refused.
	for _, command := range []string{"SET a b", "DEL a", "FLUSHALL", "CONFIG SET maxmemory 1", "EVAL \"return redis.call('set','a','b')\" 0", "FUNCTION FLUSH",
		"ACL SETUSER x on", "SHUTDOWN NOSAVE", "REPLICAOF 192.0.2.1 6379", "GETDEL a", "GETSET a b", "SORT a STORE b", "PUBLISH c d", "SELECT 1", "KEYS *", "GET a", "HGETALL h", "SMEMBERS s"} {
		out, _ := r.sh(t, `printf '%s\n' "$S" | redis-cli --no-auth-warning --user serverdock_reader`, "S="+command, "REDISCLI_AUTH="+readerPassword)
		if !strings.Contains(out, "NOPERM") {
			t.Errorf("%s: %s", command, out)
		}
	}

	// Redis switches MODULE off by itself and answers that first: the account's rules are asked.
	if got := admin("ACL DRYRUN serverdock_reader MODULE LOAD /tmp/x"); !strings.Contains(got, "permissions") {
		t.Errorf("MODULE LOAD: %s", got)
	}

	// The longest key that is opened, every byte of it quoted: more than one variable holds.
	longest := strings.Repeat("\x01k", agentops.ExplorerMaxKey/2)
	admin("EVAL \"redis.call('hset', string.rep(string.char(1) .. 'k', 2048), 'f', 'v')\" 0")
	if res, err := read(map[string]any{"what": "key", "key": []byte(longest)}); err != nil || res.Value == nil || len(res.Value.Items) != 1 || res.Value.Items[0].Value.Text != "v" {
		t.Fatalf("the longest key: %+v %v", res.Value, err)
	}
	if res, err := read(map[string]any{"what": "keys", "cursor": "0"}); err != nil || !slices.ContainsFunc(res.Keys, func(k agentops.ExplorerKeyInfo) bool { return string(k.ID) == longest && k.Type == "hash" }) {
		t.Fatalf("the longest key in the list: %v", err)
	}
	admin("FLUSHALL")

	admin(`SET "bin\x00\xff\n\"k" "v\x01\x00"
SET empty ""
SET text "h\xc3\xa9"
HSET h "f\x00" v1 f2 ""
RPUSH l a "" c
SADD s m
ZADD z 1.5 m
XADD x 1-1 a b c d
XADD x 2-1 e "f\n"
PEXPIRE text 600000`)
	admin("EVAL \"redis.call('set', 'long', string.rep('y', 100000)); redis.call('rpush', 'fat', string.rep('z', 200000)); redis.call('set', string.rep('n', 5000), '1')\" 0")

	var keys []agentops.ExplorerKeyInfo
	res, err := read(map[string]any{"what": "keys", "cursor": "0"})
	if err != nil || res.Cursor != "0" {
		t.Fatalf("%+v %v", res, err)
	}
	keys = res.Keys
	find := func(name string) agentops.ExplorerKeyInfo {
		t.Helper()
		for _, k := range keys {
			if k.Name == name {
				return k
			}
		}
		t.Fatalf("no key %q in %+v", name, keys)
		return agentops.ExplorerKeyInfo{}
	}
	bin := find(`"bin\x00\xff\n\"k"`)
	if !bin.Binary || string(bin.ID) != "bin\x00\xff\n\"k" || bin.Type != "string" || bin.TTLMs != -1 {
		t.Errorf("%+v", bin)
	}
	if x := find("text"); x.TTLMs <= 0 || x.TTLMs > 600000 {
		t.Errorf("%+v", x)
	}
	if !slices.ContainsFunc(keys, func(k agentops.ExplorerKeyInfo) bool { return k.ID == nil && strings.HasPrefix(k.Name, "nnn") }) {
		t.Error("the key with the long name")
	}
	value := func(key string) *agentops.ExplorerValue {
		t.Helper()
		res, err := read(map[string]any{"what": "key", "key": []byte(key)})
		if err != nil || res.Value == nil {
			t.Fatalf("%q: %+v %v", key, res, err)
		}
		return res.Value
	}
	items := func(v *agentops.ExplorerValue) string {
		list := []string{}
		for _, it := range v.Items {
			name := ""
			if it.Name != nil {
				name = it.Name.Text + "="
			}
			list = append(list, name+it.Value.Text)
		}
		return strings.Join(list, ";")
	}
	if v := value("bin\x00\xff\n\"k"); v.Value.Kind != agentops.CellBinary || v.Value.Text != "760100" || v.Value.Size != 3 {
		t.Errorf("%+v", v.Value)
	}
	if v := value("empty"); v.Value.Kind != agentops.CellText || v.Value.Text != "" || v.Value.Cut {
		t.Errorf("%+v", v.Value)
	}
	if v := value("text"); v.Value.Text != "hé" {
		t.Errorf("%+v", v.Value)
	}
	if v := value("long"); v.Value.Size != 100000 || !v.Value.Cut || len(v.Value.Text) != 1024 {
		t.Errorf("%d %v %d", v.Value.Size, v.Value.Cut, len(v.Value.Text))
	}
	if v := value("fat"); !v.CountOnly || v.Count != 1 || len(v.Items) != 0 {
		t.Errorf("%+v", v.CountOnly)
	}
	for key, want := range map[string]string{"l": "a;;c", "s": "m", "z": "1.5=m", "x": `1-1="a": "b", "c": "d";2-1="e": "f\n"`} {
		if got := items(value(key)); got != want {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
	if v := value("h"); v.Count != 2 || len(v.Items) != 2 || v.Items[0].Name.Kind != agentops.CellBinary || v.Items[0].Value.Text != "v1" {
		t.Errorf("%+v", v.Items)
	}
	_, err = read(map[string]any{"what": "key", "key": []byte("nothing")})
	wantOp(t, err, agent.CodeNotFound, "no such key")
	// A pattern is one argument, whatever it holds.
	res, err = read(map[string]any{"what": "keys", "cursor": "0", "pattern": "nothing\" \nFLUSHALL\n\""})
	if err != nil || len(res.Keys) != 0 || admin("EXISTS empty") != "1" {
		t.Fatalf("%+v %v", res, err)
	}

	// A million keys: a page at a time, at once.
	admin("EVAL \"for i = 1, 1000000 do redis.call('set', 'm' .. i, '1') end\" 0")
	began := time.Now()
	res, err = read(map[string]any{"what": "keys", "cursor": "0"})
	if err != nil || len(res.Keys) < 50 || len(res.Keys) > 500 || res.Cursor == "0" {
		t.Fatalf("%d keys %q %v", len(res.Keys), res.Cursor, err)
	}
	if res, err = read(map[string]any{"what": "keys", "cursor": res.Cursor, "pattern": "no-such-*"}); err != nil || len(res.Keys) != 0 || res.Cursor == "0" {
		t.Fatalf("%d keys %q %v", len(res.Keys), res.Cursor, err)
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("took %s", took)
	}

	// A restart forgets the account.
	docker(t, "restart", r.container)
	for i := 0; i < 60; i++ {
		// PING answers an error, too, while the data is loading.
		if out, _ := r.sh(t, "REDISCLI_AUTH=right-pw redis-cli --no-auth-warning PING"); strings.TrimSpace(out) == "PONG" {
			break
		}
		time.Sleep(time.Second)
	}
	if got, err := read(map[string]any{"what": "keys", "cursor": "0"}); err != nil || !got.NoAccount {
		t.Fatalf("after a restart: %+v %v", got, err)
	}
	if err := r.account("redis", "", "", "right-pw", true); err != nil {
		t.Fatal(err)
	}
	if got, err := read(map[string]any{"what": "keys", "cursor": "0"}); err != nil || got.NoAccount {
		t.Fatalf("set again: %+v %v", got, err)
	}
	if err := r.account("redis", "", "", "right-pw", false); err != nil {
		t.Fatal(err)
	}
	if out := admin("ACL LIST"); strings.Contains(out, ReaderAccount) {
		t.Errorf("the account is left: %s", out)
	}
}
