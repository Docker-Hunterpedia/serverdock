package deploy

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
)

// Plan 0041 step 41-S: the one gate, what an agent without a capability is sent, and daily
// tasks that are skipped while nothing uses them.
func TestNewNameGate(t *testing.T) {
	if err := newNameGate("a.example.com", false); err != nil {
		t.Error(err)
	}
	for _, c := range []struct {
		name  string
		dns01 bool
	}{{"*.example.com", false}, {" *.example.com", false}, {"*\u3002example.com", false}, {"a.*.example.com", false}, {"a.example.com", true}} {
		if newNameGate(c.name, c.dns01) == nil {
			t.Errorf("accepted %+v", c)
		}
	}
	port := 80
	err := ServiceCreateIn{Project: "shop", Name: "web", ImageRef: "nginx:1", ContainerPort: &port, Domain: "*.example.com"}.Validate()
	if err == nil || !strings.Contains(err.Error(), "Domains page") {
		t.Errorf("services.create with a wildcard: %v", err)
	}
}

func TestWithoutNewNames(t *testing.T) {
	full := agentops.ApplyArgs{Tunnel: true, Domains: []agentops.DomainSpec{
		{Host: "plain.example.com", Proxied: true},
		{Host: "dns.example.com", Challenge: "dns"},
		{Host: "*.example.com"},
		{Host: "block.example.com", Block: true},
		{Host: "tunnel.example.com", Via: "tunnel"},
		{Host: "moving.example.com", Via: "moving"},
	}}
	names := func(a agentops.ApplyArgs) string {
		var out []string
		for _, d := range a.Domains {
			s := d.Host
			if d.Via != "" {
				s += "+" + d.Via
			}
			if d.Proxied {
				s += "+proxied"
			}
			if d.Block {
				s += "+block"
			}
			out = append(out, s)
		}
		return strings.Join(out, " ")
	}
	has := func(caps ...string) func(string) bool {
		return func(c string) bool { return strings.Contains(" "+strings.Join(caps, " ")+" ", " "+c+" ") }
	}
	for _, c := range []struct {
		has    func(string) bool
		tunnel bool
		want   string
	}{
		{has(), false, "plain.example.com moving.example.com"},
		{has(agent.CapDNS01), false, "plain.example.com+proxied dns.example.com *.example.com block.example.com+block tunnel.example.com+block moving.example.com"},
		{has(agent.CapTunnel), true, "plain.example.com tunnel.example.com+tunnel moving.example.com+moving"},
		{has(agent.CapDNS01, agent.CapTunnel), true, names(full)},
	} {
		got := withoutNewNames(full, c.has)
		if names(got) != c.want || got.Tunnel != c.tunnel {
			t.Errorf("got %q tunnel=%v, want %q tunnel=%v", names(got), got.Tunnel, c.want, c.tunnel)
		}
	}
	if len(full.Domains) != 6 || full.Domains[0].Proxied != true || full.Domains[5].Via != "moving" {
		t.Error("the input was changed")
	}
}

func TestDNSDailyTasksAreSkipped(t *testing.T) {
	h := &Housekeeping{}
	for i, run := range []func(context.Context) (string, error){h.DNSRecordsTask, h.SiteCertsTask, h.TunnelsTask} {
		if _, err := run(context.Background()); !errors.Is(err, housekeeping.ErrSkipped) {
			t.Errorf("task %d: %v", i, err)
		}
	}
}
