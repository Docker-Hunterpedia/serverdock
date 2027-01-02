package databases

import (
	"strings"
	"testing"
)

// Plan 0074, D2: new settings for a locked pooler are saved, it is not deployed, and the answer
// says so.
func TestALockedPoolerIsSavedAndNotDeployed(t *testing.T) {
	g := newPoolRig(t)
	g.set(t, map[string]any{"service": "shop/db"})
	g.exec(t, "UPDATE services SET locked_at = 'x', lock_reason = 'r' WHERE name = ?", "db-pool")
	const count = "SELECT COUNT(*) FROM deploys d JOIN services s ON s.id = d.service_id WHERE s.name = 'db-pool'"
	var before, after int
	if err := g.st.R.QueryRow(count).Scan(&before); err != nil {
		t.Fatal(err)
	}
	out, err := g.call(admin(), "databases.pooler_set", map[string]any{"service": "shop/db", "pool_size": 25})
	if err != nil {
		t.Fatal(err)
	}
	res := out.(PoolerSetOut)
	if err := g.st.R.QueryRow(count).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if res.Job != 0 || after != before || res.Pooler.PoolSize != 25 || !strings.Contains(res.Notice, "locked") {
		t.Fatalf("%d to %d: %+v", before, after, res)
	}
}
