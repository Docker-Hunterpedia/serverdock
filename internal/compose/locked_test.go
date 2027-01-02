package compose

import (
	"strings"
	"testing"
)

// Plan 0074, D2: compose.deploy saves a locked service's settings, deploys nothing for it and
// says so.
func TestComposeDeployLeavesALockedServiceAsItIs(t *testing.T) {
	g := newRig(t)
	in := map[string]any{"project": "shop", "file": stackFile, "variables": []any{pw}, "deploy": true}
	if _, err := g.call(admin(), "compose.deploy", in); err != nil {
		t.Fatal(err)
	}
	if _, err := g.st.W.Exec("UPDATE services SET locked_at = 'x', lock_reason = 'r' WHERE name = 'cache'"); err != nil {
		t.Fatal(err)
	}
	in["file"] = strings.Replace(stackFile, "redis:7.4.5-alpine", "redis:7.4.6-alpine", 1)
	chk, err := g.call(admin(), "compose.check", in)
	if err != nil {
		t.Fatal(err)
	}
	in["digest"] = chk.(CheckOut).Digest
	var before, after int
	count := "SELECT COUNT(*) FROM deploys d JOIN services s ON s.id = d.service_id WHERE s.name = 'cache'"
	if err := g.st.R.QueryRow(count).Scan(&before); err != nil {
		t.Fatal(err)
	}
	out, err := g.call(admin(), "compose.deploy", in)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, s := range out.(DeployOut).Services {
		if s.Service == "shop/cache" {
			found = s.Job == 0 && s.Note == noteLocked
		}
	}
	var image string
	if err := g.st.R.QueryRow(count).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if err := g.st.R.QueryRow("SELECT image_ref FROM services WHERE name = 'cache'").Scan(&image); err != nil {
		t.Fatal(err)
	}
	if !found || after != before || image != "redis:7.4.6-alpine" {
		t.Fatalf("found %v, deploys %d to %d, image %s", found, before, after, image)
	}
}
