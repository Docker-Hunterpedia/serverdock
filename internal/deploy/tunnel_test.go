package deploy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare/cftest"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
)

const (
	accountToken = "account-token-dddddddddddddddddddddddd7777"
	cfAccount    = "0123456789abcdef0123456789abcdef"
)

// tunnelBox stands for a server: its agent keeps what tunnel_apply said last.
type tunnelBox struct {
	mu      sync.Mutex
	applies []*agentops.TunnelWanted
	state   string
	fail    error
	// applyFail fails tunnel_apply only; forFail every lease.
	applyFail, forFail error
}

func (b *tunnelBox) For(context.Context, Server, ...string) (*Lease, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.forFail != nil {
		return nil, b.forFail
	}
	return &Lease{Ops: agentops.NewClient(b), release: func() {}}, nil
}

func (b *tunnelBox) Call(_ context.Context, op string, args any, _ func(agent.Line)) (json.RawMessage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fail != nil {
		return nil, b.fail
	}
	switch op {
	case agent.OpTunnelApply:
		if b.applyFail != nil {
			return nil, b.applyFail
		}
		b.applies = append(b.applies, args.(agentops.TunnelApplyArgs).Wanted)
		return json.RawMessage(`{}`), nil
	case agent.OpTunnelStatus:
		return json.Marshal(agentops.TunnelStatusResult{State: b.state, Reason: "no connection", Version: "2026.12.2"})
	}
	return nil, errors.New("unknown op " + op)
}

func (b *tunnelBox) last() (int, *agentops.TunnelWanted) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.applies) == 0 {
		return 0, nil
	}
	return len(b.applies), b.applies[len(b.applies)-1]
}

func newTunnelRig(t *testing.T) (*dnsRig, *tunnelBox) {
	t.Helper()
	x := newDNSRig(t)
	box := &tunnelBox{state: agentops.TunnelConnected}
	x.dns.Servers = box
	x.cf.AddZone(cftest.Zone{ID: "z9", Name: "tunnel-zone.com", Account: cfAccount})
	x.cf.SetToken(zoneToken, cftest.Token{Zones: []string{"z9"}})
	x.cf.SetToken(accountToken, cftest.Token{})
	if _, err := x.set("tunnel-zone.com", zoneToken); err != nil {
		t.Fatal(err)
	}
	return x, box
}

func (b *tunnelBox) set(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f()
}

func (x *dnsRig) lastProxyArgs() agentops.ApplyArgs {
	x.px.mu2.Lock()
	defer x.px.mu2.Unlock()
	if len(x.px.args) == 0 {
		return agentops.ApplyArgs{}
	}
	return x.px.args[len(x.px.args)-1]
}

