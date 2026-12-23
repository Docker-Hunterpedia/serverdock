package agentops

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Plan 0041: the ops, capabilities and field checks that exist before anything answers them.

type fakeDNS01 struct {
	*fakeApplier
	done *proxyspec.DNS01Done
	next proxyspec.DNS01Request
}

func (f *fakeDNS01) DNS01Next(_ context.Context, _ time.Duration, done *proxyspec.DNS01Done) (proxyspec.DNS01Request, error) {
	f.done = done
	return f.next, nil
}

type fakeTunnel struct{ wanted []*TunnelWanted }

func (f *fakeTunnel) Ensure(_ context.Context, w *TunnelWanted) error {
	f.wanted = append(f.wanted, w)
	return fmt.Errorf("failed with %s", w.secret())
}

func (w *TunnelWanted) secret() string {
	if w == nil {
		return ""
	}
	return w.Secret
}

func (f *fakeTunnel) Status(context.Context) (TunnelStatusResult, error) {
	return TunnelStatusResult{State: TunnelConnected, Version: "1.0"}, nil
}

func remoteProxyRig(t *testing.T, proxy RouteApplier, tun TunnelRunner) *rig {
	rg := newRigMode(t, agent.ModeEnrolled, func(d *Deps) {
		d.Remote, d.Proxy, d.Tunnel, d.Version = true, proxy, tun, "9.9.9"
		d.ProxyFacts = ProxyFacts{On: true, HTTP: ":80", HTTPS: ":443"}
	})
	infoDocker(rg.fd)
	return rg
}

func caps(t *testing.T, rg *rig) []string {
	t.Helper()
	info, _, err := rg.cl.ServerInfo(ctx5(t))
	if err != nil {
		t.Fatal(err)
	}
	return info.Caps
}

// Without the queue and the runner, neither capability is listed and no new op is served.
func TestNoDNS01OrTunnelWithoutWhatAnswersThem(t *testing.T) {
	rg := remoteProxyRig(t, &fakeApplier{}, nil)
	if c := caps(t, rg); slices.Contains(c, agent.CapDNS01) || slices.Contains(c, agent.CapTunnel) || !slices.Contains(c, agent.CapProxy) {
		t.Errorf("caps %v", c)
	}
	for _, op := range []string{agent.OpDNS01Next, agent.OpTunnelApply, agent.OpTunnelStatus} {
		if _, err := rg.rawCall(op, map[string]any{}); err == nil {
			t.Errorf("%s is served", op)
		}
	}
	// A name for DNS-01 or the tunnel is refused, never served openly instead.
	for _, d := range []DomainSpec{
		{Host: "a.example.com", Page: PageNotRunning, Challenge: proxyspec.ChallengeDNS},
		{Host: "a.example.com", Page: PageNotRunning, Via: proxyspec.ViaTunnel},
		{Host: "a.example.com", Page: PageNotRunning, Via: "other"},
		{Host: "a.example.com", Page: PageNotRunning, Challenge: "tls"},
	} {
		if _, err := rg.cl.ProxyApplyArgs(ctx5(t), ApplyArgs{Domains: []DomainSpec{d}}); err == nil {
			t.Errorf("accepted %+v", d)
		}
	}
	if _, err := rg.cl.ProxyApplyArgs(ctx5(t), ApplyArgs{Tunnel: true}); err == nil {
		t.Error("a tunnel was accepted with nothing to run it")
	}
}

func TestDNS01NextAndTunnelOps(t *testing.T) {
	value := strings.Repeat("a", 43)
	dns := &fakeDNS01{fakeApplier: &fakeApplier{}, next: proxyspec.DNS01Request{ID: 3, Op: proxyspec.DNS01Present, Name: "_acme-challenge.example.com", Value: value}}
	tun := &fakeTunnel{}
	rg := remoteProxyRig(t, dns, tun)
	if c := caps(t, rg); !slices.Contains(c, agent.CapDNS01) || !slices.Contains(c, agent.CapTunnel) {
		t.Errorf("caps %v", c)
	}
	got, err := rg.cl.DNS01Next(ctx5(t), DNS01NextArgs{Done: &proxyspec.DNS01Done{ID: 2, OK: true}})
	if err != nil || got != dns.next || dns.done == nil || dns.done.ID != 2 {
		t.Fatalf("%+v %v %+v", got, err, dns.done)
	}
	// The hub refuses an answer of the wrong shape.
	for _, bad := range []proxyspec.DNS01Request{
		{ID: 1, Op: "delete", Name: dns.next.Name, Value: value},
		{ID: 1, Op: proxyspec.DNS01Present, Name: "www.example.com", Value: value},
		{ID: 1, Op: proxyspec.DNS01Present, Name: "_acme-challenge.example.com\nx", Value: value},
		{ID: 1, Op: proxyspec.DNS01Present, Name: "_acme-challenge.\x1b[31m", Value: value},
		{ID: 1, Op: proxyspec.DNS01Present, Name: dns.next.Name, Value: "short"},
		{Op: proxyspec.DNS01Present, Name: dns.next.Name, Value: value},
	} {
		dns.next = bad
		if _, err := rg.cl.DNS01Next(ctx5(t), DNS01NextArgs{}); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	dns.next = proxyspec.DNS01Request{}
	if got, err := rg.cl.DNS01Next(ctx5(t), DNS01NextArgs{}); err != nil || got != (proxyspec.DNS01Request{}) {
		t.Errorf("an empty answer: %+v %v", got, err)
	}
	if _, err := rg.cl.DNS01Next(ctx5(t), DNS01NextArgs{WaitS: 601}); err == nil {
		t.Error("a wait over ten minutes was accepted")
	}
	st, err := rg.cl.TunnelStatus(ctx5(t))
	if err != nil || st.State != TunnelConnected {
		t.Errorf("%+v %v", st, err)
	}
	// The secret reaches the runner and no error text.
	secret := base64.StdEncoding.EncodeToString([]byte("tunnel-secret-sentinel-0123456789"))
	err = rg.cl.TunnelApply(ctx5(t), &TunnelWanted{TunnelID: "6ff42ae2-765d-4adf-8112-31c55c1551ef", Account: "0123456789abcdef0123456789abcdef", Secret: secret})
	if err == nil || strings.Contains(err.Error(), secret) || len(tun.wanted) != 1 || tun.wanted[0].Secret != secret {
		t.Errorf("%v %d", err, len(tun.wanted))
	}
	for _, f := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
		if s := fmt.Sprintf(f, TunnelApplyArgs{Wanted: tun.wanted[0]}); strings.Contains(s, secret) {
			t.Errorf("%s prints the secret", f)
		}
	}
}

