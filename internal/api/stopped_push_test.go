package api

import (
	"strings"
	"testing"
)

// Plan 0052, D7: a real CI delivery to a stopped service is refused, queues nothing, and
// leaves the note that the service's page shows.
func TestACIDeliveryToAStoppedServiceIsRefusedAndNoted(t *testing.T) {
	g := newCIRig(t)
	g.exec(`UPDATE services SET stopped_at = 'x', stop_job_id = 999999 WHERE id = 1`)
	out, err := g.run("9001", ciRepo+"@"+digestA)
	if err == nil || !strings.Contains(out, "refused the deploy") {
		t.Fatalf("%v: %s", err, out)
	}
	if n := g.count(`SELECT (SELECT COUNT(*) FROM deploys) + (SELECT COUNT(*) FROM jobs)`); n != 0 {
		t.Errorf("%d deploys and jobs", n)
	}
	if n := g.count(`SELECT refused_push_stopped FROM services WHERE id = 1 AND refused_push_at IS NOT NULL`); n != 1 {
		t.Error("the push is not noted")
	}
}
