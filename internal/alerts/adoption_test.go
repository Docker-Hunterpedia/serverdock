package alerts

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
)

// Plan 0044: an adoption's alert names what ran beside ServerDock and why; a read token and
// an AI client get the bare fact.
func TestAdoptionAlertIsNeutralForReadTokens(t *testing.T) {
	e, _, _, st := rig(t)
	e.Raise(Alert{Key: "adoption_attention:1", Kind: KindAdoption, Title: "Adoption needs attention: shop", Detail: "The adoption of old-shop waits. Reason: WHY."})
	e.Wait()
	al, err := audit.New(st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, slog.New(slog.DiscardHandler))
	Register(reg, st)
	for _, c := range []struct {
		who  actions.Actor
		full bool
	}{
		{actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Time{}), true},
		{actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin), true},
		{actions.TokenActor("1", actions.RoleAdmin, actions.ScopeRead), false},
		{actions.MCPActor("1", actions.RoleAdmin), false},
	} {
		res, err := reg.Invoke(context.Background(), c.who, "alerts.recent", []byte(`{}`), actions.Options{})
		if err != nil {
			t.Fatal(err)
		}
		got := res.Out.(RecentOut).Alerts[0]
		if all := got.Title + got.Detail; strings.Contains(all, "old-shop") != c.full || strings.Contains(all, "WHY") != c.full {
			t.Errorf("%s: %q", c.who.Kind(), all)
		}
	}
}
