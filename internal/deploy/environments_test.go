package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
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
	// A client that lost the answer and asks again is told again: the apps still run with the old SD_ENV.
	if again, err := g.setEnvironment("shop-old", "shop", "staging"); err != nil || !strings.Contains(again.Notice, "redeploy") {
		t.Errorf("the same again: %+v %v", again, err)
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
	channel("off", string(raw))
	mustExec(t, g.st, `UPDATE notify_channels SET enabled = 0 WHERE name = 'off'`)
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
	// A channel that is switched off lists the environment, and is not said to alert.
	if notes, _ := json.Marshal(out.Notes); list("off") != string(want) || !strings.Contains(string(notes), "alert channel off is switched off") || strings.Contains(string(notes), "off also gets") {
		t.Errorf("%s: %s", list("off"), notes)
	}
	// notify.set tells a concurrent change by this.
	var updated int64
	g.st.R.QueryRow(`SELECT updated_at FROM notify_channels WHERE name = 'shop-team'`).Scan(&updated)
	if updated <= 1 {
		t.Errorf("updated_at %d", updated)
	}
}

func TestANewEnvironmentWithOnlyASwitchedOffChannelSaysNoChannelCoversIt(t *testing.T) {
	g := newShopRig(t)
	var shop int64
	g.st.R.QueryRow(`SELECT id FROM projects WHERE name = 'shop'`).Scan(&shop)
	mustExec(t, g.st, `INSERT INTO notify_channels(name, kind, enabled, config_json, projects_json, created_at, updated_at) VALUES ('off', 'webhook', 0, '{}', ?, 1, 1), ('others', 'webhook', 1, '{}', '[999]', 1, 1)`, fmt.Sprintf("[%d]", shop))
	out, err := g.newEnvironment(nil)
	if err != nil {
		t.Fatal(err)
	}
	if notes, _ := json.Marshal(out.Notes); !strings.Contains(string(notes), "no alert channel covers") {
		t.Errorf("%s", notes)
	}
}

// Plan 0047 F1: a channel that names apps is not one for every alert, so none hears of the
// new environment.
func TestANewEnvironmentWithOnlyAChannelForAnAppSaysNoChannelCoversIt(t *testing.T) {
	g := newShopRig(t)
	mustExec(t, g.st, `INSERT INTO notify_channels(name, kind, enabled, config_json, services_json, created_at, updated_at) VALUES ('app', 'webhook', 1, '{}', '[999]', 1, 1)`)
	out, err := g.newEnvironment(nil)
	if err != nil {
		t.Fatal(err)
	}
	if notes, _ := json.Marshal(out.Notes); !strings.Contains(string(notes), "no alert channel covers") {
		t.Errorf("%s", notes)
	}
}

// ---- B3: get, diff, delete ----

