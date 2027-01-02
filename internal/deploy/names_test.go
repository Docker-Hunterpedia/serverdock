package deploy

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Plan 0039 C: whose name is shown, and to whom.
func TestActivityNamesOtherPeople(t *testing.T) {
	g := newActRig(t)
	g.st.W.Exec(`INSERT INTO users(id, username, scope, created_at) VALUES (1, 'alice', 'admin', 1), (2, 'mo', 'write', 1)`)
	g.st.W.Exec(`INSERT INTO api_tokens(id, user_id, name, prefix, hash, scope, created_at, expires_at) VALUES (5, 2, 'ci', 'p', x'05', 'write', 1, 9999999999)`)
	g.ok("services.restart", "shop/web")
	g.row("services.restart", "user", "2", "shop/web", "ok", `{}`, "")
	g.row("services.restart", "token", "5", "shop/web", "ok", `{}`, "")
	g.row("services.restart", "token", "99", "shop/web", "ok", `{}`, "")
	g.row("environments.create", "user", "1", "shop-staging", "ok", `{}`, "")
	g.row("members.invite", "user", "1", "zed", "ok", `{}`, "")
	g.row("members.set_role", "user", "1", "2", "ok", `{}`, "")
	g.row("members.remove", "user", "1", "zed", "ok", `{}`, "")
	out, raw := g.items()
	got := map[string]string{}
	for _, it := range out.Items {
		got[it.Kind+" "+it.By+" "+it.ByName] += it.Subject + ";"
	}
	for _, want := range []string{"service_restarted you ", "service_restarted user mo", "service_restarted api_token mo, token ci",
		"service_restarted api_token a deleted token", "environment_added you ", "person_invited you ", "role_changed you ", "person_removed you "} {
		if _, ok := got[want]; !ok {
			t.Errorf("no %q in %v", want, got)
		}
	}
	if got["environment_added you "] != "shop-staging;" || strings.Contains(raw, "zed") {
		t.Errorf("subjects: %s", raw)
	}
}

// deploys.list and deploys.get are MCP tools too: names are for a signed-in session only.
func TestADeploySaysWhoOnlyToASession(t *testing.T) {
	g := newActRig(t)
	g.st.W.Exec(`INSERT INTO users(id, username, scope, created_at) VALUES (1, 'alice', 'admin', 1)`)
	g.seedService("succeeded")
	RegisterDeployReadActions(g.reg, DeployReadDeps{DB: g.st})
	for name, c := range map[string]struct {
		who  actions.Actor
		want string
	}{
		"session": {actions.UserSessionActor("1", "s", actions.RoleAdmin, actions.ScopeAdmin, time.Time{}), "alice"},
		"member":  {actions.UserSessionActor("2", "s", actions.RoleMember, actions.ScopeWrite, time.Time{}), "alice"},
		"token":   {actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin), ""},
		"mcp":     {actions.MCPActor("1", actions.RoleAdmin), ""},
	} {
		for action, in := range map[string]string{"deploys.list": `{"service":"shop/web"}`, "deploys.get": `{"service":"shop/web","number":1}`} {
			res, err := g.reg.Invoke(context.Background(), c.who, action, json.RawMessage(in), actions.Options{})
			if err != nil {
				t.Fatalf("%s %s: %v", name, action, err)
			}
			raw, _ := json.Marshal(res.Out)
			if got := strings.Contains(string(raw), `"by":"alice"`); got != (c.want != "") || (c.want == "" && strings.Contains(string(raw), "alice")) {
				t.Errorf("%s %s: %s", name, action, raw)
			}
		}
	}
}

// Who joined is shown; a join that did not finish is not.
func TestActivityShowsWhoJoined(t *testing.T) {
	g := newActRig(t)
	g.row("auth.join", "anonymous", "anonymous:auth.join", "zed", "ok", `{}`, "")
	g.row("auth.join", "anonymous", "anonymous:auth.join", "yan", "error", `{}`, "no")
	out, raw := g.items()
	var joined []string
	for _, it := range out.Items {
		if it.Kind == "person_joined" {
			joined = append(joined, it.By+" "+it.Subject+" "+it.Result)
		}
	}
	if len(joined) != 1 || joined[0] != "anonymous zed ok" || strings.Contains(raw, "yan") {
		t.Errorf("%v %s", joined, raw)
	}
}

// deploys.recent is the Home page's list: every service, newest first, and nobody's name.
func TestRecentDeploysOfAllServices(t *testing.T) {
	g := newActRig(t)
	RegisterDeployReadActions(g.reg, DeployReadDeps{DB: g.st})
	ask := func(a actions.Actor, in string) (out DeploysRecentOut, err error) {
		res, err := g.reg.Invoke(context.Background(), a, "deploys.recent", json.RawMessage(in), actions.Options{})
		if err != nil {
			return out, err
		}
		return res.Out.(DeploysRecentOut), nil
	}
	member := actions.UserSessionActor("2", "s", actions.RoleMember, actions.ScopeWrite, time.Time{})
	if out, err := ask(member, `{}`); err != nil || out.Deploys == nil || len(out.Deploys) != 0 {
		t.Fatalf("with no deploy: %+v %v", out, err)
	}
	g.seedService("succeeded")
	for _, q := range []string{
		`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			SELECT 2, project_id, 'api', image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at FROM services WHERE id = 1`,
		`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (2, 1, 'deploy', '{}', 'failed', 'user', '1', 'x')`,
	} {
		if _, err := g.st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	out, err := ask(member, `{}`)
	if err != nil || len(out.Deploys) != 2 || out.Deploys[0].Service != "shop/api" || out.Deploys[0].Status != "failed" || out.Deploys[1].Service != "shop/web" {
		t.Fatalf("%+v %v", out, err)
	}
	if out, err := ask(member, `{"limit":1}`); err != nil || len(out.Deploys) != 1 {
		t.Fatalf("limit 1: %+v %v", out, err)
	}
	if _, err := ask(member, `{"limit":21}`); err == nil {
		t.Fatal("limit 21 was accepted")
	}
}
