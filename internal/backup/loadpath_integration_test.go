//go:build integration

package backup

import (
	"os/exec"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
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
