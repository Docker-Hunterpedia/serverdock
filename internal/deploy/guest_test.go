package deploy

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Plan 0056 D3: what a server that runs beside another panel does with domains.

func newGuestRig(t *testing.T) *domRig {
	return newDomRigCfg(t, func(c *DomainConfig) { c.Guest = true })
}

func TestAGuestsDomainWaitsForThePorts(t *testing.T) {
	g := newGuestRig(t)
	out := g.add("shop.example.com")
	if out.Domain.Code != domains.CodeWaitsForPorts {
		t.Errorf("on add: %+v", out.Domain)
	}
	for _, when := range []string{"new", "two days later"} {
		got := g.must(domAdmin, "domains.list", DomainListIn{}).(DomainsOut).Domains
		if len(got) != 1 {
			t.Fatalf("%s: %+v", when, got)
		}
		d := got[0]
		if d.State != domains.StateSettingUp || d.Code != domains.CodeWaitsForPorts || d.Message == nil || !strings.Contains(d.Message.Heading, "Waits for ports 80 and 443") {
			t.Errorf("%s: %s %s %+v", when, d.State, d.Code, d.Message)
		}
		g.advance(48 * time.Hour) // never "No result yet"
	}
	// No restart is counted against Let's Encrypt's budget, and no job is queued for it.
	if last, err := g.ds.LastRestart(context.Background(), "shop.example.com"); err != nil || !last.IsZero() {
		t.Errorf("a restart was recorded: %v %v", last, err)
	}
	for _, kind := range []string{jobs.KindDomainsPause, jobs.KindDomainsResume} {
		if _, ok := g.queued(kind); ok {
			t.Errorf("%s was queued", kind)
		}
	}
	// No certificate runs out here, so the daily check raises nothing for it.
	certs, err := g.routes.CertExpiries(context.Background(), g.st, g.ds, nil)
	if err != nil || len(certs) != 0 {
		t.Errorf("%+v %v", certs, err)
	}
}

func TestAGuestRefusesThePanelDomain(t *testing.T) {
	g := newGuestRig(t)
	_, err := g.invoke(g.user(true), "panel.set_domain", PanelDomainIn{Domain: panelDom})
	if err == nil || !strings.Contains(err.Error(), "after the move") {
		t.Fatalf("%v", err)
	}
	if _, ok, _ := g.ds.GetPanel(context.Background()); ok {
		t.Fatal("the domain was stored")
	}
	g.must(g.user(true), "panel.set_domain", PanelDomainIn{}) // clearing is allowed
}

// A restored state may name a panel domain: a guest neither sends it nor follows it.
func TestAGuestLeavesARestoredPanelDomainAlone(t *testing.T) {
	g := newGuestRig(t)
	mustExec(t, g.st, `INSERT INTO domains(name, kind, cert_source, created_at) VALUES (?, 'panel', 'acme', 'x')`, panelDom)
	g.add("a.example.com")
	calls := g.px.calls()
	if p := calls[len(calls)-1].Panel; p != nil {
		t.Errorf("the panel domain was sent: %+v", p)
	}
	if g.routes.PanelDomain() != "" {
		t.Errorf("sign-in follows %q", g.routes.PanelDomain())
	}
}

// The DNS check would ask the other panel, so a guest says it was not made.
func TestAGuestDoesNotPretendToCheckDNS(t *testing.T) {
	g := newGuestRig(t) // the rig's checker refuses: it must not be asked
	g.add("a.example.com")
	out := g.must(domAdmin, "domains.check", DomainCheckIn{Name: "a.example.com"}).(DomainCheckOut)
	if out.Result.Code != domains.CodeWaitsForPorts || out.Stored {
		t.Errorf("%+v", out)
	}
}

// The warning about the shared address names the SSH tunnel on a guest (plan 0056 D3).
func TestAGuestsSharedAddressNamesTheTunnel(t *testing.T) {
	for _, guest := range []bool{false, true} {
		g := newDomRigCfg(t, func(c *DomainConfig) { c.Guest = guest })
		g.must(domAdmin, "services.create", map[string]any{"project": "p", "name": "pub", "image_ref": "nginx", "container_port": 80, "public_port": 9000})
		out := g.must(domAdmin, "services.get", map[string]any{"service": "p/pub"}).(ServiceOut)
		var msg string
		for _, w := range out.Warnings {
			if w.Code == WarnSharesPanelAddress {
				msg = w.Message
			}
		}
		if strings.Contains(msg, "ssh -L 8443") != guest || msg == "" {
			t.Errorf("guest %v: %q", guest, msg)
		}
	}
}

// Git hosts do not accept a guest's certificate: the webhook card is told so.
func TestAGuestsWebhookSaysSo(t *testing.T) {
	var routes *Routes
	g := newBuildRig(t, func(d *ServiceDeps) { routes = d.Routes })
	g.createGit("web", nil)
	for _, guest := range []bool{false, true} {
		routes.dom = &domainRoutes{cfg: DomainConfig{Guest: guest}}
		if hook := must[WebhookOut](g.svcRig, "webhooks.get", m{"service": "p/web"}); hook.Guest != guest {
			t.Errorf("guest %v: webhook says %v", guest, hook.Guest)
		}
	}
}
