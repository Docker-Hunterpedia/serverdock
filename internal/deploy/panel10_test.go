package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
)

// Plan 0006 step 10, the control plane's half of the panel domain.

const panelDom = "panel.example.com"

func (g *domRig) setPanel(name string) PanelDomainOut {
	g.t.Helper()
	return g.must(g.user(true), "panel.set_domain", PanelDomainIn{Domain: name}).(PanelDomainOut)
}

func (g *domRig) panelStatus() PanelStatusOut {
	g.t.Helper()
	return g.must(domReadTok, "panel.status", struct{}{}).(PanelStatusOut)
}

// trustPanel makes the fake agent report a trusted certificate for name, valid from nb.
func (g *domRig) trustPanel(name string, nb time.Time) {
	g.setStatus(name, agentops.HostCertStatus{Source: "managed", Present: true, Trusted: true,
		NotBefore: nb.UTC().Format(time.RFC3339), NotAfter: nb.Add(90 * 24 * time.Hour).UTC().Format(time.RFC3339), Issuer: "Test CA"})
}

func (g *domRig) failEvent(name, problemType string, at time.Time) {
	g.t.Helper()
	if _, err := g.ds.RecordCertEvent(context.Background(), domainstore.CertEvent{Identifier: name, ProblemType: problemType, Detail: "x", At: at}); err != nil {
		g.t.Fatal(err)
	}
}

func TestSetPanelDomainIsSensitiveSessionOnly(t *testing.T) {
	g := newDomRig(t)
	for _, a := range []actions.Actor{domAdmin, domWrite, domMCP} {
		if _, err := g.invoke(a, "panel.set_domain", PanelDomainIn{Domain: panelDom}); err == nil {
			t.Errorf("%v could set the panel domain", a.Kind())
		}
		if _, err := g.invoke(a, "panel.set_keep_ip", KeepIPIn{On: true}); err == nil {
			t.Errorf("%v could change keep-IP", a.Kind())
		}
	}
	// A session without a fresh second factor is refused too.
	var de *actions.DeniedError
	if _, err := g.invoke(g.user(false), "panel.set_domain", PanelDomainIn{Domain: panelDom}); !errors.As(err, &de) {
		t.Errorf("a stale session: %v", err)
	}
	if _, err := g.invoke(g.user(false), "panel.set_keep_ip", KeepIPIn{On: true}); !errors.As(err, &de) {
		t.Errorf("keep-IP with a stale session: %v", err)
	}
	if _, ok, _ := g.ds.GetPanel(context.Background()); ok {
		t.Fatal("a refused call wrote the panel domain")
	}
	out := g.setPanel(panelDom)
	if out.Domain != panelDom || !out.Changed || !out.Applied {
		t.Errorf("%+v", out)
	}
	// panel.status is a read and carries no secret: a read token and MCP may call it.
	if st := g.panelStatus(); st.Domain != panelDom || !st.Applied {
		t.Errorf("%+v", st)
	}
	if _, err := g.invoke(domMCP, "panel.status", struct{}{}); err != nil {
		t.Errorf("MCP: %v", err)
	}
	if n := g.auditRows(`action = 'panel.set_domain' AND phase = 'intent'`); n < 1 {
		t.Error("no audit row for panel.set_domain")
	}
}

func TestSetPanelDomainIsOneLoadAndClearIsOneLoad(t *testing.T) {
	g := newDomRig(t)
	before := len(g.px.calls())
	g.setPanel(panelDom)
	calls := g.px.calls()
	if len(calls) != before+1 || calls[len(calls)-1].Panel == nil || calls[len(calls)-1].Panel.Domain != panelDom {
		t.Fatalf("calls %d -> %d: %+v", before, len(calls), calls[len(calls)-1].Panel)
	}
	// The same domain again changes nothing: no new part.
	out := g.setPanel(panelDom)
	if out.Changed {
		t.Error("setting the same domain reported a change")
	}
	g.must(g.user(true), "panel.set_domain", PanelDomainIn{})
	if _, ok, _ := g.ds.GetPanel(context.Background()); ok {
		t.Error("the domain was not cleared")
	}
}

