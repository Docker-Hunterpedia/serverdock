package deploy

import (
	"context"
	"testing"
)

// With domains, as every normal install runs, an app's public HTTP port that opens or closes
// is told too (plan 0050 D2).
func TestPortsSentAfterAPublicPortWithDomains(t *testing.T) {
	g := newDomRig(t)
	told := 0
	g.routes.PortsSent = func() { told++ }
	g.routes.ports.told = true
	apply := func(query string) {
		t.Helper()
		if err := g.routes.ApplyRoutes(context.Background(), func() error {
			mustExec(t, g.st, query, g.svc)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	apply(`UPDATE services SET public_port = 9000, container_port = 8080 WHERE id = ?`)
	if told != 1 {
		t.Fatalf("opened: told %d times", told)
	}
	apply(`UPDATE services SET public_port = NULL WHERE id = ?`)
	if told != 2 {
		t.Fatalf("closed: told %d times", told)
	}
}
