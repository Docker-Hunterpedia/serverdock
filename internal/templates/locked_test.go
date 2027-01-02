package templates

import (
	"fmt"
	"strings"
	"testing"
)

func (g *rig) locked(name string) {
	g.t.Helper()
	if _, err := g.st.W.Exec("UPDATE services SET locked_at = 'x', lock_reason = 'r' WHERE name = ?", name); err != nil {
		g.t.Fatal(err)
	}
}

// Plan 0074, D2: a sign-up that cannot be closed, because the app is locked, is not reported
// closed, and nothing is changed or queued.
func TestClaimedOfALockedAppClosesNothing(t *testing.T) {
	g := newRig(t)
	g.must("templates.install", m{"template": "vaultwarden", "project": "vw", "domain": "vault.example.com", "login_user": "owner", "login_password": login})
	g.ran("vw")
	g.locked("vaultwarden")
	env := fmt.Sprint(g.secrets("vw/vaultwarden"))
	deploys := g.count("SELECT COUNT(*) FROM deploys")
	g.refused("templates.claimed", m{"project": "vw", "address": "vault.example.com"}, "is locked, so sign-up cannot be closed")
	if got := g.account("vw"); got != "unclaimed" {
		t.Error(got)
	}
	if fmt.Sprint(g.secrets("vw/vaultwarden")) != env || g.count("SELECT COUNT(*) FROM deploys") != deploys {
		t.Error("something was changed")
	}
}

// An update saves the new version for a locked app, deploys nothing for it and says so.
func TestUpdateLeavesALockedAppAsItIs(t *testing.T) {
	g := newRig(t)
	g.session()
	g.files.FS = edited(t, [3]string{"umami/compose.yaml", "umami:3.5.1", "umami:3.4.1"}, [3]string{"umami/template.toml", `version  = "2"`, `version  = "1"`},
		[3]string{"umami/template.toml", `umami = "3.4.1"`, `umami = "3.5.1"`})
	g.must("templates.install", m{"template": "umami", "project": "stats"})
	g.files.FS = folders(t)
	g.claim("stats", "umami")
	g.locked("umami")
	const count = "SELECT COUNT(*) FROM deploys d JOIN services s ON s.id = d.service_id WHERE s.name = 'umami'"
	before := g.count(count)
	check := g.must("templates.update_check", m{"project": "stats"}).(UpdateCheckOut)
	out := g.must("templates.update", m{"project": "stats", "digest": check.Digest, "deploy": true}).(UpdateOut)
	var said bool
	for _, s := range out.Services {
		if s.Service == "stats/umami" {
			said = s.Job == 0 && strings.Contains(s.Note, "locked")
		}
	}
	if !said || g.count(count) != before {
		t.Fatalf("%+v", out)
	}
}
