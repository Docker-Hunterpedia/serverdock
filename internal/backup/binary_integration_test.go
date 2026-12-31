//go:build integration

package backup

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup/binrows"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
)

// A MySQL database with BINARY(16) keys, BLOB and LONGBLOB rows with every byte value,
// generated columns, triggers and emoji comes back complete: the same checksum for every
// column of every row, and the same counts.
func TestIntegrationMySQLBinaryRoundTrip(t *testing.T) {
	l := newLiveDB(t, databases.MySQL, []string{"sh", "-c", `mysql -h127.0.0.1 --protocol=tcp -uroot -p"$MYSQL_ROOT_PASSWORD" -e "SELECT 1"`})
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
		return string(out)
	}
	sql(binrows.SQL())
	seeded := sql(binrows.Sum)
	if n := strings.Count(seeded, "\n"); n < binrows.Rows+5 {
		t.Fatalf("%d lines:\n%s", n, seeded)
	}
	l.g.manualBackup()
	sql(binrows.Scribble)
	if sql(binrows.Sum) == seeded {
		t.Fatal("the scribble changed nothing")
	}
	if err := l.restore(); err != nil {
		t.Fatal(err)
	}
	sameRows(t, seeded, sql(binrows.Sum))
	if got := strings.TrimSpace(sql(binrows.Fires)); got != "1\t1" {
		t.Errorf("the triggers after the restore: %q", got)
	}
}

// sameRows names the first lines that differ, not the whole of both.
func sameRows(t *testing.T, want, got string) {
	t.Helper()
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		a, b := "", ""
		if i < len(w) {
			a = w[i]
		}
		if i < len(g) {
			b = g[i]
		}
		if a != b {
			t.Errorf("line %d of %d/%d differs:\nwant %.400s\ngot  %.400s", i, len(w), len(g), a, b)
			return
		}
	}
}
