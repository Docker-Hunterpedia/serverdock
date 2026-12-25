package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// Plan 0039: the member list, held against the server's actions. Each name must exist and be
// harmless enough to be there, and authorize is asked for each as a member's session and as a
// member's write token (the REST matrix runs only reads).
func TestMemberListAgainstTheRegistry(t *testing.T) {
	f := newFixture(t, false)
	reg := actions.New(f.sink, slogDiscard(), actions.WithClock(f.clk.Now))
	actions.RegisterBuiltins(reg, actions.Deps{})
	auth.RegisterAuthActions(reg, f.as, auth.ActionDeps{})
	registerServiceActions(reg, f.st, f.clk.Now)
	registerM8Actions(reg, f.st)
	deploy.RegisterJobActions(reg, &deploy.Runner{})
	infos := map[string]actions.Info{}
	for _, i := range reg.List() {
		infos[i.Name] = i
	}
	// Reads whose input validInput does not spell out (the matrix accepts their refusal).
	inputs := map[string]string{
		"logs.live": `{"service":"p/x"}`, "logs.search": `{"query":"q"}`,
		"metrics.service": `{"service":"p/x"}`, "services.versions": `{"service":"p/x"}`,
		"requests.search": `{"service":"p/x"}`, "requests.trace": `{"id":"0123456789abcdef0123456789abcdef"}`,
	}
	ctx := context.Background()
	fresh := f.clk.Now().Add(5 * time.Minute)
	session := actions.UserSessionActor("1", "pub", actions.RoleMember, actions.ScopeWrite, fresh)
	token := actions.TokenActor("1", actions.RoleMember, actions.ScopeWrite)

	apps, own := actions.MemberActions()
	ownGroup := map[string]bool{}
	for _, n := range own {
		ownGroup[n] = true
	}
	// Listed by plan 0047's shared step and registered by its track E, which empties this.
	notBuilt := map[string]bool{"push.subscribe": true, "push.devices": true, "push.confirm": true, "push.update": true, "push.remove": true, "push.test": true}
	for _, name := range append(apps, own...) {
		info, ok := infos[name]
		if notBuilt[name] && !ok {
			continue
		}
		if notBuilt[name] {
			t.Errorf("%s is registered now: take it out of notBuilt", name)
		}
		if !ok {
			t.Errorf("%s is in member.go and no action has that name", name)
			continue
		}
		if info.Risk == actions.RiskDestructive || info.ConsoleOnly {
			t.Errorf("%s: a member must not run it", name)
		}
		if !ownGroup[name] && info.Scope > actions.ScopeWrite {
			t.Errorf("%s: an app action needs more than write scope", name)
		}
		// Job-only actions can only be asked for by the job runner, which this package
		// must not reach: internal/deploy's TestAMemberMayRunItsOwnJobs asks for them.
		if info.JobOnly {
			continue
		}
		input := validInput(name)
		if in, ok := inputs[name]; ok {
			input = in
		}
		for who, a := range map[string]actions.Actor{"session": session, "write token": token} {
			want := who == "session" || (!info.SessionOnly && !info.Sensitive && info.Scope <= actions.ScopeWrite)
			err := reg.Authorize(ctx, a, name, []byte(input), actions.Options{})
			switch {
			case want && err != nil:
				t.Errorf("%s as a member's %s: %v", name, who, err)
			case !want && !errors.Is(err, actions.ErrDenied):
				t.Errorf("%s as a member's %s: allowed or failed otherwise: %v", name, who, err)
			}
		}
	}
}