func TestTunnelCreateStatusRemove(t *testing.T) {
	x, box := newTunnelRig(t)
	if n, w := box.last(); n != 0 || w != nil {
		t.Fatal("applied before")
	}
	out := x.must(x.user(true), "tunnel.create", TunnelCreateIn{Accept: true, AccountToken: accountToken}).(TunnelCreateOut)
	tun := out.Tunnel
	if out.Problem != "" || !tun.Exists || tun.State != "on" || tun.Status != "connected" || tun.Account != cfAccount || tun.Warning != TunnelWarning || !strings.HasPrefix(tun.Name, "serverdock-1a2b3c4d-local-") {
		t.Fatalf("%+v", out)
	}
	if x.cf.Tunnels()[tun.TunnelID] != tun.Name {
		t.Fatalf("at Cloudflare: %v", x.cf.Tunnels())
	}
	_, w := box.last()
	if w == nil || w.TunnelID != tun.TunnelID || w.Account != cfAccount || w.Validate() != nil {
		t.Fatalf("wanted: %v", w)
	}
	if !x.lastProxyArgs().Tunnel {
		t.Error("the proxy was not told to listen for the tunnel")
	}

	// The secret is sealed, and neither it nor the account token is anywhere else.
	var ct []byte
	if err := x.st.R.QueryRow(`SELECT secret FROM tunnels`).Scan(&ct); err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.StdEncoding.DecodeString(w.Secret)
	if bytes.Contains(ct, []byte(w.Secret)) || bytes.Contains(ct, raw) {
		t.Error("the secret is stored as it is")
	}
	var audited string
	if err := x.st.R.QueryRow(`SELECT group_concat(args_json || target || error) FROM audit_log`).Scan(&audited); err != nil {
		t.Fatal(err)
	}
	answer, _ := json.Marshal(out)
	var jobs string
	if err := x.st.R.QueryRow(`SELECT coalesce(group_concat(payload_json), '') FROM jobs`).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	formatted := fmt.Sprintf("%v %+v %#v %v %v", TunnelCreateIn{Accept: true, AccountToken: accountToken}, &TunnelCreateIn{Accept: true, AccountToken: accountToken},
		TunnelRemoveIn{AccountToken: accountToken}, *w, agentops.TunnelApplyArgs{Wanted: w})
	for what, s := range map[string]string{"audit": audited, "answer": string(answer), "log": x.logs.String(), "jobs": jobs, "formatted": formatted} {
		if strings.Contains(s, accountToken) || strings.Contains(s, w.Secret) || strings.Contains(s, cftest.Message) {
			t.Errorf("%s shows a secret: %s", what, s)
		}
	}

	if _, err := x.invoke(x.user(true), "tunnel.create", TunnelCreateIn{Accept: true, AccountToken: accountToken}); err == nil || !strings.Contains(err.Error(), "already has") {
		t.Errorf("a second one: %v", err)
	}

	// A name through the tunnel reaches the proxy as such, and holds the removal.
	x.add("app.example.com")
	if _, err := x.st.W.Exec(`UPDATE domains SET via = 'tunnel'`); err != nil {
		t.Fatal(err)
	}
	if err := x.routes.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d := x.lastProxyArgs().Domains; len(d) != 1 || d[0].Via != "tunnel" {
		t.Errorf("sent: %+v", d)
	}
	if _, err := x.invoke(x.user(true), "tunnel.remove", TunnelRemoveIn{}); err == nil || !strings.Contains(err.Error(), "app.example.com") {
		t.Errorf("removal with a domain: %v", err)
	}
	if _, err := x.st.W.Exec(`UPDATE domains SET via = 'direct'`); err != nil {
		t.Fatal(err)
	}

	// Without the token the tunnel stays listed at Cloudflare, and that is said.
	rm := x.must(x.user(true), "tunnel.remove", TunnelRemoveIn{}).(TunnelRemoveOut)
	if len(rm.Left) != 1 || rm.Left[0] != tun.Name || rm.Problem != "" || len(x.cf.Tunnels()) != 1 {
		t.Fatalf("%+v %v", rm, x.cf.Tunnels())
	}
	if _, w := box.last(); w != nil {
		t.Error("the container was not taken down")
	}
	if x.lastProxyArgs().Tunnel || x.count(`SELECT count(*) FROM tunnels`) != 0 {
		t.Error("the socket or the row stays")
	}
	// With it, it is deleted there too.
	out = x.must(x.user(true), "tunnel.create", TunnelCreateIn{Accept: true, AccountToken: accountToken}).(TunnelCreateOut)
	rm = x.must(x.user(true), "tunnel.remove", TunnelRemoveIn{AccountToken: accountToken}).(TunnelRemoveOut)
	if len(rm.Left) != 0 || x.cf.Tunnels()[out.Tunnel.TunnelID] != "" {
		t.Errorf("%+v %v", rm, x.cf.Tunnels())
	}
	if _, err := x.invoke(x.user(true), "tunnel.remove", TunnelRemoveIn{}); err == nil {
		t.Error("removing nothing")
	}
}

