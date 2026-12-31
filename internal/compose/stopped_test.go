package compose

import (
	"strings"
	"testing"
)

// Plan 0052, D7: compose.deploy saves a stopped service's settings, leaves it stopped and
// says so.
func TestComposeDeployLeavesAStoppedServiceStopped(t *testing.T) {
	g := newRig(t)
	in := map[string]any{"project": "shop", "file": stackFile, "variables": []any{pw}, "deploy": true}
	if _, err := g.call(admin(), "compose.deploy", in); err != nil {
		t.Fatal(err)
	}
	if _, err := g.st.W.Exec("UPDATE services SET stopped_at = 'x', stop_job_id = 999999, stopped_by_kind = 'user', stopped_by_id = '1', stopped_by_admin = 1 WHERE name = ?", "cache"); err != nil {
		t.Fatal(err)
	}
	in["file"] = strings.Replace(stackFile, "redis:7.4.5-alpine", "redis:7.4.6-alpine", 1)
	chk, err := g.call(admin(), "compose.check", in)
	if err != nil {
		t.Fatal(err)
	}
	in["digest"] = chk.(CheckOut).Digest
	var before int
	count := "SELECT COUNT(*) FROM deploys d JOIN services s ON s.id = d.service_id WHERE s.name = 'cache'"
	if err := g.st.R.QueryRow(count).Scan(&before); err != nil {
		t.Fatal(err)
	}
	out, err := g.call(admin(), "compose.deploy", in)
	if err != nil {
		t.Fatal(err)
	}
	do := out.(DeployOut)
	var found bool
	for _, s := range do.Services {
		if s.Service != "shop/cache" {
			continue
		}
		found = true
		if s.Job != 0 || s.Note != noteStopped {
			t.Errorf("%+v", s)
		}
	}
	var after int
	var image string
	if err := g.st.R.QueryRow(count).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if err := g.st.R.QueryRow("SELECT image_ref FROM services WHERE name = 'cache'").Scan(&image); err != nil {
		t.Fatal(err)
	}
	if !found || after != before || image != "redis:7.4.6-alpine" || !strings.Contains(do.Notice, "Not every service") {
		t.Fatalf("found %v, deploys %d to %d, image %s, %q", found, before, after, image, do.Notice)
	}
}