func TestAllowlistsFollowTheCommittedConfig(t *testing.T) {
	g := newDomRig(t)
	if g.routes.PanelDomain() != "" {
		t.Fatal("a panel domain before any was set")
	}
	g.setPanel(panelDom)
	if g.routes.PanelDomain() != panelDom {
		t.Fatalf("the committed domain is %q after a successful load", g.routes.PanelDomain())
	}
	// A change whose load fails (a config error: the previous configuration keeps
	// serving) leaves the allowlist where the proxy is.
	g.px.configErr = func(agentops.ApplyArgs) string { return "Caddy refused the configuration" }
	g.setPanel("other.example.com")
	if g.routes.PanelDomain() != panelDom {
		t.Errorf("the allowlist followed a change that was not loaded: %q", g.routes.PanelDomain())
	}
	g.px.configErr = nil
	g.must(g.user(true), "panel.set_domain", PanelDomainIn{Domain: "third.example.com"})
	if g.routes.PanelDomain() != "third.example.com" {
		t.Errorf("after the load: %q", g.routes.PanelDomain())
	}
	// A clear whose load fails keeps the name; the load that works drops it.
	g.px.configErr = func(agentops.ApplyArgs) string { return "no" }
	g.must(g.user(true), "panel.set_domain", PanelDomainIn{})
	if g.routes.PanelDomain() != "third.example.com" {
		t.Error("a clear that was not loaded dropped the name from the allowlist")
	}
	g.px.configErr = nil
	g.add("a.example.com")
	if g.routes.PanelDomain() != "" {
		t.Errorf("the load that carries the clear left %q", g.routes.PanelDomain())
	}
}

