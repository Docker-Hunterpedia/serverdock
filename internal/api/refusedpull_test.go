package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

type refusingIn struct {
	Service string `json:"service"`
}

func (refusingIn) Validate() error { return nil }

type pullHooks struct{ calls []webhook.Call }

func (h pullHooks) Generic(context.Context, string, http.Header, []byte) ([]webhook.Call, error) {
	return h.calls, nil
}

func (h pullHooks) GitHub(context.Context, http.Header, []byte) ([]webhook.Call, error) {
	return h.calls, nil
}

// A refused call of a pull request names a project, not an app: there is nothing to note, and
// anybody who can open a pull request from a fork would fill the log with the failure to.
func TestARefusedPullRequestIsNotNotedAsAPush(t *testing.T) {
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	al, err := audit.New(st, slogDiscard())
	if err != nil {
		t.Fatal(err)
	}
	var noted []string
	reg := actions.New(al, slogDiscard())
	actions.Register(reg, actions.Def[refusingIn, actions.None]{
		Name: "builds.start", Summary: "refuses.", Risk: actions.RiskMutate, Scope: actions.ScopeWrite, WebhookAllowed: true,
		Target: func(refusingIn) string { return "shop/web" },
		Execute: func(context.Context, actions.Call, refusingIn) (actions.None, error) {
			return actions.None{}, actions.Conflict("the service is stopped")
		},
	})
	srv := httptest.NewServer(New(Config{Actions: reg,
		Hooks: pullHooks{[]webhook.Call{{Target: "shop", Action: webhook.PullAction}, {Target: "shop/web", Action: "builds.start", ActorID: "hook:1", Input: []byte(`{"service":"shop/web"}`)}}},
		RefusedPush: func(_ context.Context, service, _ string) error {
			noted = append(noted, service)
			return nil
		}}).Handler())
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/api/v1/hooks/abcdefghijklmnopqrstuvwx", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	// No action is registered for the pull request, so its call fails through no refusal: its
	// event was not recorded, and the Git host is told to show it as lost (plan 0045).
	if resp.StatusCode != http.StatusServiceUnavailable || len(noted) != 1 || noted[0] != "shop/web" {
		t.Fatalf("%d %v", resp.StatusCode, noted)
	}
}
