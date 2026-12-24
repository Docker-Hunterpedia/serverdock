//go:build integration

package localops

import (
	"context"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// What a load could lose without losing a table: the comparison of an upgrade notices each.
func TestIntegrationCompareNoticesLosses(t *testing.T) {
	check := func(t *testing.T, r *rig, engine string, env []string, sql func(string), changes []string) {
		h := &handlers{Deps{Docker: r.docker}}
		compare := func() agentops.Comparison {
			c, err := h.compare(context.Background(), r.container, engine, env)
			if err != nil {
				t.Fatal(err)
			}
			return c
		}
		last := compare()
		if again := compare(); again != last {
			t.Fatalf("an unchanged database differs: %+v %+v", last, again)
		}
		for _, change := range changes {
			sql(change)
			now := compare()
			if now == last {
				t.Errorf("not noticed: %s", change)
			}
			last = now
		}
	}
	t.Run("postgres", func(t *testing.T) {
		env := []string{"POSTGRES_USER=app", "POSTGRES_PASSWORD=right-pw", "POSTGRES_DB=app"}
		r := start(t, "postgres:17.6-alpine", env, nil, "pg_isready", "-h", "127.0.0.1")
		sql := func(q string) {
			docker(t, "exec", r.container, "psql", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", "app", "-c", q)
		}
		sql(`CREATE TABLE a(x int PRIMARY KEY, y int CHECK (y > 0)); CREATE TABLE b(x int); INSERT INTO a VALUES (1,1),(2,2); CREATE SEQUENCE s; SELECT setval('s', 40);
			CREATE VIEW v AS SELECT 1; CREATE MATERIALIZED VIEW m AS SELECT 1; CREATE INDEX i ON b(x); CREATE FUNCTION f() RETURNS int LANGUAGE sql AS 'SELECT 1';
			CREATE FUNCTION tf() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END'; CREATE TRIGGER tr BEFORE INSERT ON a FOR EACH ROW EXECUTE FUNCTION tf();
			CREATE POLICY p ON a USING (true); SELECT lo_from_bytea(5, 'abc')`)
		check(t, r, "postgres", env, sql, []string{`DELETE FROM a WHERE x = 2`, `SELECT setval('s', 39)`, `DROP VIEW v`, `DROP MATERIALIZED VIEW m`, `DROP INDEX i`,
			`ALTER TABLE a DROP CONSTRAINT a_y_check`, `CREATE OR REPLACE FUNCTION f() RETURNS int LANGUAGE sql AS 'SELECT 2'`, `DROP FUNCTION f()`, `DROP TRIGGER tr ON a`,
			`DROP POLICY p ON a`, `SELECT lo_unlink(5)`, `DROP TABLE b`})
	})
	t.Run("mysql", func(t *testing.T) {
		env := []string{"MYSQL_USER=app", "MYSQL_PASSWORD=right-pw", "MYSQL_DATABASE=app", "MYSQL_ROOT_PASSWORD=root-pw"}
		r := start(t, "mysql:8.4.6", env, nil, "mysql", "--protocol=TCP", "-h", "127.0.0.1", "-uroot", "-proot-pw", "-e", "SELECT 1")
		sql := func(q string) { docker(t, "exec", r.container, "mysql", "-uroot", "-proot-pw", "app", "-e", q) }
		sql(`CREATE TABLE a(x int PRIMARY KEY); CREATE TABLE b(x int); INSERT INTO a VALUES (1),(2); CREATE VIEW v AS SELECT 1; CREATE PROCEDURE p() SELECT 1;
			CREATE TRIGGER tr BEFORE INSERT ON a FOR EACH ROW SET NEW.x = NEW.x; CREATE EVENT e ON SCHEDULE EVERY 1 DAY STARTS '2099-01-01' DO DELETE FROM b`)
		// The comparison runs as root inside a helper, which needs no password.
		check(t, r, "mysql", []string{"MYSQL_PWD=root-pw"}, sql, []string{`DELETE FROM a WHERE x = 2`, `DROP VIEW v`, `DROP PROCEDURE p`, `DROP TRIGGER tr`, `DROP EVENT e`, `DROP TABLE b`})
	})
}
