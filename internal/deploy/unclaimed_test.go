package deploy

import (
	"strings"
	"testing"
)

// Security S6: the mark is judged inside the transaction that would open the app, whatever
// the guard of the actions saw a moment before. No guard is set here.
func TestAnUnclaimedProjectIsShutInsideTheTransaction(t *testing.T) {
	g := newSiteRig(t)
	g.must(adminTok, "services.set_login", m{"service": "p/web", "username": "ana", "password": "correct-horse-9"})
	g.must(adminTok, "services.set_login", m{"service": "p/web", "username": "ben", "password": "correct-horse-9"})
	mustExec(t, g.st, `INSERT INTO compose_stacks(project_id, source, template, template_version, account, applied_at)
		SELECT project_id, 'template', 'x', '1', 'unclaimed', '2026-01-01T00:00:00Z' FROM services WHERE id = ?`, g.svc)
	refused := func(name string, in any) {
		t.Helper()
		if _, err := g.invoke(adminTok, name, in); err == nil || !strings.Contains(err.Error(), "not claimed") {
			t.Errorf("%s: %v", name, err)
		}
	}
	g.must(adminTok, "services.remove_login", m{"service": "p/web", "username": "ben"})
	refused("services.remove_login", m{"service": "p/web", "username": "ana", "open_site": true})
	// The second service has no login.
	mustExec(t, g.st, `UPDATE services SET container_port = 80, public_port = NULL WHERE id = ?`, g.svc2)
	refused("domains.add", m{"service": "p/api", "name": "api.example.org"})
	refused("domains.move", m{"service": "p/api", "name": "www.example.org"})
	refused("services.set_public_port", m{"service": "p/api", "public_port": 18099})
	refused("services.create", m{"project": "p", "name": "more", "image_ref": "nginx:1.27", "container_port": 80, "domain": "more.example.org"})
	refused("services.create", m{"project": "p", "name": "more", "image_ref": "nginx:1.27", "container_port": 80, "public_port": 18098})
	// What opens nothing goes on, and so does everything behind the login.
	g.must(adminTok, "services.create", m{"project": "p", "name": "more", "image_ref": "nginx:1.27"})
	g.must(adminTok, "domains.add", m{"service": "p/web", "name": "third.example.org"})
}
