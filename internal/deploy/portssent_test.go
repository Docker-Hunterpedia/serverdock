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

// Plan 0051: a delete (of a project too: one per service) takes the public port with the
// service's rows, and the firewall is told, so it is not left open.
func TestPortsSentAfterADelete(t *testing.T) {
	g := newDomRig(t)
	told := 0
	g.routes.PortsSent = func() { told++ }
	g.routes.ports.told = true
	if err := g.routes.ApplyRoutes(context.Background(), func() error {
		mustExec(t, g.st, `UPDATE services SET public_port = 9000, container_port = 8080 WHERE id = ?`, g.svc)
		return nil
	}); err != nil || told != 1 {
		t.Fatal("opened", told, err)
	}
	if err := g.routes.DeleteRoutes(context.Background(), g.svc, func() error {
		mustExec(t, g.st, `DELETE FROM services WHERE id = ?`, g.svc)
		return nil
	}); err != nil || told != 2 {
		t.Fatal("deleted", told, err)
	}
}
