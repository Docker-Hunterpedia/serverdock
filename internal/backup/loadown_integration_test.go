//go:build integration

package backup

import (
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
)

// A database is the load's own only with the mark this load made. One that a person or the
// dump made under the same name is never dropped, renamed or marked.
func TestIntegrationLoadLeavesOthers(t *testing.T) {
	box := newJobBox(t, databases.Postgres)
	g := box.g
	sql := func(db, q string) string {
		t.Helper()
		out, err := box.in([]string{"psql", "-At", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", db, "-c", q})
		if err != nil {
			t.Fatal(q, err, out)
		}
		return strings.TrimSpace(out)
	}
	sql("app", "CREATE TABLE t(n int); INSERT INTO t VALUES (1), (2)")
	const dump = loadedDump
	there := func(name string) bool {
		return sql("postgres", "SELECT count(*) FROM pg_database WHERE datname = '"+name+"'") == "1"
	}
	for _, name := range []string{"app_sdold", "app_sdload"} {
		id := g.upload(dump)
		sql("postgres", "CREATE DATABASE "+name)
		sql(name, "CREATE TABLE theirs(n int)")
		l, err := g.press(person(true), id, nil)
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s beside: %v %s %q", name, err, l.State, l.Error)
		}
		if !there(name) || sql(name, "SELECT to_regclass('theirs')") != "theirs" || sql("postgres", "SELECT shobj_description(oid, 'pg_database') IS NULL FROM pg_database WHERE datname = '"+name+"'") != "t" {
			t.Fatalf("a person's %s was touched", name)
		}
		if got := sql("app", "SELECT count(*) FROM t"); got != "2" {
			t.Fatal("the data is gone", got)
		}
		// A stop of ServerDock while this load was in the middle of loading.
		if _, err := g.st.W.Exec(`DELETE FROM jobs WHERE id = (SELECT job_id FROM loads WHERE id = ?)`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := g.st.W.Exec(`UPDATE loads SET state = 'running', stage = 'loading', was_empty = 0 WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
		cut := g.settle(id)
		if cut.State != loads.Failed || strings.Contains(cut.Error, "was loaded") {
			t.Errorf("settled with a person's %s beside: %s %q", name, cut.State, cut.Error)
		}
		if !there(name) {
			t.Fatalf("settling dropped a person's %s", name)
		}
		sql("postgres", "DROP DATABASE "+name)
	}
	// A dump that makes one of the names itself.
	hostile := strings.Replace(dump, "CREATE TABLE public.t", "commit; CREATE DATABASE app_sdold;\nbegin;\nCREATE TABLE public.t", 1)
	l, err := g.press(person(true), g.upload(hostile), nil)
	if err == nil || l.State == loads.Done || !strings.Contains(l.Error, "app_sdold") {
		t.Errorf("a dump made app_sdold: %v %s %q", err, l.State, l.Error)
	}
	if got := sql("app", "SELECT count(*) FROM t"); got != "2" {
		t.Error("the data of before is gone", got)
	}
	// And the next load says which one is in the way.
	id := g.upload(dump)
	if _, err := g.press(person(true), id, nil); err == nil || !strings.Contains(err.Error(), "app_sdold") {
		t.Errorf("the next load: %v", err)
	}
}
