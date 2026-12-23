package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Plan 0039 C: a member's token is offered only what a member may run, and can call only that.
func TestAMembersTokenSeesOnlyWhatAMemberMayRun(t *testing.T) {
	r := newRig(t)
	ran := 0
	read := func(name string) {
		actions.Register(r.reg, actions.Def[actions.None, hostile]{Name: name, Summary: "A read.", Risk: actions.RiskRead, Scope: actions.ScopeRead,
			Execute: func(context.Context, actions.Call, actions.None) (hostile, error) { ran++; return hostile{}, nil }})
	}
	read("projects.list") // in the member list
	read("x.admin_read")  // not in it
	post := func(role actions.Role, body string) string {
		req := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		r.srv.ServeHTTP(rec, req, 42, role)
		if rec.Code != http.StatusOK {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	if got := post(actions.RoleMember, list); !strings.Contains(got, "projects_list") || strings.Contains(got, "x_admin_read") {
		t.Errorf("a member's list: %s", got)
	}
	if got := post(actions.RoleAdmin, list); !strings.Contains(got, "x_admin_read") {
		t.Errorf("an admin's list: %s", got)
	}
	call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"x_admin_read"}}`
	if got := post(actions.RoleMember, call); !strings.Contains(got, "unknown tool") || ran != 0 {
		t.Errorf("a member's call: %d %s", ran, got)
	}
	if post(actions.RoleMember, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"projects_list"}}`); ran != 1 {
		t.Errorf("an app read did not run")
	}
	// No role: nothing.
	if got := post(0, list); strings.Contains(got, "projects_list") {
		t.Errorf("no role: %s", got)
	}
}