func TestTunnelRefusalsStoreNothing(t *testing.T) {
	x, box := newTunnelRig(t)
	create := func(a actions.Actor, in TunnelCreateIn) error {
		_, err := x.invoke(a, "tunnel.create", in)
		return err
	}
	if err := create(x.user(false), TunnelCreateIn{Accept: true, AccountToken: accountToken}); !errors.Is(err, actions.ErrDenied) {
		t.Errorf("without fresh two-factor: %v", err)
	}
	for _, a := range []actions.Actor{actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin), actions.UserSessionActor("2", "s", actions.RoleMember, actions.ScopeAdmin, x.clock().Add(time.Hour))} {
		if err := create(a, TunnelCreateIn{Accept: true, AccountToken: accountToken}); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%+v: %v", a, err)
		}
	}
	if err := create(x.user(true), TunnelCreateIn{Accept: true, AccountToken: "bad token\n"}); !errors.Is(err, actions.ErrInvalidInput) {
		t.Errorf("bad token: %v", err)
	}
	if err := create(x.user(true), TunnelCreateIn{Accept: true, AccountToken: accountToken, Server: "../x"}); !errors.Is(err, actions.ErrInvalidInput) {
		t.Errorf("bad server: %v", err)
	}
	if err := create(x.user(true), TunnelCreateIn{Accept: true, AccountToken: accountToken, Server: "nobody"}); err == nil {
		t.Error("an unknown server")
	}
	// A token without the right.
	x.cf.SetToken(otherToken, cftest.Token{NoTunnelEdit: true})
	if err := create(x.user(true), TunnelCreateIn{Accept: true, AccountToken: otherToken}); err == nil || strings.Contains(err.Error(), otherToken) || !strings.Contains(err.Error(), "Tunnel Edit") {
		t.Errorf("no right: %v", err)
	}
	// A server that cannot run one: nothing is made at Cloudflare.
	box.fail = errors.New("unsupported")
	if err := create(x.user(true), TunnelCreateIn{Accept: true, AccountToken: accountToken}); err == nil || !strings.Contains(err.Error(), "cannot run a tunnel") {
		t.Errorf("no runner: %v", err)
	}
	box.fail = nil
	// The restore hold.
	if _, err := x.st.W.Exec(`INSERT INTO meta(key, value) VALUES (?, '2026-12-01T00:00:00Z')`, domainstore.HoldKey); err != nil {
		t.Fatal(err)
	}
	if held, _ := x.dns.Held(context.Background()); held {
		if err := create(x.user(true), TunnelCreateIn{Accept: true, AccountToken: accountToken}); err == nil {
			t.Error("created under the hold")
		}
		n, _ := box.last()
		if err := x.dns.EnsureTunnel(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		if after, _ := box.last(); after != n {
			t.Error("a container was touched under the hold")
		}
	} else {
		t.Error("the hold was not set")
	}
	if x.count(`SELECT count(*) FROM tunnels`) != 0 || len(x.cf.Tunnels()) != 0 {
		t.Error("something was stored or made")
	}
}

func TestTunnelsTaskAlerts(t *testing.T) {
	x, box := newTunnelRig(t)
	h := &Housekeeping{DNS: x.dns}
	if _, err := h.TunnelsTask(context.Background()); !errors.Is(err, housekeeping.ErrSkipped) {
		t.Fatalf("without a tunnel: %v", err)
	}
	x.must(x.user(true), "tunnel.create", TunnelCreateIn{Accept: true, AccountToken: accountToken})
	box.mu.Lock()
	box.state = agentops.TunnelNotConnected
	box.mu.Unlock()
	if s, err := h.TunnelsTask(context.Background()); err != nil || !strings.Contains(s, "1 not connected") || x.alerted(alerts.KindTunnelDown) != 1 {
		t.Fatalf("%q %v", s, err)
	}
	box.mu.Lock()
	box.state = agentops.TunnelConnected
	box.mu.Unlock()
	if _, err := h.TunnelsTask(context.Background()); err != nil {
		t.Fatal(err)
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if len(x.resolved) == 0 || x.resolved[len(x.resolved)-1] != alerts.TunnelDownKey("") {
		t.Errorf("resolved: %v", x.resolved)
	}
}