func TestRedirectTrustUsesNotBeforeWhenObtainedEventMissed(t *testing.T) {
	g := newDomRig(t)
	g.setPanel(panelDom)
	now := g.clock()
	// No cert_obtained row, a connection failure from 3 hours ago, and a served
	// certificate that Let's Encrypt back-dated by an hour (NotBefore = now - 1 h, so it
	// was issued now): the failure is older than the issuance.
	g.failEvent(panelDom, "urn:ietf:params:acme:error:connection", now.Add(-3*time.Hour))
	g.trustPanel(panelDom, now.Add(-time.Hour))
	if e := g.routes.EvalPanel(context.Background()); !e.TrustedForRedirects || e.Failure {
		t.Fatalf("%+v", e)
	}
	if dom, refuse := g.routes.RefuseSignIn(context.Background()); !refuse || dom != panelDom {
		t.Errorf("the sign-in refusal did not follow: %q %v", dom, refuse)
	}
	// A failure newer than both the certificate and any cert_obtained: no redirect, no refusal.
	g.failEvent(panelDom, "urn:ietf:params:acme:error:unauthorized", now.Add(10*time.Minute))
	if e := g.routes.EvalPanel(context.Background()); e.TrustedForRedirects || !e.Failure {
		t.Fatalf("%+v", e)
	}
	if _, refuse := g.routes.RefuseSignIn(context.Background()); refuse {
		t.Error("the sign-in stayed refused with a newer failure")
	}
	// A failure of another kind (a rate limit) does not count.
	g2 := newDomRig(t)
	g2.setPanel(panelDom)
	g2.trustPanel(panelDom, g2.clock().Add(-time.Hour))
	g2.failEvent(panelDom, "urn:ietf:params:acme:error:rateLimited", g2.clock().Add(10*time.Minute))
	if !g2.routes.EvalPanel(context.Background()).TrustedForRedirects {
		t.Error("a rate limit stopped the redirect")
	}
	// A cert_obtained after the failure restores it.
	if _, err := g.ds.RecordCertEvent(context.Background(), domainstore.CertEvent{Obtained: true, Identifier: panelDom, At: now.Add(20 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if !g.routes.EvalPanel(context.Background()).TrustedForRedirects {
		t.Error("a cert_obtained did not restore the redirect")
	}
}

func TestNothingIsTrustedUntilTheDomainIsCommitted(t *testing.T) {
	g := newDomRig(t)
	g.px.configErr = func(agentops.ApplyArgs) string { return "no" }
	g.setPanel(panelDom)
	g.trustPanel(panelDom, g.clock().Add(-time.Hour))
	if e := g.routes.EvalPanel(context.Background()); e.TrustedForRedirects || e.Trusted {
		t.Errorf("a domain the proxy never loaded was trusted: %+v", e)
	}
	if st := g.panelStatus(); st.Applied || st.TrustedForRedirects {
		t.Errorf("%+v", st)
	}
}

func TestReSecureChecklistRaisedWithoutAnEvent(t *testing.T) {
	g := newDomRig(t)
	g.setPanel(panelDom)
	if st := g.panelStatus(); st.Checklist != nil {
		t.Fatalf("a checklist before the certificate is trusted: %+v", st.Checklist)
	}
	// No cert_obtained event at all: a panel.status read finds the certificate trusted.
	g.trustPanel(panelDom, g.clock().Add(-time.Hour))
	st := g.panelStatus()
	if st.Checklist == nil || !st.Checklist.Pending || len(st.Checklist.Items) != 4 || !strings.Contains(st.Checklist.Message, "https://"+panelDom) {
		t.Fatalf("%+v", st.Checklist)
	}
	if g.routes.ChecklistState(context.Background()) != ChecklistPending {
		t.Error("meta.totp_reenrol is not pending")
	}
}

func TestReSecureChecklistRaisedByTheSignInRefusalCheck(t *testing.T) {
	g := newDomRig(t)
	g.setPanel(panelDom)
	g.trustPanel(panelDom, g.clock().Add(-time.Hour))
	if _, refuse := g.routes.RefuseSignIn(context.Background()); !refuse {
		t.Fatal("not refused")
	}
	if g.routes.ChecklistState(context.Background()) != ChecklistPending {
		t.Error("the refusal check did not raise the checklist")
	}
}

func TestReSecureChecklistRaisedOnTrustedEvenWithKeepIP(t *testing.T) {
	g := newDomRig(t)
	g.setPanel(panelDom)
	g.must(g.user(true), "panel.set_keep_ip", KeepIPIn{On: true})
	g.trustPanel(panelDom, g.clock().Add(-time.Hour))
	st := g.panelStatus()
	if st.TrustedForRedirects || !st.KeepIP || st.KeepIPSource != KeepIPSwitch {
		t.Errorf("%+v", st)
	}
	if st.Checklist == nil || !st.Checklist.Pending {
		t.Errorf("keep-IP stopped the checklist: %+v", st.Checklist)
	}
}

func TestReSecureChecklistClearsOnlyAfterReenrolOnThePanelDomain(t *testing.T) {
	g := newDomRig(t)
	g.setPanel(panelDom)
	g.trustPanel(panelDom, g.clock().Add(-time.Hour))
	g.panelStatus() // raises it
	ctx := context.Background()
	// Re-enrolled on the IP address, on localhost, on no host: still pending.
	for _, h := range []string{"203.0.113.5", "localhost", "", "panel.lan"} {
		g.routes.ReenrolledOn(ctx, h)
		if g.routes.ChecklistState(ctx) != ChecklistPending {
			t.Fatalf("host %q cleared the checklist", h)
		}
	}
	// On the panel domain, but the certificate is not trusted (any more): still pending.
	g.setStatus(panelDom, agentops.HostCertStatus{Source: "none"})
	g.routes.ReenrollBegun(ctx, panelDom)
	g.routes.ReenrolledOn(ctx, panelDom)
	if g.routes.ChecklistState(ctx) != ChecklistPending {
		t.Fatal("cleared without a trusted certificate")
	}
	g.trustPanel(panelDom, g.clock().Add(-time.Hour))
	g.routes.ReenrollBegun(ctx, panelDom)
	g.routes.ReenrolledOn(ctx, panelDom)
	if g.routes.ChecklistState(ctx) != ChecklistDone {
		t.Fatal("not cleared after re-enrolling on the panel domain")
	}
	if st := g.panelStatus(); st.Checklist == nil || st.Checklist.Pending {
		t.Errorf("%+v", st.Checklist)
	}
	// Done is not raised again by the next evaluation.
	g.panelStatus()
	if g.routes.ChecklistState(ctx) != ChecklistDone {
		t.Error("the checklist came back")
	}
}

func TestReSecureChecklistDismissIsAuditedAndSessionOnly(t *testing.T) {
	g := newDomRig(t)
	g.setPanel(panelDom)
	g.trustPanel(panelDom, g.clock().Add(-time.Hour))
	g.panelStatus()
	if _, err := g.invoke(domAdmin, "auth.totp_reenrol_dismiss", struct{}{}); err == nil {
		t.Error("a token dismissed the checklist")
	}
	var de *actions.DeniedError
	if _, err := g.invoke(g.user(false), "auth.totp_reenrol_dismiss", struct{}{}); !errors.As(err, &de) {
		t.Errorf("a session without a recent code dismissed the checklist: %v", err)
	}
	if g.routes.ChecklistState(context.Background()) != ChecklistPending {
		t.Fatal("a refused dismissal changed the checklist")
	}
	g.must(g.user(true), "auth.totp_reenrol_dismiss", struct{}{})
	if g.routes.ChecklistState(context.Background()) != ChecklistDismissed {
		t.Error("not dismissed")
	}
	if g.auditRows(`action = 'auth.totp_reenrol_dismiss' AND phase = 'intent'`) != 1 {
		t.Error("the dismissal is not audited")
	}
	if _, err := g.invoke(g.user(true), "auth.totp_reenrol_dismiss", struct{}{}); !errors.Is(err, actions.ErrConflict) {
		t.Errorf("a second dismissal: %v", err)
	}
	g.panelStatus()
	if g.routes.ChecklistState(context.Background()) != ChecklistDismissed {
		t.Error("a dismissed checklist was raised again")
	}
	// A new panel domain starts over.
	g.setPanel("new.example.com")
	if g.routes.ChecklistState(context.Background()) != "" {
		t.Error("changing the domain kept the old checklist state")
	}
}

func TestKeepIPSwitchAndFlag(t *testing.T) {
	g := newDomRig(t)
	g.setPanel(panelDom)
	loads := func() int { return len(g.px.calls()) }
	out := g.must(g.user(true), "panel.set_keep_ip", KeepIPIn{On: true}).(KeepIPOut)
	if !out.KeepIP || out.KeepIPSource != KeepIPSwitch || !out.Applied {
		t.Fatalf("%+v", out)
	}
	last := g.px.calls()[loads()-1]
	if last.Panel == nil || !last.Panel.KeepIP || last.Panel.Domain != panelDom {
		t.Fatalf("the proxy was not told: %+v", last.Panel)
	}
	// The switch is a table change: the TLS part key is the same, so the agent loads nothing.
	if k1, k2 := (domainPart{specs: g.px.calls()[loads()-2].Domains, panel: g.px.calls()[loads()-2].Panel, acme: g.px.calls()[loads()-2].ACME}).tlsKey(),
		(domainPart{specs: last.Domains, panel: last.Panel, acme: last.ACME}).tlsKey(); k1 != k2 {
		t.Error("the keep-IP switch changed the TLS part key")
	}
	off := g.must(g.user(true), "panel.set_keep_ip", KeepIPIn{On: false}).(KeepIPOut)
	if off.KeepIP {
		t.Errorf("%+v", off)
	}
	// With the flag set the switch cannot turn it off.
	f := newDomRigCfg(t, func(c *DomainConfig) { c.KeepIPFlag = true })
	f.setPanel(panelDom)
	st := f.panelStatus()
	if !st.KeepIP || st.KeepIPSource != KeepIPFlag {
		t.Fatalf("%+v", st)
	}
	o := f.must(f.user(true), "panel.set_keep_ip", KeepIPIn{On: false}).(KeepIPOut)
	if !o.KeepIP || o.KeepIPSource != KeepIPFlag || !strings.Contains(o.Notice, "--panel-keep-ip") {
		t.Errorf("%+v", o)
	}
	if c := f.px.calls(); c[len(c)-1].Panel == nil || !c[len(c)-1].Panel.KeepIP {
		t.Error("the flag was not sent to the proxy")
	}
	// Keep-IP keeps the redirect and the refusal off even with a trusted certificate.
	f.trustPanel(panelDom, f.clock().Add(-time.Hour))
	if f.routes.EvalPanel(context.Background()).TrustedForRedirects {
		t.Error("keep-IP did not stop the redirect")
	}
}

func TestKeepIPFlagIsRecordedBySystemOnly(t *testing.T) {
	g := newDomRig(t)
	if _, err := g.invoke(domAdmin, "panel.record_keep_ip_flag", KeepIPFlagIn{On: true}); err == nil {
		t.Error("a token ran the system action")
	}
	if _, err := g.invoke(g.user(true), "panel.record_keep_ip_flag", KeepIPFlagIn{On: true}); err == nil {
		t.Error("a session ran the system action")
	}
	if _, err := g.inv.Invoke(context.Background(), "panel.record_keep_ip_flag", []byte(`{"on":true}`), actions.Options{}); err != nil {
		t.Fatal(err)
	}
	if g.auditRows(`action = 'panel.record_keep_ip_flag' AND phase = 'intent'`) != 1 {
		t.Error("not audited")
	}
}

func TestPanelDomainCannotBeAnAppDomainOrAPanelHost(t *testing.T) {
	g := newDomRigCfg(t, func(c *DomainConfig) { c.PanelHosts = func() []string { return []string{"panel.lan.example.com"} } })
	g.add("app.example.com")
	for _, bad := range []string{"app.example.com", "panel.lan.example.com", "203.0.113.5", "[2001:db8::1]", "localhost", "foo.local", "*.example.com", "single"} {
		if _, err := g.invoke(g.user(true), "panel.set_domain", PanelDomainIn{Domain: bad}); err == nil {
			t.Errorf("%q was accepted as the panel domain", bad)
		}
	}
	g.setPanel(panelDom)
	// The other way: an app domain with the panel domain's name.
	if _, err := g.invoke(domAdmin, "domains.add", DomainAddIn{Service: "p/web", Name: panelDom}); !errors.Is(err, actions.ErrConflict) {
		t.Errorf("an app domain took the panel's name: %v", err)
	}
	// The panel row is not an app domain: not listed, not removable, not movable.
	list := g.must(domReadTok, "domains.list", DomainListIn{}).(DomainsOut)
	for _, d := range list.Domains {
		if d.Name == panelDom {
			t.Error("the panel domain is in domains.list")
		}
	}
	if _, err := g.invoke(g.user(true), "domains.remove", DomainRefIn{Name: panelDom}); err == nil {
		t.Error("domains.remove removed the panel domain")
	}
	if _, ok, _ := g.ds.GetPanel(context.Background()); !ok {
		t.Error("the panel row is gone")
	}
}

func TestPanelDomainCountsInTheCapButAReplacementIsNeverRefused(t *testing.T) {
	g := newDomRig(t)
	for i := 0; i < domains.MaxTotal; i++ {
		mustExec(t, g.st, fmt.Sprintf(`INSERT INTO domains(name, kind, service_id, created_at) VALUES ('n%03d.example.com', 'app', %d, 'x')`, i, g.svc2))
	}
	// A new panel row would be the 201st: refused with the cap's own message.
	_, err := g.invoke(g.user(true), "panel.set_domain", PanelDomainIn{Domain: panelDom})
	if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "200") {
		t.Fatalf("%v", err)
	}
	// Make room, set it, fill up again: replacing and clearing it still work.
	mustExec(t, g.st, `DELETE FROM domains WHERE name = 'n000.example.com'`)
	g.setPanel(panelDom)
	mustExec(t, g.st, `INSERT INTO domains(name, kind, service_id, created_at) VALUES ('full.example.com', 'app', ?, 'x')`, g.svc2)
	if out := g.setPanel("other.example.com"); out.Domain != "other.example.com" {
		t.Errorf("a replacement was refused by the cap: %+v", out)
	}
	g.must(g.user(true), "panel.set_domain", PanelDomainIn{})
}

func TestPanelDomainEventsNeverQueueAPause(t *testing.T) {
	g := newDomRig(t)
	g.setPanel(panelDom)
	for i := 0; i < 4; i++ {
		g.failEvent(panelDom, "urn:ietf:params:acme:error:connection", g.clock().Add(time.Duration(i)*time.Minute))
	}
	// The row records the error, and no pause job is queued for the panel name.
	if r := g.domain(panelDom); r.CertErrorCode != domains.CodeConnection {
		t.Errorf("%+v", r)
	}
	if n := g.countJobs(); n != 0 {
		t.Errorf("%d job rows for a panel domain failure", n)
	}
	// An app domain failing the same way does queue one.
	g.add("a.example.com")
	for i := 0; i < 3; i++ {
		g.failEvent("a.example.com", "urn:ietf:params:acme:error:connection", g.clock().Add(time.Duration(i)*time.Minute))
	}
	if n := g.countJobs(); n != 1 {
		t.Errorf("%d job rows after an app domain failed", n)
	}
}

func TestPanelStatusShowsTheCertificateStateAndNeverASecret(t *testing.T) {
	g := newDomRig(t)
	if st := g.panelStatus(); st.Domain != "" || st.KeepIPSource != KeepIPNone || st.Checklist != nil {
		t.Errorf("%+v", st)
	}
	g.setPanel(panelDom)
	if st := g.panelStatus(); st.State != domains.StateSettingUp && st.State != domains.StateUnknown {
		t.Errorf("a panel domain with no certificate yet is %q", st.State)
	}
	g.trustPanel(panelDom, g.clock().Add(-time.Hour))
	st := g.panelStatus()
	if st.State != domains.StateSecure || !st.Trusted || !st.TrustedForRedirects {
		t.Errorf("%+v", st)
	}
	g.setStatus(panelDom, agentops.HostCertStatus{Source: "managed", Present: true, Trusted: false})
	if st := g.panelStatus(); st.State != domains.StateNotPublic {
		t.Errorf("an untrusted certificate is %q", st.State)
	}
}

func (g *domRig) countJobs() int {
	var n int
	if err := g.st.R.QueryRow(`SELECT count(*) FROM jobs`).Scan(&n); err != nil {
		g.t.Fatal(err)
	}
	return n
}

func (g *domRig) auditRows(where string) int {
	var n int
	if err := g.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE ` + where).Scan(&n); err != nil {
		g.t.Fatal(err)
	}
	return n
}

// ---- the review fixes of Revision 10 ----

func TestLaterErrorDoesNotEraseTheRedirectFailure(t *testing.T) {
	g := newDomRig(t)
	g.setPanel(panelDom)
	now := g.clock()
	g.trustPanel(panelDom, now.Add(-time.Hour)) // back-dated: issued now
	g.failEvent(panelDom, "urn:ietf:params:acme:error:unauthorized", now.Add(10*time.Minute))
	if g.routes.EvalPanel(context.Background()).TrustedForRedirects {
		t.Fatal("the failure did not stop the redirect")
	}
	// A later error of another kind overwrites the row's last error, not the failure.
	g.failEvent(panelDom, "urn:ietf:params:acme:error:rateLimited", now.Add(20*time.Minute))
	if r := g.domain(panelDom); r.CertErrorCode != domains.CodeRateLimited {
		t.Fatalf("the row's last error is %q", r.CertErrorCode)
	}
	if e := g.routes.EvalPanel(context.Background()); e.TrustedForRedirects || !e.Failure {
		t.Fatalf("a later rate limit erased the failure: %+v", e)
	}
	if _, refuse := g.routes.RefuseSignIn(context.Background()); refuse {
		t.Error("the IP sign-in stayed refused after a later rate limit")
	}
	// After an agent restart only the seed is left: the next part carries the failure time.
	g.add("seed.example.com")
	last := g.px.calls()[len(g.px.calls())-1]
	if last.Panel == nil || last.Panel.FailedAt == "" {
		t.Fatalf("the agent seed lost the failure: %+v", last.Panel)
	}
	if want := now.Add(10 * time.Minute).UTC().Format(time.RFC3339Nano); last.Panel.FailedAt != want {
		t.Errorf("the seed is %s, want the unauthorized failure %s", last.Panel.FailedAt, want)
	}
	// A cert_obtained clears it; so does a change of the panel domain.
	if _, err := g.ds.RecordCertEvent(context.Background(), domainstore.CertEvent{Obtained: true, Identifier: panelDom, At: now.Add(30 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if at, _ := g.ds.PanelRedirectFailedAt(context.Background()); !at.IsZero() {
		t.Error("a cert_obtained did not clear the failure")
	}
	g.failEvent(panelDom, "urn:ietf:params:acme:error:connection", now.Add(40*time.Minute))
	g.setPanel("other.example.com")
	if at, _ := g.ds.PanelRedirectFailedAt(context.Background()); !at.IsZero() {
		t.Error("a new panel domain kept the old failure")
	}
}

func TestBackDatedCertificateCountsFromItsIssuance(t *testing.T) {
	g := newDomRig(t)
	g.setPanel(panelDom)
	now := g.clock()
	g.trustPanel(panelDom, now.Add(-time.Hour))
	// Failures of the series that ended in this certificate came in the hour before it was
	// issued: newer than its NotBefore, older than its issuance.
	g.failEvent(panelDom, "urn:ietf:params:acme:error:connection", now.Add(-30*time.Minute))
	if !g.routes.EvalPanel(context.Background()).TrustedForRedirects {
		t.Error("a failure from before the issuance kept the redirect off")
	}
	g.failEvent(panelDom, "urn:ietf:params:acme:error:connection", now.Add(time.Minute))
	if g.routes.EvalPanel(context.Background()).TrustedForRedirects {
		t.Error("a failure after the issuance did not stop the redirect")
	}
}

// The panel name goes through the restart budget like an app name: the third load within
// the window pauses it (in that load, with the part's Panel.Paused set), nothing redirects
// or refuses while it is paused, the resume job un-pauses it, and the pause job never
// touches it.
func TestPanelDomainIsBudgetedAndPausedLikeAnAppName(t *testing.T) {
	g := newDomRig(t)
	g.setPanel(panelDom) // load 1: restart 1
	g.add("a1.example.com")
	last := func() *agentops.PanelSpec { c := g.px.calls(); return c[len(c)-1].Panel }
	if last() == nil || last().Paused {
		t.Fatalf("paused too early: %+v", last())
	}
	g.add("a2.example.com") // load 3: the panel name already has 2 restarts
	if last() == nil || !last().Paused || last().Domain != panelDom {
		t.Fatalf("the third load did not pause the panel name: %+v", last())
	}
	row := g.domain(panelDom)
	if !row.AcmePaused || row.PausedUntil == "" {
		t.Fatalf("%+v", row)
	}
	if st := g.panelStatus(); st.State != domains.StatePaused {
		t.Errorf("the panel domain's state is %q, want paused", st.State)
	}
	// Still a panel host, nothing redirects or is refused while it has no certificate.
	if g.routes.PanelDomain() != panelDom {
		t.Error("a paused panel domain left the allowlist")
	}
	if g.routes.EvalPanel(context.Background()).TrustedForRedirects {
		t.Error("a paused panel domain redirects")
	}
	// Later loads keep it paused, with no new restart row.
	g.add("a3.example.com")
	if !last().Paused {
		t.Error("a later load un-paused it")
	}
	// The pause job never pauses or touches the panel row.
	if _, err := g.sys("domains.pause_acme"); err != nil {
		t.Fatal(err)
	}
	if !g.domain(panelDom).AcmePaused {
		t.Error("the pause job changed the panel row")
	}
	// The resume job un-pauses it by name once due.
	g.advance(25 * time.Hour)
	if _, err := g.sys("domains.resume_acme"); err != nil {
		t.Fatal(err)
	}
	if g.domain(panelDom).AcmePaused || last().Paused {
		t.Errorf("the resume job did not un-pause the panel name: %+v %v", g.domain(panelDom).AcmePaused, last())
	}
}

func TestPanelVerdictIsCachedAndKeptWhenTheAgentCannotAnswer(t *testing.T) {
	var calls atomic.Int64
	var fail atomic.Bool
	var rig *domRig
	rig = newDomRigCfg(t, func(c *DomainConfig) {
		inner := c.Status
		c.Status = func(ctx context.Context, names []string) ([]agentops.HostCertStatus, error) {
			if len(names) == 1 && names[0] == panelDom { // the panel verdict's question; the budget asks for names too
				calls.Add(1)
			}
			if fail.Load() {
				return nil, errors.New("the agent did not answer")
			}
			return inner(ctx, names)
		}
	})
	g := rig
	g.setPanel(panelDom)
	// No verdict yet and the agent cannot answer: not trusted (documented).
	fail.Store(true)
	if g.routes.EvalPanel(context.Background()).TrustedForRedirects {
		t.Fatal("trusted with no verdict")
	}
	fail.Store(false)
	g.trustPanel(panelDom, g.clock().Add(-time.Hour))
	calls.Store(0)
	for i := 0; i < 50; i++ {
		if _, refuse := g.routes.RefuseSignIn(context.Background()); !refuse {
			t.Fatal("not refused")
		}
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("%d agent questions for 50 checks, want 1", n)
	}
	// A load, then a certificate event, each make the next check ask again.
	g.add("x.example.com")
	g.routes.RefuseSignIn(context.Background())
	if n := calls.Load(); n != 2 {
		t.Errorf("after a load: %d questions, want 2", n)
	}
	ev := fmt.Sprintf(`{"kind":"failed","identifier":"x.example.com","problem_type":"urn:ietf:params:acme:error:connection","at":%q}`, g.clock().Format(time.RFC3339Nano))
	if _, err := g.inv.Invoke(context.Background(), "domains.record_cert_event", []byte(ev), actions.Options{}); err != nil {
		t.Fatal(err)
	}
	g.routes.RefuseSignIn(context.Background())
	if n := calls.Load(); n != 3 {
		t.Errorf("after a certificate event: %d questions, want 3", n)
	}
	// The agent stops answering: the last known verdict stays (no reopening of the IP
	// sign-in), and the cache does not keep a failed answer as fresh.
	fail.Store(true)
	g.routes.dom.invalidatePanel()
	if _, refuse := g.routes.RefuseSignIn(context.Background()); !refuse {
		t.Error("an agent hiccup reopened the IP sign-in")
	}
	if st := g.panelStatus(); !st.Trusted {
		t.Error("an agent hiccup made the panel certificate untrusted")
	}
	fail.Store(false)
	g.setStatus(panelDom, agentops.HostCertStatus{Source: "managed", Present: true, Trusted: false})
	if _, refuse := g.routes.RefuseSignIn(context.Background()); refuse {
		t.Error("a real change of the verdict was not seen")
	}
}

func TestChecklistCountsOnlyAnEnrolmentBegunOnThePanelDomain(t *testing.T) {
	g := newDomRig(t)
	g.setPanel(panelDom)
	g.trustPanel(panelDom, g.clock().Add(-time.Hour))
	g.panelStatus() // raises it
	ctx := context.Background()
	// Begun over the IP address, confirmed at the domain: the QR code was seen on the
	// watched connection, so it does not count.
	g.routes.ReenrollBegun(ctx, "203.0.113.5")
	g.routes.ReenrolledOn(ctx, panelDom)
	if g.routes.ChecklistState(ctx) != ChecklistPending {
		t.Fatal("an enrolment begun on the IP address cleared the checklist")
	}
	// No begin recorded at all: not counted either.
	g.routes.ReenrolledOn(ctx, panelDom)
	if g.routes.ChecklistState(ctx) != ChecklistPending {
		t.Fatal("a confirm with no recorded begin cleared the checklist")
	}
	// Begun and confirmed at the domain.
	g.routes.ReenrollBegun(ctx, panelDom)
	g.routes.ReenrolledOn(ctx, panelDom)
	if g.routes.ChecklistState(ctx) != ChecklistDone {
		t.Error("an enrolment begun and confirmed at the domain did not clear it")
	}
}

func TestDismissingTheChecklistIsRefusedToTokensAndStaleSessions(t *testing.T) {
	g := newDomRig(t)
	g.setPanel(panelDom)
	g.trustPanel(panelDom, g.clock().Add(-time.Hour))
	g.panelStatus()
	for _, a := range []actions.Actor{domAdmin, domWrite, domMCP, g.user(false)} {
		if _, err := g.invoke(a, "auth.totp_reenrol_dismiss", struct{}{}); err == nil {
			t.Errorf("%v dismissed the checklist", a.Kind())
		}
	}
	if g.routes.ChecklistState(context.Background()) != ChecklistPending {
		t.Error("a refused dismissal changed the checklist")
	}
}

// The install-wide pause job looks at app names only: a panel row with enough recent
// failures to qualify is left alone (its pause is the restart budget's, in a load).
func TestPauseJobNeverPausesThePanelRow(t *testing.T) {
	g := newDomRig(t)
	g.setPanel(panelDom)
	for i := 0; i < 4; i++ {
		g.failEvent(panelDom, "urn:ietf:params:acme:error:connection", g.clock().Add(time.Duration(i)*time.Minute))
	}
	g.add("other.example.com")
	for i := 0; i < 3; i++ {
		g.failEvent("other.example.com", "urn:ietf:params:acme:error:connection", g.clock().Add(time.Duration(i)*time.Minute))
	}
	// The body of the job, before any load (a load's own budget may pause the panel name).
	names, err := g.ds.PauseEligible(context.Background(), map[string]bool{})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if n == panelDom {
			t.Error("the pause job paused the panel row")
		}
	}
	if g.domain(panelDom).AcmePaused {
		t.Error("the panel row is paused")
	}
	if !g.domain("other.example.com").AcmePaused {
		t.Error("the pause job did not pause the failing app name (the test is not exercising the job)")
	}
}

func TestPanelStatusNotAfter(t *testing.T) {
	g := newDomRig(t)
	if st := g.panelStatus(); st.NotAfter != "" {
		t.Errorf("no panel domain: not_after %q", st.NotAfter)
	}
	g.setPanel(panelDom)
	if st := g.panelStatus(); st.NotAfter != "" {
		t.Errorf("the proxy does not know the date: not_after %q", st.NotAfter)
	}
	nb := g.clock().Add(-time.Hour)
	g.trustPanel(panelDom, nb)
	st := g.panelStatus()
	want := nb.Add(90 * 24 * time.Hour).UTC().Format(time.RFC3339)
	if st.NotAfter != want {
		t.Fatalf("not_after %q, want %q", st.NotAfter, want)
	}
	raw, _ := json.Marshal(st)
	if !strings.Contains(string(raw), `"not_after":"`+want+`"`) {
		t.Errorf("%s", raw)
	}
	// Without a date the key is absent, not empty.
	g.setStatus(panelDom, agentops.HostCertStatus{Source: "managed", Present: true, Trusted: true})
	if raw, _ := json.Marshal(g.panelStatus()); strings.Contains(string(raw), "not_after") {
		t.Errorf("%s", raw)
	}
}
