package backup

import (
	"strings"
	"testing"
)

// Plan 0052, D7: a stopped database is not dumped, and that is recorded, never as a success.
func TestAStoppedDatabaseIsNotDumped(t *testing.T) {
	g := newRig(t)
	g.database("mysql")
	g.target()
	out, err := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.st.W.Exec("UPDATE services SET stopped_at = 'x', stop_job_id = 999999 WHERE name = 'db'"); err != nil {
		t.Fatal(err)
	}
	_ = g.runJob(out.(QueuedOut).Job)
	var state, msg string
	if err := g.st.R.QueryRow("SELECT state, error FROM backups ORDER BY id DESC LIMIT 1").Scan(&state, &msg); err != nil {
		t.Fatal(err)
	}
	if state != "failed" || !strings.Contains(msg, "skipped: the database is stopped") || len(g.ops.runs) != 0 {
		t.Fatalf("%s %q, %d dumps", state, msg, len(g.ops.runs))
	}
}