// threeEnvironments is shop with staging and dev; production's web is live.
func threeEnvironments(t *testing.T) *cfgRig {
	t.Helper()
	c := newCfgRig(t) // project p, service web
	if _, err := c.invoke(adminActor(), "services.env_set", m{"service": "p/web", "base_version": 0, "vars": []m{
		{"name": "MODE", "value": "value-SENTINEL-plain"}, {"name": "MAIL_KEY", "value": "value-SENTINEL-secret", "secret": true}}}); err != nil {
		t.Fatal(err)
	}
	c.mustSetFilesAs(adminActor(), plain("/etc/a", "value-SENTINEL-file"), secret("/etc/key", "value-SENTINEL-hidden"))
	c.fixture(1, snapWith(func(s *Snapshot) { s.Commit = strings.Repeat("a", 40) }), true)
	for _, name := range []string{"staging", "dev"} {
		if _, err := c.invoke(adminActor(), "environments.create", m{"project": "p", "name": name, "secrets": "copy"}); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func TestEnvironmentsGet(t *testing.T) {
	c := threeEnvironments(t)
	for _, asked := range []string{"p", "p-staging"} {
		out, err := c.invoke(readTok, "environments.get", m{"project": asked})
		if err != nil {
			t.Fatal(err)
		}
		got := out.(EnvironmentsGetOut)
		var names []string
		for _, e := range got.Environments {
			names = append(names, e.Environment+"="+e.Project)
		}
		if got.Project != "p" || got.ProductionMissing || !slices.Equal(names, []string{"production=p", "dev=p-dev", "staging=p-staging"}) {
			t.Fatalf("%s: %+v", asked, got)
		}
		web := got.Environments[0].Services[0]
		if web.Name != "web" || web.Image != "nginx:1" || web.Commit != strings.Repeat("a", 40) || web.Deploy == nil || *web.Deploy != 1 || web.State == "" || got.Environments[0].Server != "local" {
			t.Errorf("%+v", web)
		}
		if s := got.Environments[2].Services[0]; s.Deploy != nil || s.Commit != "" {
			t.Errorf("staging was never deployed: %+v", s)
		}
	}
	mustExec(t, c.st, `UPDATE projects SET environment_of = 'gone' WHERE environment_of = 'p'`)
	out, err := c.invoke(readTok, "environments.get", m{"project": "gone"})
	if got, _ := out.(EnvironmentsGetOut); err != nil || !got.ProductionMissing || len(got.Environments) != 2 {
		t.Errorf("%+v %v", out, err)
	}
	if _, err := c.invoke(readTok, "environments.get", m{"project": "nope"}); !errors.Is(err, actions.ErrNotFound) {
		t.Errorf("%v", err)
	}
}

func TestEnvironmentsDiffNamesAndNeverAValue(t *testing.T) {
	c := threeEnvironments(t)
	mustExec(t, c.st, `UPDATE services SET env_version_id = NULL WHERE project_id = (SELECT id FROM projects WHERE name = 'p-staging')`)
	mustExec(t, c.st, `UPDATE services SET file_version_id = NULL WHERE project_id = (SELECT id FROM projects WHERE name = 'p-staging')`)
	var staging int64
	c.st.R.QueryRow(`SELECT id FROM projects WHERE name = 'p-staging'`).Scan(&staging)
	addServiceTo(t, c.st, staging, "worker")
	var de *actions.DeniedError
	if _, err := c.invoke(readTok, "environments.diff", m{"from": "p", "to": "p-staging"}); !errors.As(err, &de) {
		t.Errorf("a read token: %v", err)
	}
	out, err := c.invoke(writeTok, "environments.diff", m{"from": "p-staging", "to": "p"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "SENTINEL") {
		t.Errorf("a value was returned: %s", raw)
	}
	want := `{"from":"p-staging","to":"p","services_only_in_from":["worker"],"services_only_in_to":[],"services":[{"name":"web","variables_only_in_from":[],"variables_only_in_to":["MAIL_KEY","MODE"],"files_only_in_from":[],"files_only_in_to":["/etc/a","/etc/key"]}]}`
	if string(raw) != want {
		t.Errorf("%s", raw)
	}
	if _, err := c.invoke(writeTok, "environments.diff", m{"from": "nope", "to": "p"}); !errors.Is(err, actions.ErrNotFound) {
		t.Errorf("%v", err)
	}
}

func (c *cfgRig) deleteEnvironment(a actions.Actor, project, confirm string, services ...string) (EnvironmentDeleteOut, error) {
	c.t.Helper()
	raw, _ := json.Marshal(m{"project": project, "services": services})
	res, err := c.reg.Invoke(context.Background(), a, "environments.delete", raw, actions.Options{Confirm: confirm})
	out, _ := res.Out.(EnvironmentDeleteOut)
	return out, err
}

func queuedServices(out EnvironmentDeleteOut) (refs []string) {
	for _, q := range out.Queued {
		refs = append(refs, q.Service)
	}
	return refs
}

func TestEnvironmentDelete(t *testing.T) {
	c := threeEnvironments(t)
	var staging int64
	c.st.R.QueryRow(`SELECT id FROM projects WHERE name = 'p-staging'`).Scan(&staging)
	db := addServiceTo(t, c.st, staging, "a-db")
	mustExec(t, c.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'redis', '', '', 'x')`, db)
	jobsNow := func() int { return countRows(t, c.st, "jobs") }
	before := jobsNow()
	all := []string{"a-db", "web"}
	refused := func(what, part string, a actions.Actor, project, confirm string, services ...string) {
		t.Helper()
		_, err := c.deleteEnvironment(a, project, confirm, services...)
		refusedWith(t, what, err, part)
		if n := jobsNow(); n != before {
			t.Errorf("%s: %d jobs were queued", what, n-before)
		}
	}
	refused("production", "production", adminActor(), "p", "p", "web")
	refused("an unseen service", "a-db", adminActor(), "p-staging", "p-staging", "web")
	refused("no confirmation", "", adminActor(), "p-staging", "", all...)
	refused("the wrong confirmation", "", adminActor(), "p-staging", "p", all...)
	refused("a token", "", adminTok, "p-staging", "p-staging", all...)
	refused("no such project", "nope", adminActor(), "nope", "nope", all...)

	out, err := c.deleteEnvironment(adminActor(), "p-staging", "p-staging", all...)
	if err != nil || !slices.Equal(queuedServices(out), []string{"p-staging/web", "p-staging/a-db"}) {
		t.Fatalf("the database is deleted last: %+v %v", out, err)
	}
	// Pressed again while both are pending: nothing more, and no error.
	before = jobsNow()
	out, err = c.deleteEnvironment(adminActor(), "p-staging", "p-staging", all...)
	if err != nil || len(out.Queued) != 0 || jobsNow() != before {
		t.Errorf("again: %+v %v, %d more jobs", out, err, jobsNow()-before)
	}
	// One is gone, one delete ended without removing its service: only that one is queued.
	mustExec(t, c.st, `DELETE FROM services WHERE project_id = ? AND name = 'web'`, staging)
	mustExec(t, c.st, `UPDATE jobs SET state = 'failed' WHERE kind = 'service_delete'`)
	out, err = c.deleteEnvironment(adminActor(), "p-staging", "p-staging", all...)
	if err != nil || !slices.Equal(queuedServices(out), []string{"p-staging/a-db"}) {
		t.Errorf("after one is gone: %+v %v", out, err)
	}
}

// beforeDelete runs f before each delete is queued.
type beforeDelete struct {
	DeployQueue
	f func()
}

func (q beforeDelete) EnqueueDelete(ctx context.Context, n jobs.NewDelete) (jobs.Deleted, error) {
	q.f()
	return q.DeployQueue.EnqueueDelete(ctx, n)
}

// Each service's enqueue checks again that this is still not production.
func TestEnvironmentDeleteStopsWhenItBecomesProduction(t *testing.T) {
	var flip func()
	g := newSvcRig(t, withJobs, func(d *ServiceDeps) { d.Box, d.Jobs = testBox(t, 7), beforeDelete{d.Jobs, func() { flip() }} })
	open(t, g.r)
	g.create("shop", "web", nil)
	g.create("shop", "worker", nil)
	if _, err := g.newEnvironment(nil); err != nil {
		t.Fatal(err)
	}
	n := 0
	flip = func() {
		if n++; n == 2 {
			mustExec(t, g.st, `UPDATE projects SET environment = 'production', environment_of = NULL WHERE name = 'shop-staging'`)
		}
	}
	raw := []byte(`{"project":"shop-staging","services":["web","worker"]}`)
	_, err := g.reg.Invoke(context.Background(), adminActor(), "environments.delete", raw, actions.Options{Confirm: "shop-staging"})
	refusedWith(t, "it became production", err, "production")
	refusedWith(t, "what was queued is said", err, "shop-staging/web")
	if err != nil && strings.Contains(err.Error(), "Delete again") {
		t.Errorf("there is nothing more to delete of production: %v", err)
	}
	var queued int
	g.st.R.QueryRow(`SELECT COUNT(*) FROM jobs WHERE kind = 'service_delete'`).Scan(&queued)
	if queued != 1 {
		t.Errorf("%d deletes were queued", queued)
	}
}

func TestEnvironmentDeleteOnARevokedServer(t *testing.T) {
	g := newShopRig(t)
	mustExec(t, g.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	mustExec(t, g.st, `INSERT INTO projects(name, server_name, environment, environment_of, created_at) VALUES ('far', 'web1', 'staging', 'shop', 'x')`)
	var far int64
	g.st.R.QueryRow(`SELECT id FROM projects WHERE name = 'far'`).Scan(&far)
	addServiceTo(t, g.st, far, "web")
	g2 := newSvcRig2(g, func() error { return ErrServerRevoked })
	raw := []byte(`{"project":"far","services":["web"]}`)
	_, err := g2.reg.Invoke(context.Background(), adminActor(), "environments.delete", raw, actions.Options{Confirm: "far"})
	refusedWith(t, "revoked", err, "forget")
}

// revokedSecond refuses the second delete as a revoked server does.
type revokedSecond struct {
	DeployQueue
	n *int
}

func (q revokedSecond) EnqueueDelete(ctx context.Context, n jobs.NewDelete) (jobs.Deleted, error) {
	if *q.n++; *q.n == 2 {
		return jobs.Deleted{}, ErrServerRevoked
	}
	return q.DeployQueue.EnqueueDelete(ctx, n)
}

func TestEnvironmentDeleteSaysWhatWasQueuedBeforeTheServerWasRevoked(t *testing.T) {
	n := 0
	g := newSvcRig(t, withJobs, func(d *ServiceDeps) { d.Box, d.Jobs = testBox(t, 7), revokedSecond{d.Jobs, &n} })
	open(t, g.r)
	g.create("shop", "web", nil)
	g.create("shop", "worker", nil)
	if _, err := g.newEnvironment(nil); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"project":"shop-staging","services":["web","worker"]}`)
	_, err := g.reg.Invoke(context.Background(), adminActor(), "environments.delete", raw, actions.Options{Confirm: "shop-staging"})
	refusedWith(t, "revoked", err, "forget")
	refusedWith(t, "what was queued is said", err, "shop-staging/web")
}

// Plan 0041 41-F: keep_dns reaches every service's delete, as services.delete stores it.
func TestEnvironmentDeleteKeepsDNSWhenAsked(t *testing.T) {
	for _, keep := range []bool{false, true} {
		c := threeEnvironments(t)
		raw, _ := json.Marshal(EnvironmentDeleteIn{Project: "p-staging", Services: []string{"web"}, KeepDNS: keep})
		if _, err := c.reg.Invoke(context.Background(), adminActor(), "environments.delete", raw, actions.Options{Confirm: "p-staging"}); err != nil {
			t.Fatal(err)
		}
		var kept int
		c.st.R.QueryRow(`SELECT COUNT(*) FROM meta WHERE key LIKE 'dns_keep%' AND value = '1'`).Scan(&kept)
		if want := map[bool]int{false: 0, true: 1}[keep]; countRows(t, c.st, "jobs") == 0 || kept != want {
			t.Errorf("keep %t: %d keep their records", keep, kept)
		}
	}
}
