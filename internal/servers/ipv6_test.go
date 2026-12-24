package servers

import (
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
)

// Plan 0043 E: each server's row says what its app network has; a warning is a reason it needs
// attention, and it is gone once the server reports none.
func TestServersShowAppIPv6(t *testing.T) {
	f := newFixture(t)
	al, err := audit.New(f.st, nil, audit.WithClock(f.clk.Now))
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, nil, actions.WithClock(f.clk.Now))
	var local *agent.IPv6Status
	Register(reg, Deps{Registry: f.reg, LocalIPv6: func() *agent.IPv6Status { return local }})
	e := &actEnv{fixture: f, reg: reg}
	a, _ := f.reg.Add(ctx, "web-1", 0, false)
	if _, err := f.reg.Enroll(ctx, a.Token, csr(t), "203.0.113.9"); err != nil {
		t.Fatal(err)
	}
	list := func() []ServerOut {
		t.Helper()
		out, err := e.run(actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead), "servers.list", `{}`)
		if err != nil {
			t.Fatal(err)
		}
		return out.(ListOut).Servers
	}
	if rows := list(); rows[0].AppIPv6 != nil || rows[1].AppIPv6 != nil {
		t.Fatalf("nothing was asked for: %+v", rows)
	}
	for _, tc := range []struct {
		info, warning, reason string
		on                    bool
	}{
		{`{"app_ipv6":{"on":true}}`, "", "", true},
		{`{"app_ipv6":{"on":true,"reason":"A check failed.\u001b[2J"}}`, "A check failed.", "", true},
		{`{"app_ipv6":{"on":false,"reason":"This server has no IPv6 default route."}}`, "", "This server has no IPv6 default route.", false},
	} {
		if err := f.reg.RecordInfo(ctx, "web-1", tc.info); err != nil {
			t.Fatal(err)
		}
		r := list()[1]
		if r.AppIPv6 == nil || r.AppIPv6.On != tc.on || !strings.HasPrefix(r.AppIPv6.Warning, tc.warning) || r.AppIPv6.Reason != tc.reason ||
			(tc.warning == "") != (r.AppIPv6.Warning == "") || strings.ContainsRune(r.AppIPv6.Warning, 0x1b) {
			t.Errorf("%s: %+v", tc.info, r.AppIPv6)
		}
		if got := strings.Contains(r.Attention, "A check failed."); got != (tc.warning != "") {
			t.Errorf("%s: attention %q", tc.info, r.Attention)
		}
	}
	local = &agent.IPv6Status{On: true, Reason: "A check failed."}
	g, err := e.run(actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead), "servers.get", `{"name":"local"}`)
	if err != nil || g.(GetOut).AppIPv6 == nil || g.(GetOut).AppIPv6.Warning != "A check failed." {
		t.Errorf("local: %+v %v", g, err)
	}
}
