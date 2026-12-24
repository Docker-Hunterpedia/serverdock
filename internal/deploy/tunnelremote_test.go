package deploy

// Plan 0041, step 41-E5: the tunnel of an enrolled server, over the real agent protocol.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare/cftest"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// tunnelAgent is the tunnel side of a fake enrolled agent: every tunnel_apply it was sent.
type tunnelAgent struct {
	mu   sync.Mutex
	sent []string
}

func (a *tunnelAgent) ops() map[string]agent.Handler {
	return map[string]agent.Handler{
		agent.OpTunnelApply: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			a.mu.Lock()
			defer a.mu.Unlock()
			a.sent = append(a.sent, string(raw))
			return struct{}{}, nil
		},
		agent.OpTunnelStatus: func(context.Context, json.RawMessage, *agent.Out) (any, error) {
			return agentops.TunnelStatusResult{State: agentops.TunnelConnected, Version: "2026.12.2"}, nil
		},
	}
}

func (a *tunnelAgent) all() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.sent...)
}

type remoteViaRig struct {
	*remoteDomRig
	cf *cftest.Server
	tb *testing.T
}

// newRemoteViaRig is a connected server web1 with an address, an app "shop/api" on it and a
// stored zone in the account the tunnel goes into.
func newRemoteViaRig(t *testing.T, ta *tunnelAgent, caps ...string) *remoteViaRig {
	t.Helper()
	g := newRemoteDomRig(t)
	x := &remoteViaRig{remoteDomRig: g, cf: cftest.New(t), tb: t}
	x.cf.AddZone(cftest.Zone{ID: "z9", Name: "tunnel-zone.com", Account: cfAccount})
	x.cf.SetToken(zoneToken, cftest.Token{Zones: []string{"z9"}})
	x.cf.SetToken(accountToken, cftest.Token{})
	box, err := secretbox.New(bytes.Repeat([]byte{3}, 32))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dns := &DNS{DB: g.DB, Box: box, Log: log, Now: time.Now, API: x.cf.API(), Install: "1a2b3c4d5e6f7a8b", Servers: g.res}
	g.ss.cfg.DNS = dns
	al, err := audit.New(g.DB, log)
	if err != nil {
		t.Fatal(err)
	}
	local := NewRoutes(g.DB, g.local, log)
	if err := local.SetDomains(DomainConfig{Store: g.ds, PanelHosts: func() []string { return nil }}); err != nil {
		t.Fatal(err)
	}
	if err := local.ApplyRoutes(context.Background(), func() error { local.state.replace(nil); return nil }); err != nil {
		t.Fatal(err)
	}
	g.reg = actions.New(al, log)
	RegisterServiceActions(g.reg, ServiceDeps{DB: g.DB, Routes: local, DomainStore: g.ds, DNS: dns, Servers: g.ss, Gate: g.res, Log: log})
	g.box.caps = append([]string{agent.CapDeploy, agent.CapProxy}, caps...)
	g.box.extra = ta.ops()
	g.start(t, "web1")
	for _, c := range []struct {
		name string
		in   any
	}{{"dns.zone_set", ZoneSetIn{Zone: "tunnel-zone.com", Token: zoneToken}}, {"dns.address_set", AddressSetIn{Server: "web1", IPv4: addr4}}} {
		if _, err := g.call(c.name, c.in); err != nil {
			t.Fatal(c.name, err)
		}
	}
	return x
}

func (x *remoteViaRig) must(name string, in any) any {
	x.tb.Helper()
	out, err := x.call(name, in)
	if err != nil {
		x.tb.Fatal(name, ": ", err)
	}
	return out
}

func (x *remoteViaRig) records() (out []string) {
	for _, r := range x.cf.Records("z9") {
		out = append(out, r.Type+" "+r.Content)
	}
	return out
}

// lastSpec is how web1's proxy was last told a name arrives.
func (x *remoteViaRig) lastSpec(name string) (tunnel bool, via string) {
	x.box.mu.Lock()
	defer x.box.mu.Unlock()
	a := x.box.applies[len(x.box.applies)-1]
	for _, d := range a.Domains {
		if d.Host == name {
			return a.Tunnel, d.Via
		}
	}
	return a.Tunnel, "absent"
}

