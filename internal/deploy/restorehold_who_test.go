package deploy

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// While a restore holds an app, only a signed-in administrator may queue anything that starts
// it (plan 0046; security finding S1 of 46-S). Actions by who asks.
func TestHeldAppStartsForASignedInAdminOnly(t *testing.T) {
	r := newCronRig(t)
	r.run()
	r.add("nightly")
	g := r.rrig
	addDeploy(t, g.st, g.svc, 50, "succeeded", nil) // one to roll back to
	mustExec(t, g.st, `UPDATE services SET restore_hold = 1 WHERE id = ?`, g.svc)
	fresh := time.Now().Add(time.Hour)
	admin := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, fresh)
	others := map[string]actions.Actor{
		"member session": actions.UserActor("2", actions.RoleMember, actions.ScopeAdmin, fresh),
		"write token":    actions.TokenActor("3", actions.RoleAdmin, actions.ScopeWrite),
		"admin token":    actions.TokenActor("4", actions.RoleAdmin, actions.ScopeAdmin),
		"mcp client":     actions.MCPActor("5", actions.RoleAdmin),
		"nobody":         {},
	}
	ctx := context.Background()
	for name, who := range others {
		if err := mayRun(ctx, g.st.R, nil, g.svc, 0, &who); err == nil || err.Error() != RestoreHeldMessage {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := mayRun(ctx, g.st.R, nil, g.svc, 0, &admin); err != nil {
		t.Error("admin:", err)
	}
	// A webhook and the schedule have no actor to judge: held is held.
	if err := mayRunUnattended(ctx, g.st.R, nil, g.svc, 0); err == nil {
		t.Error("unattended")
	}

	var jobsBefore int
	if err := g.st.R.QueryRow(`SELECT count(*) FROM jobs`).Scan(&jobsBefore); err != nil {
		t.Fatal(err)
	}
	// Through the actions, at queue time. "held" counts the answers that said why.
	held := 0
	call := func(who actions.Actor, action, in string) error {
		_, err := g.reg.Invoke(ctx, who, action, []byte(in), actions.Options{Confirm: "p/web"})
		if err != nil && strings.Contains(err.Error(), RestoreHeldMessage) {
			held++
		}
		return err
	}
	for action, in := range map[string]string{
		"services.deploy":      `{"service":"p/web"}`,
		"services.redeploy":    `{"service":"p/web"}`,
		"services.rollback":    `{"service":"p/web","deploy":50}`,
		"services.restart":     `{"service":"p/web"}`,
		"cron.run":             `{"service":"p/web","name":"nightly"}`,
		"services.run_command": `{"service":"p/web","command":["true"]}`,
	} {
		for name, who := range others {
			if err := call(who, action, in); err == nil {
				t.Errorf("%s as %s: queued", action, name)
			}
		}
	}
	// A write token and a member reach the hold's own refusal where their role lets them ask.
	if held < 8 {
		t.Errorf("only %d refusals named the hold", held)
	}
	for what, q := range map[string]string{"jobs queued since": fmt.Sprintf(`SELECT count(*) - %d FROM jobs`, jobsBefore), "runs": `SELECT count(*) FROM task_runs`, "holds ended": `SELECT count(*) FROM services WHERE restore_hold = 0`} {
		var n int
		if err := g.st.R.QueryRow(q).Scan(&n); err != nil || n != 0 {
			t.Error(what, n, err)
		}
	}
	if err := call(admin, "services.restart", `{"service":"p/web"}`); err != nil {
		t.Error("admin restarts:", err)
	}
}

func TestHeldAppIsNotBuiltForAToken(t *testing.T) {
	b := newBuildRig(t)
	b.createGit("web", nil)
	live := addDeploy(t, b.st, 1, 1, "succeeded", nil)
	mustExec(t, b.st, `UPDATE services SET active_deploy_id = ?, restore_hold = 1 WHERE id = 1`, live)
	_, err := b.reg.Invoke(context.Background(), actions.TokenActor("3", actions.RoleAdmin, actions.ScopeWrite), "builds.start", []byte(`{"service":"p/web"}`), actions.Options{})
	if err == nil || !strings.Contains(err.Error(), RestoreHeldMessage) {
		t.Fatal(err)
	}
}
