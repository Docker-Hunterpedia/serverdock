package actions

import (
	"context"
	"errors"
	"testing"
)

type hookIn struct{}

func (hookIn) Validate() error { return nil }

// A WebhookOnly action (plan 0045) runs for a webhook bound to its target and for nobody else.
func TestWebhookOnlyIsForTheBoundWebhookAlone(t *testing.T) {
	e := newEnv(t)
	Register(e.reg, Def[hookIn, string]{
		Name: "t.hook", Summary: "x", Risk: RiskMutate, Scope: ScopeWrite, WebhookAllowed: true, WebhookOnly: true,
		Target:  func(hookIn) string { return "p/web" },
		Execute: func(context.Context, Call, hookIn) (string, error) { return "ran", nil },
	})
	run := func(a Actor) error {
		_, err := e.reg.Invoke(context.Background(), a, "t.hook", []byte(`{}`), Options{})
		return err
	}
	if err := run(WebhookActor("hook:x", "p/web")); err != nil {
		t.Fatalf("the bound webhook: %v", err)
	}
	for name, a := range map[string]Actor{
		"another webhook": WebhookActor("hook:x", "p/other"),
		"an admin":        UserActor("1", RoleAdmin, ScopeAdmin, e.clk.Now().Add(3600e9)),
		"an admin token":  TokenActor("1", RoleAdmin, ScopeAdmin),
		"an MCP client":   MCPActor("1", RoleAdmin),
	} {
		if err := run(a); !errors.Is(err, ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := e.reg.SystemInvoker().Invoke(context.Background(), "t.hook", []byte(`{}`), Options{}); !errors.Is(err, ErrDenied) {
		t.Errorf("the system: %v", err)
	}
	info, ok := e.reg.Lookup("t.hook")
	if !ok || !info.WebhookOnly {
		t.Errorf("info: %+v", info)
	}
	defer func() {
		if recover() == nil {
			t.Error("WebhookOnly without WebhookAllowed was registered")
		}
	}()
	Register(e.reg, Def[hookIn, string]{Name: "t.hook2", Summary: "x", Risk: RiskMutate, Scope: ScopeWrite, WebhookOnly: true,
		Target: func(hookIn) string { return "p/web" }, Execute: func(context.Context, Call, hookIn) (string, error) { return "", nil }})
}