func TestTunnelOnAnEnrolledServer(t *testing.T) {
	ta := &tunnelAgent{}
	x := newRemoteViaRig(t, ta, agent.CapDNS01, agent.CapTunnel)
	out := x.must("tunnel.create", TunnelCreateIn{Server: "web1", Accept: true, AccountToken: accountToken}).(TunnelCreateOut)
	if out.Problem != "" {
		t.Fatal(out.Problem)
	}
	var secret struct {
		Wanted *agentops.TunnelWanted `json:"wanted"`
	}
	sent := ta.all()
	if err := json.Unmarshal([]byte(sent[len(sent)-1]), &secret); err != nil || secret.Wanted == nil || secret.Wanted.Secret == "" {
		t.Fatalf("the server was not given its tunnel: %v %v", err, len(sent))
	}

	name := "shop.tunnel-zone.com"
	x.must("domains.add", m{"service": "shop/api", "name": name, "dns": m{"create": true}})
	moved := x.must("domains.set_via", DomainViaIn{Name: name, Via: "tunnel"}).(DomainChangeOut)
	if tunnel, via := x.lastSpec(name); !tunnel || via != "moving" || moved.Domain.Via != "moving" {
		t.Errorf("tunnel %v via %q: %+v", tunnel, via, moved.RecordResult)
	}
	if got := x.records(); len(got) != 1 || !strings.HasPrefix(got[0], "CNAME ") {
		t.Fatalf("records: %v", got)
	}
	x.must("domains.set_via", DomainViaIn{Name: name, Via: "tunnel", Finish: true})
	if _, via := x.lastSpec(name); via != "tunnel" {
		t.Errorf("via %q", via)
	}
	// This server's proxy never hears of it.
	for _, a := range x.local.args {
		if a.Tunnel || len(a.Domains) != 0 {
			t.Fatalf("this server was sent %+v", a)
		}
	}
	// Back: the server says its certificate is trusted, so the record changes.
	x.box.mu.Lock()
	x.box.trusted = true
	x.box.mu.Unlock()
	x.must("domains.set_via", DomainViaIn{Name: name, Via: "direct", Finish: true})
	if got := x.records(); len(got) != 1 || got[0] != "A "+addr4 {
		t.Fatalf("records: %v", got)
	}
	if _, via := x.lastSpec(name); via != "" {
		t.Errorf("via %q", via)
	}

	// Enrolled again, the new machine gets no tunnel and never the old secret.
	next := &tunnelAgent{}
	box := &fakeBox{caps: x.box.caps, extra: next.ops()}
	x.Reenroll(t, "web1", box.handlers(), nil)
	deadline := time.Now().Add(30 * time.Second)
	for len(next.all()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	for _, raw := range next.all() {
		if strings.Contains(raw, secret.Wanted.Secret) || strings.Contains(raw, secret.Wanted.TunnelID) {
			t.Fatal("the new machine was sent the old tunnel")
		}
	}
	if len(next.all()) == 0 {
		t.Fatal("the new agent was not asked to take down what it may have")
	}
	rows, err := domainstore.Tunnels(context.Background(), x.DB.R, "web1")
	if err != nil || len(rows) != 1 || rows[0].State != domainstore.TunnelLost || len(rows[0].Secret) != 0 {
		t.Fatalf("%v %+v", err, rows)
	}
	if _, err := x.call("domains.set_via", DomainViaIn{Name: name, Via: "tunnel"}); err == nil || !strings.Contains(err.Error(), "create it first") {
		t.Errorf("into a lost tunnel: %v", err)
	}
}

func TestTunnelRefusedForAnOlderAgent(t *testing.T) {
	ta := &tunnelAgent{}
	x := newRemoteViaRig(t, ta, agent.CapDNS01)
	name := "shop.tunnel-zone.com"
	x.must("domains.add", m{"service": "shop/api", "name": name, "dns": m{"create": true}})
	for action, in := range map[string]any{
		"domains.set_via": DomainViaIn{Name: name, Via: "tunnel"},
		"domains.add":     m{"service": "shop/api", "name": "new.tunnel-zone.com", "via": "tunnel"},
	} {
		if _, err := x.call(action, in); err == nil || !strings.Contains(err.Error(), "too old") {
			t.Errorf("%s: %v", action, err)
		}
	}
	if got := x.records(); len(got) != 1 || got[0] != "A "+addr4 {
		t.Errorf("records: %v", got)
	}
}
