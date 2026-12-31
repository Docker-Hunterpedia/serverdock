package backup

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0067, D1: 30 minutes on a locked table, for Postgres and MySQL.
func TestADumpWaitsThirtyMinutesForALockedTable(t *testing.T) {
	p := prepared{info: databases.Info{User: "app", DBName: "app"}, env: map[string]string{"MYSQL_ROOT_PASSWORD": "pw"}}
	for engine, want := range map[string]string{
		databases.Postgres: "--lock-wait-timeout=1800000",
		databases.MySQL:    "--loose-init-command=SET SESSION lock_wait_timeout=1800",
	} {
		p.info.Engine = engine
		s, err := dumpSpec(p, false)
		if err != nil || !slices.Contains(s.Cmd, want) || s.LockWaitS != 1800 || len(s.LockCmd) == 0 {
			t.Fatalf("%s: %v %v %d", engine, err, s.Cmd, s.LockWaitS)
		}
		if r, _ := dumpSpec(p, true); r.LockWaitS != 0 || r.LockCmd != nil {
			t.Fatalf("%s: a restore has no such limit: %v", engine, r.Cmd)
		}
	}
}

// The reason of a locked backup starts with ServerDock's own words, and the hook is told the
// row of this very run.
func TestALockedBackupSaysSoAndNamesItsRow(t *testing.T) {
	g := newRig(t)
	g.database("mysql")
	g.target()
	var rows []int64
	g.deps.OnFinished = func(_ int64, _, _ bool, row int64) { rows = append(rows, row) }
	run := func() {
		out, err := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
		if err != nil {
			t.Fatal(err)
		}
		_ = g.runJob(out.(QueuedOut).Job)
	}
	reason := func(id int64) (s string) {
		g.st.R.QueryRow(`SELECT error FROM backups WHERE id = ?`, id).Scan(&s)
		return s
	}
	g.ops.runErr = &agent.OpError{Code: agent.CodeLocked, Msg: `Table "orders" (schema "app") is locked.`}
	run()
	if len(rows) != 1 || reason(rows[0]) != "the backup failed: "+store.LockWaitNote+` Table "orders" (schema "app") is locked.` {
		t.Fatalf("%v %q", rows, reason(rows[0]))
	}
	// Words of a database cannot take that place.
	g.ops.runErr = &agent.OpError{Code: agent.CodeDocker, Msg: "the dump command failed (exit 2): " + store.LockWaitNote}
	run()
	if len(rows) != 2 || rows[1] == rows[0] || strings.HasPrefix(reason(rows[1]), "the backup failed: "+store.LockWaitNote) {
		t.Fatalf("%v %q", rows, reason(rows[1]))
	}
}

// The panel knows a locked backup by the same words, to link the guide.
func TestThePanelKnowsTheLockWords(t *testing.T) {
	ts, err := os.ReadFile("../../web/src/lib/databases.ts")
	if err != nil || !strings.Contains(string(ts), "'the backup failed: "+store.LockWaitNote+"'") {
		t.Fatal(err, "web/src/lib/databases.ts has other words than store.LockWaitNote")
	}
}

// The questions a dump asks run as a superuser in the app's database: a fixed search path, and
// every function named with its schema.
func TestAPostgresDumpRunsWithAFixedSearchPath(t *testing.T) {
	p := prepared{info: databases.Info{Engine: databases.Postgres, User: "app", DBName: "app"}, env: map[string]string{}}
	s, err := dumpSpec(p, false)
	if err != nil || !slices.Equal(s.Env, []string{"PGOPTIONS=-c statement_timeout=0 -c search_path=pg_catalog"}) {
		t.Fatal(err, s.Env)
	}
	for _, q := range []string{s.LockCmd[len(s.LockCmd)-1], s.SizeCmd[len(s.SizeCmd)-1]} {
		for _, name := range []string{"json_build_array(", "count(", "current_database(", "pg_database_size(", " pg_locks", " pg_class", " pg_namespace", " pg_database "} {
			if strings.Count(q, name) != strings.Count(q, "pg_catalog."+strings.TrimSpace(name)) {
				t.Errorf("%q stands without its schema in %q", name, q)
			}
		}
	}
}