func TestDomainFromSpecAndNeedsNewNames(t *testing.T) {
	d := DomainSpec{Host: "a.example.com", Page: PageMaintenance, Test: true, Paused: true, Challenge: proxyspec.ChallengeDNS, Via: proxyspec.ViaMoving, Proxied: true, Block: true}
	got, ok := DomainFromSpec(d, nil)
	if !ok || got.Static == nil || !got.Test || !got.Paused || got.Challenge != d.Challenge || got.Via != d.Via || !got.Proxied || !got.Block {
		t.Errorf("%+v %v", got, ok)
	}
	if _, ok := DomainFromSpec(DomainSpec{Host: "a.example.com", Page: "other"}, nil); ok {
		t.Error("an unknown page was converted")
	}
	for _, c := range []struct {
		a    ApplyArgs
		want bool
	}{
		{ApplyArgs{Domains: []DomainSpec{{Host: "a.example.com", Proxied: true}}}, false},
		{ApplyArgs{Tunnel: true}, true},
		{ApplyArgs{Domains: []DomainSpec{{Host: "*.example.com"}}}, true},
		{ApplyArgs{Domains: []DomainSpec{{Host: "a.example.com", Challenge: "dns"}}}, true},
		{ApplyArgs{Domains: []DomainSpec{{Host: "a.example.com", Via: "tunnel"}}}, true},
	} {
		if c.a.needsNewNames() != c.want {
			b, _ := json.Marshal(c.a)
			t.Errorf("needsNewNames(%s) = %v", b, !c.want)
		}
	}
}

// This server serves tunnel_apply too, and its log never holds the secret either.
func TestTunnelSecretIsRedactedOnThisServer(t *testing.T) {
	var log syncBuffer
	tun := &fakeTunnel{}
	rg := newRig(t, func(d *Deps) { d.Tunnel, d.Log = tun, slog.New(slog.NewTextHandler(&log, nil)) })
	secret := base64.StdEncoding.EncodeToString([]byte("tunnel-secret-sentinel-0123456789"))
	err := rg.cl.TunnelApply(ctx5(t), &TunnelWanted{TunnelID: "6ff42ae2-765d-4adf-8112-31c55c1551ef", Account: "0123456789abcdef0123456789abcdef", Secret: secret})
	if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(log.String(), secret) || !strings.Contains(log.String(), "failed with") {
		t.Errorf("%v; log: %s", err, log.String())
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// The wildcard and the last failure of a name are sent only to a hub that asks.
func TestCoveredByOnlyWhenAsked(t *testing.T) {
	rg := remoteProxyRig(t, &fakeCoveredCerts{fakeApplier: &fakeApplier{}}, nil)
	for _, asked := range []bool{false, true} {
		raw, err := rg.rawCall(agent.OpCertStatus, CertStatusArgs{Hosts: []string{"a.example.com"}, Failures: asked})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "covered_by") != asked || strings.Contains(string(raw), "fail_code") != asked {
			t.Errorf("failures=%v: %s", asked, raw)
		}
	}
}

type fakeCoveredCerts struct{ *fakeApplier }

func (*fakeCoveredCerts) CertPut(string, []byte, []byte) (string, error) { return "", nil }
func (*fakeCoveredCerts) CertDrop(string)                                {}
func (*fakeCoveredCerts) CertList() []proxyspec.UploadedCert             { return nil }
func (*fakeCoveredCerts) CertStatus(hosts []string) []proxyspec.HostStatus {
	return []proxyspec.HostStatus{{Host: hosts[0], Source: proxyspec.SourceNone, CoveredBy: "*.example.com", FailCode: "dns", FailedAt: time.Unix(0, 0)}}
}
