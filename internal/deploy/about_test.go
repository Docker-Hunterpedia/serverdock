package deploy

import (
	"context"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Plan 0051 D13: the labels of a project are the production row's, their text is plain, and the
// description is in projects.links alone: not in the list and not in the audit log.
func TestProjectAbout(t *testing.T) {
	e := newEnvRig(t)
	mustExec(t, e.st, `INSERT INTO projects(name, created_at, environment, environment_of) VALUES ('p-staging', 'x', 'staging', 'p')`)
	admin := seedSession(t, e.svcRig, "aboutsession")
	set := func(in m) error {
		_, err := callAs[AboutSetOut](e.svcRig, admin, "projects.about_set", in)
		return err
	}
	if err := set(m{"project": "p", "title": "The shop", "description": "canary-description"}); err != nil {
		t.Fatal(err)
	}
	for _, p := range must[ProjectsOut](e.svcRig, "projects.list", m{}).Projects {
		if p.Title != "The shop" {
			t.Errorf("%s: title %q", p.Name, p.Title)
		}
	}
	links := must[ProjectLinksOut](e.svcRig, "projects.links", m{"project": "p-staging"})
	if links.Title != "The shop" || links.Description != "canary-description" {
		t.Errorf("%+v", links)
	}
	var leaked int
	if err := e.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE instr(args_json || error, 'canary-description') > 0`).Scan(&leaked); err != nil || leaked != 0 {
		t.Errorf("%d audit rows hold the description (%v)", leaked, err)
	}
	for _, bad := range []m{
		{"project": "p", "title": strings.Repeat("t", 61)},
		{"project": "p", "description": strings.Repeat("d", 501)},
		{"project": "p", "title": "a\nb"},
		{"project": "p", "title": "abc‮gpj.exe"},
		{"project": "p-staging", "title": "other"},
		{"project": "nope", "title": "other"},
	} {
		if err := set(bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	if _, err := callAs[AboutSetOut](e.svcRig, writeTok, "projects.about_set", m{"project": "p"}); err == nil {
		t.Error("a write token set the title")
	}
}

// An empty environment is a row on production's server: every list shows it, and it goes when
// it is deleted.
func TestEmptyEnvironment(t *testing.T) {
	g := newSvcRig(t)
	open(t, g.r)
	RegisterEnvActions(g.reg, EnvDeps{DB: g.st, Box: testBox(t, 7), Now: g.clk.Now})
	g.create("p", "web", nil)
	admin := seedSession(t, g, "emptysession")
	out, err := callAs[EnvironmentCreateOut](g, admin, "environments.create", m{"project": "p", "name": "staging", "empty": true})
	if err != nil || out.Project != "p-staging" || len(out.Services) != 0 {
		t.Fatalf("%+v %v", out, err)
	}
	for _, bad := range []m{
		{"project": "p", "name": "test", "empty": true, "secrets": "copy"},
		{"project": "p", "name": "staging", "empty": true},
		{"project": "nope", "name": "test", "empty": true},
	} {
		if _, err := callAs[EnvironmentCreateOut](g, admin, "environments.create", bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	got := must[EnvironmentsGetOut](g, "environments.get", m{"project": "p-staging"})
	if got.Project != "p" || len(got.Environments) != 2 || got.Environments[1].Project != "p-staging" || len(got.Environments[1].Services) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestEmptyEnvironmentIsDeleted(t *testing.T) {
	g := newDeployRig(t)
	g.create("p", "web", m{"container_port": 80})
	admin := seedSession(t, g, "emptysession")
	if _, err := callAs[EnvironmentCreateOut](g, admin, "environments.create", m{"project": "p", "name": "staging", "empty": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.reg.Invoke(context.Background(), admin, "environments.delete", []byte(`{"project":"p-staging","services":[]}`), actions.Options{Confirm: "p-staging"}); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := g.st.R.QueryRow(`SELECT count(*) FROM projects WHERE name = 'p-staging'`).Scan(&left); err != nil || left != 0 {
		t.Fatal(left, err)
	}
}
