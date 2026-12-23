package deploy

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Plan 0039, B1: environments.create and environments.set.

func newShopRig(t *testing.T) *svcRig {
	t.Helper()
	g := newSvcRig(t, func(d *ServiceDeps) { d.Box = testBox(t, 7) })
	open(t, g.r)
	g.create("shop", "web", nil)
	return g
}

func (g *svcRig) environment(project string) [2]string {
	g.t.Helper()
	var env, of string
	if err := g.st.R.QueryRow(`SELECT environment, ifnull(environment_of, '') FROM projects WHERE name = ?`, project).Scan(&env, &of); err != nil {
		g.t.Fatalf("%s: %v", project, err)
	}
	return [2]string{env, of}
}

func (g *svcRig) newEnvironment(in m) (EnvironmentCreateOut, error) {
	g.t.Helper()
	all := m{"project": "shop", "name": "staging", "secrets": "copy"}
	for k, v := range in {
		all[k] = v
	}
	return callAs[EnvironmentCreateOut](g, adminActor(), "environments.create", all)
}

func (g *svcRig) setEnvironment(project, of, name string) (EnvironmentSetOut, error) {
	g.t.Helper()
	return callAs[EnvironmentSetOut](g, adminActor(), "environments.set", m{"project": project, "of": of, "name": name})
}

func refusedWith(t *testing.T, what string, err error, part string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), part) {
		t.Errorf("%s: %v, want %q", what, err, part)
	}
}

