//go:build integration

package backup

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
)

// A copy made before dumps left the transaction ids out can be loaded back into the database
// it came from, more than once, with what its rows say untouched and the server's history of
// ids kept; and a restore test of it says what is true. MySQL 9 has the ids on, 8.4 off.
func TestIntegrationMySQLOldCopyRestores(t *testing.T) {
	for _, c := range []struct{ image, gtid string }{{"mysql:8.4.6", "OFF"}, {"mysql:9.7.4", "ON"}} {
		t.Run(c.image, func(t *testing.T) {
			l := newLiveDBOf(t, databases.MySQL, c.image, []string{"sh", "-c", `mysql -h127.0.0.1 --protocol=tcp -uroot -p"$MYSQL_ROOT_PASSWORD" -e "SELECT 1"`})
			l.g.deps.MemAvailable = func() (uint64, bool) { return 64 << 30, true }
			sql := func(script string) string {
				t.Helper()
				cmd := exec.Command("docker", "exec", "-i", l.cid, "sh", "-c", `exec mysql -N -uroot -p"$MYSQL_ROOT_PASSWORD" app`)
				cmd.Stdin = strings.NewReader(script)
				out, err := cmd.Output()
				if err != nil {
					var said string
					if ee, ok := err.(*exec.ExitError); ok {
						said = string(ee.Stderr)
					}
					t.Fatal(err, said)
				}
				return strings.TrimSpace(string(out))
			}
			if got := sql("SELECT @@global.gtid_mode"); got != c.gtid {
				t.Fatalf("gtid_mode %q", got)
			}
			// Rows, a view and a routine that hold the words of the statement, also at the start of a line.
			sql("CREATE TABLE a(id int primary key, s text);\n" +
				`INSERT INTO a VALUES (1, 'SET @@GLOBAL.GTID_PURGED=x;'), (2, 'first\nSET @@GLOBAL.GTID_PURGED=\'y\';\nlast');` + "\n" +
				"CREATE VIEW v AS SELECT 'SET @@GLOBAL.GTID_PURGED=v;' AS c;\n" +
				"DELIMITER //\nCREATE PROCEDURE p()\nBEGIN\nSELECT 'kept\nSET @@GLOBAL.GTID_PURGED=p;';\nEND//\n")
			const all = "SELECT id, HEX(s) FROM a ORDER BY id; SELECT HEX(c) FROM v; CALL p();"
			seeded := sql(all)

			l.ops.oldMySQLDump = true
			l.g.manualBackup()
			l.ops.oldMySQLDump = false
			history := sql("SELECT REPLACE(@@global.gtid_executed, '\\n', '')")

			for i := 1; i <= 2; i++ {
				sql("DELETE FROM a; DROP VIEW v; DROP PROCEDURE p;")
				if err := l.restore(); err != nil {
					t.Fatalf("restore %d of an old copy: %v", i, err)
				}
				if got := sql(all); got != seeded {
					t.Fatalf("restore %d:\nwant %s\ngot  %s", i, seeded, got)
				}
			}
			if got := sql("SELECT GTID_SUBSET('" + history + "', @@global.gtid_executed)"); got != "1" {
				t.Errorf("transaction ids of before the restore are gone (%s)", history)
			}
			if err := l.g.test(map[string]any{}); err != nil {
				t.Fatal(err)
			}
			if last := l.g.lastTest(); last.State != "passed" {
				t.Errorf("the restore test: %+v", last)
			}
			t.Log("binary log:", sql("SELECT @@global.log_bin"))
		})
	}
}
