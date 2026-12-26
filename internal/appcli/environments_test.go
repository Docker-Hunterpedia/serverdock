package appcli

import (
	"strings"
	"testing"
)

func TestEnvs(t *testing.T) {
	p := newPanel(t).on("environments.get", m{"project": "shop", "production_missing": false, "environments": []m{
		{"project": "shop", "environment": "production", "server": "local", "services": []m{{"name": "web", "image": "nginx:2", "deploy": 4, "state": "running", "commit": "abcdef0123456789"}}},
		{"project": "shop-staging", "environment": "staging", "server": "local", "services": []m{{"name": "web", "image": "nginx:3", "deploy": nil, "state": "not_deployed"}}},
	}})
	r := signedIn(t, p)
	r.does(t, exitOK, "shop-staging/web", "", "envs", "shop")
	for _, part := range []string{"ENVIRONMENT", "production", "staging", "shop/web", "#4", "abcdef012345", "not_deployed", "nginx:3"} {
		if !strings.Contains(r.stdout.String(), part) {
			t.Errorf("no %q in %s", part, r.stdout.String())
		}
	}
	if _, body := p.calls("environments.get"); body != `{"project":"shop"}` {
		t.Errorf("%s", body)
	}
	p.on("environments.get", m{"project": "shop", "production_missing": true, "environments": []m{}})
	r.does(t, exitOK, "production project shop was deleted", "", "envs", "shop")
	r.does(t, exitUsage, "", "help", "envs")
}

func TestPromoteGoesToProductionByDefault(t *testing.T) {
	projects := m{"projects": []m{
		{"name": "shop", "environment": "production", "environment_of": ""},
		{"name": "shop-staging", "environment": "staging", "environment_of": "shop"},
		{"name": "lone", "environment": "qa", "environment_of": "gone"},
	}}
	p := newPanel(t).on("projects.list", projects).
		on("services.promote", m{"service": "shop/web", "deploy": 7, "job": 1, "status": "queued", "image": "nginx:3", "notice": "The next build of shop/web replaces this version."}).
		on("deploys.get", m{"deploy": m{"status": "succeeded"}})
	r := signedIn(t, p)
	r.does(t, exitOK, "Deploy #7 of shop/web is live.", "shop-staging/web to shop/web", "promote", "shop-staging/web")
	if _, body := p.calls("services.promote"); body != `{"from":"shop-staging/web","to":"shop/web"}` {
		t.Errorf("%s", body)
	}
	if !strings.Contains(r.stderr.String(), "next build") {
		t.Errorf("the notice is missing: %s", r.stderr.String())
	}
	r.does(t, exitOK, "queued", "", "promote", "shop/web", "--to", "other/web", "--no-wait")
	if _, body := p.calls("services.promote"); body != `{"from":"shop/web","to":"other/web"}` {
		t.Errorf("%s", body)
	}
	n, _ := p.calls("services.promote")
	r.does(t, exitUsage, "", "--to", "promote", "shop/web")
	r.does(t, exitFailed, "", "gone was deleted", "promote", "lone/web")
	r.does(t, exitFailed, "", "no project nope", "promote", "nope/web")
	r.does(t, exitUsage, "", "PROJECT/NAME", "promote", "web")
	if got, _ := p.calls("services.promote"); got != n {
		t.Errorf("a refused command line promoted: %d calls", got-n)
	}
}

// The command has no flag to acknowledge another program: it says which command does.
func TestPromoteOfAnotherProgramPointsToCall(t *testing.T) {
	p := newPanel(t).on("services.promote", refuse{409, "other_image", "promoting it may replace the program. It would be deploy #7 of lab/web (nginx:1). Send ack_other_image with deploy 7 to go on"})
	r := signedIn(t, p)
	r.does(t, exitFailed, "", `call services.promote '{"from":"lab/web","to":"shop/web","deploy":7,"ack_other_image":true}'`, "promote", "lab/web", "--to", "shop/web")
}