func TestEnvironmentCreate(t *testing.T) {
	g := newShopRig(t)
	out, err := g.newEnvironment(nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Project != "shop-staging" || out.Environment != "staging" || out.EnvironmentOf != "shop" || !slices.Equal(out.Services, []string{"shop-staging/web"}) {
		t.Fatalf("%+v", out)
	}
	if g.environment("shop-staging") != [2]string{"staging", "shop"} || g.environment("shop") != [2]string{"production", ""} {
		t.Errorf("%v %v", g.environment("shop-staging"), g.environment("shop"))
	}
	// from picks the environment to copy, by its name; project_name names the new project.
	g.create("shop-staging", "worker", nil)
	out, err = g.newEnvironment(m{"name": "dev", "from": "staging", "project_name": "playground"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Project != "playground" || len(out.Services) != 2 || g.environment("playground") != [2]string{"dev", "shop"} {
		t.Errorf("%+v", out)
	}
}

func TestEnvironmentCreateRefusals(t *testing.T) {
	g := newShopRig(t)
	g.create("other", "web", nil)
	if _, err := g.newEnvironment(nil); err != nil {
		t.Fatal(err)
	}
	projects := countRows(t, g.st, "projects")
	long := strings.Repeat("a", 26)
	g.create(long, "web", nil)
	projects++
	for what, c := range map[string]struct {
		in   m
		want string
	}{
		"production":            {m{"name": "production"}, "production"},
		"preview":               {m{"name": "preview"}, "preview"},
		"a preview's name":      {m{"name": "pr-12"}, "pr-12"},
		"too long a name":       {m{"name": strings.Repeat("a", 21)}, "20"},
		"a bad name":            {m{"name": "Stag ing"}, "name"},
		"no such project":       {m{"project": "nope"}, "no project nope"},
		"of an environment":     {m{"project": "shop-staging", "name": "dev"}, "is itself an environment"},
		"the name is used":      {m{"project_name": "second"}, "already"},
		"the project exists":    {m{"name": "qa", "project_name": "other"}, "already exists"},
		"the project itself":    {m{"name": "qa", "project_name": "shop"}, "itself"},
		"default name too long": {m{"project": long}, "project_name"},
		"no such source":        {m{"name": "qa", "from": "nightly"}, "no nightly environment"},
		"no choice of secrets":  {m{"name": "qa", "secrets": ""}, "secrets"},
	} {
		_, err := g.newEnvironment(c.in)
		refusedWith(t, what, err, c.want)
	}
	if n := countRows(t, g.st, "projects"); n != projects {
		t.Errorf("%d projects after refusals, want %d", n, projects)
	}
	var de *actions.DeniedError
	if _, err := callAs[EnvironmentCreateOut](g, adminTok, "environments.create", m{"project": "shop", "name": "qa", "secrets": "copy"}); !errors.As(err, &de) {
		t.Errorf("an API token made an environment: %v", err)
	}
	if _, err := callAs[EnvironmentSetOut](g, writeTok, "environments.set", m{"project": "other", "of": "shop", "name": "qa"}); !errors.As(err, &de) {
		t.Errorf("a write token adopted a project: %v", err)
	}
}

// With production deleted, staging is left: no new environment, and no second level under it.
func TestEnvironmentsAfterProductionIsGone(t *testing.T) {
	g := newShopRig(t)
	if _, err := g.newEnvironment(nil); err != nil {
		t.Fatal(err)
	}
	gone := func() {
		mustExec(t, g.st, `DELETE FROM services WHERE project_id = (SELECT id FROM projects WHERE name = 'shop')`)
		mustExec(t, g.st, `DELETE FROM projects WHERE name = 'shop'`)
	}
	gone()
	_, err := g.newEnvironment(m{"name": "qa"})
	for _, part := range []string{"shop", "create the project again", "projects.clone", "shop-staging"} {
		refusedWith(t, "production is gone", err, part)
	}
	g.create("other", "web", nil)
	// "shop" must not become an environment of something: shop-staging points at that name.
	_, err = g.setEnvironment("other", "shop", "qa")
	refusedWith(t, "adopt under a missing production", err, "no project shop")
	g.create("shop", "web", nil) // and so it is staging's production again
	_, err = g.setEnvironment("shop", "other", "qa")
	refusedWith(t, "a second level", err, "has environments")
	gone()
	_, err = g.newEnvironment(m{"project": "other", "name": "qa", "project_name": "shop"})
	refusedWith(t, "a second level by create", err, "shop-staging")
}

func TestEnvironmentSetAdoptsAndDetaches(t *testing.T) {
	g := newShopRig(t)
	g.create("shop-old", "web", nil)
	g.create("third", "web", nil)
	out, err := g.setEnvironment("shop-old", "shop", "staging")
	if err != nil {
		t.Fatal(err)
	}
	if out.Environment != "staging" || out.EnvironmentOf != "shop" || !slices.Equal(out.Services, []string{"shop-old/web"}) || !strings.Contains(out.Notice, "next run") || !strings.Contains(out.Notice, "redeploy") {
		t.Errorf("%+v", out)
	}
	if _, err := g.setEnvironment("shop-old", "shop", "staging"); err != nil {
		t.Errorf("the same again: %v", err)
	}
	for what, c := range map[string]struct{ project, of, name, want string }{
		"of an environment":  {"third", "shop-old", "qa", "is itself an environment"},
		"of itself":          {"third", "third", "qa", "itself"},
		"a missing of":       {"third", "nope", "qa", "no project nope"},
		"a used name":        {"third", "shop", "staging", "already"},
		"has environments":   {"shop", "third", "qa", "has environments"},
		"missing project":    {"nope", "shop", "qa", "no project nope"},
		"the name preview":   {"third", "shop", "preview", "preview"},
		"a name without of":  {"third", "", "qa", "of"},
		"an of without name": {"third", "shop", "", "name"},
	} {
		_, err := g.setEnvironment(c.project, c.of, c.name)
		refusedWith(t, what, err, c.want)
	}
	if g.environment("third") != [2]string{"production", ""} {
		t.Error("a refusal changed the project")
	}
	if out, err = g.setEnvironment("shop-old", "", ""); err != nil || out.Environment != "production" || g.environment("shop-old") != [2]string{"production", ""} {
		t.Errorf("detach: %+v %v", out, err)
	}
}

// An environment other than production needs environments/1 on its server; detaching needs nothing
// and works while the server is offline.
func TestEnvironmentsNeedAnAgentThatAcceptsTheName(t *testing.T) {
	g := newShopRig(t)
	mustExec(t, g.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	mustExec(t, g.st, `INSERT INTO projects(name, server_name, created_at) VALUES ('far', 'web1', 'x')`)
	var far int64
	if err := g.st.R.QueryRow(`SELECT id FROM projects WHERE name = 'far'`).Scan(&far); err != nil {
		t.Fatal(err)
	}
	addServiceTo(t, g.st, far, "web")
	gate := ErrAgentTooOld
	g2 := newSvcRig2(g, func() error { return gate }, func(d *ServiceDeps) { d.Box = testBox(t, 7) })
	old := func(what string, err error) {
		t.Helper()
		var ue *actions.UserError
		if !errors.As(err, &ue) || ue.Code != "server_agent_old" || !strings.Contains(err.Error(), "web1") {
			t.Errorf("%s: %v", what, err)
		}
	}
	_, err := g2.newEnvironment(m{"project": "far"})
	old("create", err)
	_, err = g2.setEnvironment("far", "shop", "staging")
	old("set", err)
	if countRows(t, g.st, "projects") != 2 || g.environment("far") != [2]string{"production", ""} {
		t.Error("a refusal wrote something")
	}
	gate = nil
	if _, err := g2.setEnvironment("far", "shop", "staging"); err != nil {
		t.Fatal(err)
	}
	gate = ErrServerDisconnected
	if _, err := g2.setEnvironment("far", "", ""); err != nil || g.environment("far") != [2]string{"production", ""} {
		t.Errorf("detach while offline: %v", err)
	}
}

func TestANewEnvironmentAlertsProductionsChannels(t *testing.T) {
	g := newShopRig(t)
	var shop int64
	if err := g.st.R.QueryRow(`SELECT id FROM projects WHERE name = 'shop'`).Scan(&shop); err != nil {
		t.Fatal(err)
	}
	channel := func(name string, projects any) {
		mustExec(t, g.st, `INSERT INTO notify_channels(name, kind, enabled, config_json, projects_json, created_at, updated_at) VALUES (?, 'webhook', 1, '{}', ?, 1, 1)`, name, projects)
	}
	raw, _ := json.Marshal([]int64{shop})
	channel("shop-team", string(raw))
	channel("others", `[999]`)
	channel("all", nil)
	out, err := g.newEnvironment(nil)
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	g.st.R.QueryRow(`SELECT id FROM projects WHERE name = 'shop-staging'`).Scan(&id)
	list := func(name string) string {
		var s string
		g.st.R.QueryRow(`SELECT ifnull(projects_json, 'all') FROM notify_channels WHERE name = ?`, name).Scan(&s)
		return s
	}
	want, _ := json.Marshal([]int64{shop, id})
	if list("shop-team") != string(want) || list("others") != `[999]` || list("all") != "all" {
		t.Errorf("%s, %s, %s", list("shop-team"), list("others"), list("all"))
	}
	if notes, _ := json.Marshal(out.Notes); !strings.Contains(string(notes), "shop-team") || strings.Contains(string(notes), "others") {
		t.Errorf("the answer does not name the channel: %s", notes)
	}
}
