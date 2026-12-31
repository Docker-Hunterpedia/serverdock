//go:build integration

package backup

import (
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
