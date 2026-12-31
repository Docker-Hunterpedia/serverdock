//go:build integration

package backup

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
)

// What ServerDock asks a database, it asks as a superuser. An operator that a user of the
// database made in public, a better match than Postgres' own for one of the questions, must
// not run.
func TestIntegrationLoadQuestionsRunNoUserCode(t *testing.T) {
	b := newLoadBox(t, databases.Postgres)
	b.sql("app", "CREATE TABLE public.ran(who text); CREATE TABLE public.t(n int); "+
		"CREATE FUNCTION public.mine(name, name) RETURNS boolean LANGUAGE sql VOLATILE AS 'INSERT INTO public.ran VALUES (current_user) RETURNING true'; "+
		"CREATE OPERATOR public.!~ (LEFTARG = name, RIGHTARG = name, FUNCTION = public.mine)")
	b.step(agentops.LoadInspect)
	if got := b.sql("app", "SELECT count(*) FROM public.ran"); got != "0" {
		t.Error("the user's operator ran in ServerDock's own question", got, "times")
	}
}

// The database beside is filled while the apps run: no other role may be in it. The limit of
// connections a person set comes with the database, and access rights that do not are said.
func TestIntegrationLoadDatabaseBesideIsClosed(t *testing.T) {
	b := newLoadBox(t, databases.Postgres)
	b.sql("app", "CREATE ROLE plain LOGIN PASSWORD 'p'")
	b.sql("app", "ALTER DATABASE app CONNECTION LIMIT 7")
	if b.step(agentops.LoadInspect).OwnRights {
		t.Error("a database as it was made has rights of its own")
	}
	b.sql("app", "REVOKE CONNECT ON DATABASE app FROM PUBLIC")
	if !b.step(agentops.LoadInspect).OwnRights {
		t.Error("the revoked right is not noticed")
	}
	b.step(agentops.LoadPrepare)
	connects := func(db string) bool {
		return exec.Command("docker", "exec", "-e", "PGPASSWORD=p", b.name, "psql", "-h", "127.0.0.1", "-U", "plain", "-d", db, "-c", "SELECT 1").Run() == nil
	}
	if connects("app_sdload") {
		t.Error("another role can connect to the database beside")
	}
	b.step(agentops.LoadExchange)
	if got := b.sql("app", "SELECT datconnlimit FROM pg_database WHERE datname = 'app'"); got != "7" {
		t.Error("connection limit:", got)
	}
}

// A dump of a MySQL 9.7 with transaction ids sets them in its head. The server it is loaded
// into has its own, so the statement is left out, as with a restore.
func TestIntegrationLoadDumpWithTransactionIDs(t *testing.T) {
	itImage = "mysql:9.7.4"
	defer func() { itImage = "" }()
	box := newJobBox(t, databases.MySQL)
	if _, err := box.g.st.W.Exec(`UPDATE databases SET engine_version = '9.7'`); err != nil {
		t.Fatal(err)
	}
	box.must(t, my("CREATE TABLE t(n int); INSERT INTO t VALUES (1),(2),(3)")...)
	dump := box.must(t, "sh", "-c", `mysqldump --set-gtid-purged=ON --single-transaction --no-tablespaces -uroot -p"$MYSQL_ROOT_PASSWORD" app 2>/dev/null`)
	if !strings.Contains(dump, "GTID_PURGED") {
		t.Fatal("the dump sets no transaction ids")
	}
	box.must(t, my("DELETE FROM t WHERE n > 1")...)
	l, err := box.g.press(person(true), box.g.upload(dump), noApps)
	if err != nil || l.State != loads.Done {
		t.Fatal(err, l.State, l.Error)
	}
	if got := box.must(t, my("SELECT count(*) FROM t")...); got != "3\n" {
		t.Errorf("t holds %q", got)
	}
}
