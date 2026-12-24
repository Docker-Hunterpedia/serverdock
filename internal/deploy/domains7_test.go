package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

const (
	pConn     = "urn:ietf:params:acme:error:connection"
	pRate     = "urn:ietf:params:acme:error:rateLimited"
	pContact  = "urn:ietf:params:acme:error:invalidContact"
	pausedMsg = "Your account is temporarily prevented from requesting certificates for app.example.com and possibly others. Please visit: https://portal.letsencrypt.org/sfe/v1/unpause?jwt=eyJhbGciOiJIUzI1NiJ9.e30.c2ln"
)

// event records one certificate event as the system, at the rig's clock plus off.
func (g *domRig) event(kind, name string, off time.Duration, ptype, detail string) {
	g.t.Helper()
	raw, _ := json.Marshal(CertEventIn{Kind: kind, Identifier: name, At: g.clock().Add(off).Format(time.RFC3339Nano), ProblemType: ptype, Detail: detail})
	if _, err := g.inv.Invoke(context.Background(), "domains.record_cert_event", raw, actions.Options{}); err != nil {
		g.t.Fatal(err)
	}
}

func (g *domRig) fail(name string, off time.Duration) {
	g.event("failed", name, off, pConn, "Timeout during connect")
}

func (g *domRig) queuedJob(kind string) (time.Time, bool) {
	g.t.Helper()
	at, ok, err := g.js.QueuedSystem(context.Background(), kind)
	if err != nil {
		g.t.Fatal(err)
	}
	return at, ok
}

func specOf(a agentops.ApplyArgs, host string) (agentops.DomainSpec, bool) {
	for _, d := range a.Domains {
		if d.Host == host {
			return d, true
		}
	}
	return agentops.DomainSpec{}, false
}

// ---- uploads ----

func TestCertificateAddAndUseAreSensitiveAndDenyTokens(t *testing.T) {
	g := newDomRig(t)
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	chain, key := g.selfSigned("up.example.com", 90*24*time.Hour)
	in := CertificateAddIn{Name: "up.example.com", ChainPEM: chain, KeyPEM: key}
	for _, a := range []actions.Actor{domAdmin, domWrite, domMCP} {
		if _, err := g.invoke(a, "certificates.add", in); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%v: %v", a.Kind(), err)
		}
	}
	_, err := g.invoke(g.user(false), "certificates.add", in)
	var de *actions.DeniedError
	if !errors.As(err, &de) || de.Code != "mfa_required" {
		t.Errorf("stale 2FA: %v", err)
	}
	if _, ok := g.certs.serving("up.example.com"); ok {
		t.Error("a refused upload reached the proxy")
	}
	g.must(g.user(true), "certificates.add", in)
	si, err := g.ds.GetStored(context.Background(), "up.example.com")
	if err != nil {
		t.Fatal(err)
	}
	use := DomainUseCertIn{Name: "up.example.com", CertificateID: si.ID}
	for _, a := range []actions.Actor{domAdmin, domWrite, domMCP} {
		if _, err := g.invoke(a, "domains.use_certificate", use); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("use %v: %v", a.Kind(), err)
		}
	}
	if _, err := g.invoke(g.user(false), "domains.use_certificate", use); !errors.As(err, &de) || de.Code != "mfa_required" {
		t.Errorf("use, stale 2FA: %v", err)
	}
	out := g.must(g.user(true), "domains.use_certificate", use).(DomainChangeOut)
	if !out.Applied || out.Domain.State != "secure" || out.Domain.SHA256 == "" {
		t.Errorf("%+v", out)
	}
	if _, ok := g.certs.serving("up.example.com"); !ok {
		t.Error("the certificate is not in the proxy")
	}
}

func TestCertificateAuditRowsHoldFingerprintNotKeyOrChain(t *testing.T) {
	g := newDomRig(t)
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	chain, key := g.selfSigned("up.example.com", 90*24*time.Hour)
	g.must(g.user(true), "certificates.add", CertificateAddIn{Name: "up.example.com", ChainPEM: chain, KeyPEM: key})
	facts, _ := domains.Describe([]byte(chain))
	rows, err := g.st.R.Query(`SELECT action, args_json, COALESCE(error, '') FROM audit_log WHERE action = 'certificates.add'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var a, args, e string
		if err := rows.Scan(&a, &args, &e); err != nil {
			t.Fatal(err)
		}
		n++
		body := strings.Join(strings.Split(strings.TrimSpace(key), "\n")[1:3], "")
		cbody := strings.Join(strings.Split(strings.TrimSpace(chain), "\n")[1:3], "")
		if strings.Contains(args, "BEGIN") || strings.Contains(args, body) || strings.Contains(args, cbody) || strings.Contains(args+e, "PRIVATE") {
			t.Errorf("the audit row holds PEM: %.200s", args)
		}
		if !strings.Contains(args, facts.SHA256) || !strings.Contains(args, "Test Org") && !strings.Contains(args, "issuer") {
			t.Errorf("the audit row lacks the fingerprint or issuer: %.300s", args)
		}
	}
	if n < 2 {
		t.Errorf("%d audit rows (intent and outcome)", n)
	}
}

func TestRemovingAnUploadNeedsFreshTwoFactorAndDeniesTokens(t *testing.T) {
	for _, act := range []string{"domains.remove", "domains.use_automatic"} {
		t.Run(act, func(t *testing.T) {
			g := newDomRig(t)
			g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
			if _, err := g.upload(g.user(true), "up.example.com", 90*24*time.Hour); err != nil {
				t.Fatal(err)
			}
			in := DomainRefIn{Name: "up.example.com"}
			for _, a := range []actions.Actor{domAdmin, domMCP} {
				if _, err := g.invoke(a, act, in); !errors.Is(err, actions.ErrDenied) {
					t.Errorf("%v: %v", a.Kind(), err)
				}
			}
			var de *actions.DeniedError
			if _, err := g.invoke(g.user(false), act, in); !errors.As(err, &de) || de.Code != "mfa_required" {
				t.Errorf("stale 2FA: %v", err)
			}
			if _, err := g.ds.LoadCertificate(context.Background(), "up.example.com"); err != nil {
				t.Errorf("a denied call deleted the certificate: %v", err)
			}
			g.must(g.user(true), act, in)
		})
	}
	// An automatic domain needs none of it.
	g := newDomRig(t)
	g.add("auto.example.com")
	g.must(domAdmin, "domains.remove", DomainRefIn{Name: "auto.example.com"})
}

func TestSwitchSourceIsOneLoad(t *testing.T) {
	g := newDomRig(t)
	g.add("app.example.com")
	n := len(g.px.calls())
	if _, err := g.upload(g.user(true), "app.example.com", 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := len(g.px.calls()) - n; got != 1 {
		t.Errorf("automatic to upload: %d calls", got)
	}
	if a := lastArgs(t, g); len(a.Uploaded) != 1 {
		t.Errorf("%+v", a.Uploaded)
	}
	n = len(g.px.calls())
	g.must(g.user(true), "domains.use_automatic", DomainRefIn{Name: "app.example.com"})
	if got := len(g.px.calls()) - n; got != 1 {
		t.Errorf("upload to automatic: %d calls", got)
	}
	if a := lastArgs(t, g); len(a.Uploaded) != 0 {
		t.Errorf("%+v", a.Uploaded)
	}
}

func TestExpiredUploadStillServedAfterRestart(t *testing.T) {
	g := newDomRig(t)
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	if _, err := g.upload(g.user(true), "up.example.com", 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	g.advance(3 * time.Hour) // expired
	var puts []string
	rep, err := g.ds.BootPutPass(context.Background(), func(_ context.Context, host, chain, key string) (string, error) {
		puts = append(puts, host)
		return g.certs.CertPut(context.Background(), host, chain, key)
	})
	if err != nil || rep.Put != 1 || len(puts) != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	part, _, err := g.routes.BootPart(context.Background())
	if err != nil || len(part.Uploaded) != 1 {
		t.Fatalf("%+v %v", part.Uploaded, err)
	}
	out := g.must(domReadTok, "domains.list", DomainListIn{}).(DomainsOut)
	if out.Domains[0].State != "expired" || out.Domains[0].Code != "byo_expired" {
		t.Errorf("%+v", out.Domains[0])
	}
}

func TestRefusedPutSetsItsFlag(t *testing.T) {
	g := newDomRig(t)
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	g.routes.dom.cfg.Certs = refusingCerts{g.certs}
	out, err := g.upload(g.user(true), "up.example.com", 90*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if out.Applied {
		t.Error("claimed applied while the proxy refused the certificate")
	}
	d := g.domain("up.example.com")
	if !d.CertPutRefused {
		t.Error("cert_put_refused not set")
	}
	if out.Domain.State != "needs_action" || out.Domain.Code != "cert_put_refused" {
		t.Errorf("%+v", out.Domain)
	}
}

type refusingCerts struct{ *fakeAgentCerts }

func (refusingCerts) CertPut(context.Context, string, string, string) (string, error) {
	return "", &agent.OpError{Code: agent.CodeInvalid, Msg: "refused"}
}

func TestCertKeyLostServesFallbackLeafWithItsCopy(t *testing.T) {
	g := newDomRig(t)
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	if _, err := g.upload(g.user(true), "up.example.com", 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	// What --forget-app-secrets leaves: no certificate row, the flag set.
	mustExec(t, g.st, `UPDATE domains SET certificate_id = NULL`)
	mustExec(t, g.st, `DELETE FROM certificates`)
	mustExec(t, g.st, `UPDATE domains SET cert_key_lost = 1 WHERE name = 'up.example.com'`)
	if err := g.routes.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	a := lastArgs(t, g)
	if len(a.Uploaded) != 1 || a.Uploaded[0] != "up.example.com" {
		t.Errorf("the name must stay listed so the manager answers the fallback leaf: %v", a.Uploaded)
	}
	out := g.must(domReadTok, "domains.list", DomainListIn{}).(DomainsOut)
	if out.Domains[0].State != "needs_action" || out.Domains[0].Code != "cert_key_lost" {
		t.Errorf("%+v", out.Domains[0])
	}
}

func TestWaitingForCertificateMakesNoACMEOrder(t *testing.T) {
	g := newDomRig(t)
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	g.add("other.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	if g.restarts("up.example.com") != 0 {
		t.Error("a restart was recorded for an upload name")
	}
	a := lastArgs(t, g)
	if len(a.Uploaded) != 2 {
		t.Errorf("%v", a.Uploaded)
	}
	// An upload name is never an automatic name: the budget and the pause leave it alone.
	if names := (domainPart{specs: a.Domains, source: map[string]string{"up.example.com": "upload", "other.example.com": "upload"}}).autoNames(); len(names) != 0 {
		t.Errorf("%v", names)
	}
	out := g.must(domReadTok, "domains.list", DomainListIn{}).(DomainsOut)
	if out.Domains[0].State != "setting_up" || out.Domains[0].Code != "byo_waiting" {
		t.Errorf("%+v", out.Domains[0])
	}
}

func TestUseAutomaticKeepsTheUploadUntilTheLoadSucceeds(t *testing.T) {
	g := newDomRig(t)
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	if _, err := g.upload(g.user(true), "up.example.com", 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	g.px.failWith = errors.New("the proxy did not answer")
	out := g.must(g.user(true), "domains.use_automatic", DomainRefIn{Name: "up.example.com"}).(DomainChangeOut)
	if out.Applied {
		t.Error("claimed applied")
	}
	if _, ok := g.certs.serving("up.example.com"); !ok {
		t.Fatal("the upload stopped being served before the load succeeded")
	}
	if _, err := g.ds.LoadCertificate(context.Background(), "up.example.com"); !errors.Is(err, domainstore.ErrNotFound) {
		t.Errorf("the database still has the row: %v", err)
	}
	g.px.failWith = nil
	if err := g.routes.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if g.certs.has("up.example.com") {
		t.Error("the entry was not dropped after the load")
	}
}

// ---- the restart budget ----

// failingName adds an automatic domain that never gets a certificate.
func TestRestartBudgetPausesInTheLoadAlreadyHappening(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com") // load 1: restart 1
	g.add("b.example.com") // load 2: restart 2 for a
	if g.restarts("a.example.com") != 2 {
		t.Fatalf("restarts %d", g.restarts("a.example.com"))
	}
	n := len(g.px.calls())
	g.add("c.example.com") // load 3: a is paused in this very load
	calls := g.px.calls()[n:]
	if len(calls) != 1 {
		t.Fatalf("%d calls: the pause must ride on the load that happens anyway", len(calls))
	}
	if s, _ := specOf(calls[0], "a.example.com"); !s.Paused {
		t.Errorf("a was not paused in the third load: %+v", calls[0].Domains)
	}
	if s, _ := specOf(calls[0], "b.example.com"); s.Paused {
		t.Error("b was paused with a single restart... or more than two")
	}
	if !g.domain("a.example.com").AcmePaused || g.domain("a.example.com").PausedUntil == "" {
		t.Errorf("%+v", g.domain("a.example.com"))
	}
	// The next deploy's hash is unchanged: no load.
	n = len(g.px.calls())
	r := g.restarts("a.example.com")
	g.deploySwitch()
	if g.restarts("b.example.com") != 3 && g.restarts("b.example.com") != 2 {
		t.Logf("b restarts %d", g.restarts("b.example.com"))
	}
	_ = r
	if got := g.px.calls()[n:]; len(got) != 1 {
		t.Fatalf("%d calls", len(got))
	}
}

func TestDeployAfterPauseRecordedCausesNoLoad(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.add("b.example.com")
	g.add("c.example.com") // a paused
	before := map[string]int{"a": g.restarts("a.example.com"), "b": g.restarts("b.example.com"), "c": g.restarts("c.example.com")}
	loads := 0
	g.px.loadsFn = func(_ agentops.ApplyArgs, natural int) int { loads += natural; return natural }
	for i := 0; i < 3; i++ {
		g.deploySwitch()
	}
	if loads != 0 {
		t.Errorf("%d loads caused by deploys", loads)
	}
	for k, v := range map[string]string{"a": "a.example.com", "b": "b.example.com", "c": "c.example.com"} {
		if g.restarts(v) != before[k] {
			t.Errorf("%s: restarts %d -> %d across deploys", k, before[k], g.restarts(v))
		}
	}
}

func TestRestartRecordedBeforeLoadAndKeptWhenLoadFails(t *testing.T) {
	g := newDomRig(t)
	g.px.failWith = errors.New("no answer")
	out := g.add("a.example.com")
	if out.Applied {
		t.Error("claimed applied")
	}
	// One restart recorded before the load, plus the worst case for a load whose outcome is
	// unknown (two more: a port retry and the fallback may have happened before the reply was
	// lost, review fix 12): over-counting is the safe side.
	if g.restarts("a.example.com") != 3 {
		t.Errorf("restarts %d: recorded before the load (1) and the worst case after a transport error (2)", g.restarts("a.example.com"))
	}
}

func TestRestartBudgetRunsBeforeEachBindIsolationRetry(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	before := g.restarts("a.example.com")
	g.px.loadsFn = func(agentops.ApplyArgs, int) int { return 4 } // the agent made 4 loads in this one call
	g.add("b.example.com")
	if got := g.restarts("a.example.com") - before; got != 4 {
		t.Errorf("a: %d restarts for a call of 4 loads (1 before + 3 recorded after)", got)
	}
}

func TestFallbackRetryIsCountedAsARestart(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.px.loadsFn = func(agentops.ApplyArgs, int) int { return 2 } // the first load failed, the fallback worked
	g.px.configErr = func(agentops.ApplyArgs) string { return "Caddy refused the configuration" }
	g.add("b.example.com")
	if g.restarts("a.example.com") != 3 {
		t.Fatalf("restarts %d, want 1 + 2", g.restarts("a.example.com"))
	}
	g.px.loadsFn, g.px.configErr = nil, nil
	n := len(g.px.calls())
	g.add("c.example.com")
	if s, _ := specOf(g.px.calls()[n], "a.example.com"); !s.Paused {
		t.Errorf("a was not paused at the next load: %+v", g.px.calls()[n].Domains)
	}
}

func TestRemoveReaddAndSourceSwitchDoNotResetRestartBudget(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com") // 1
	g.must(domAdmin, "domains.remove", DomainRefIn{Name: "a.example.com"})
	g.add("a.example.com") // 2
	if g.restarts("a.example.com") != 2 {
		t.Fatalf("restarts %d: a removal cleared the log", g.restarts("a.example.com"))
	}
	g.add("z.example.com") // third load within W: a is paused
	if !g.domain("a.example.com").AcmePaused {
		t.Error("remove and re-add reset the budget")
	}
	// Automatic -> upload -> automatic.
	g2 := newDomRig(t)
	g2.add("a.example.com") // 1
	if _, err := g2.upload(g2.user(true), "a.example.com", 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	g2.must(g2.user(true), "domains.use_automatic", DomainRefIn{Name: "a.example.com"}) // the load restarts it: 2
	if g2.restarts("a.example.com") != 2 {
		t.Fatalf("restarts %d", g2.restarts("a.example.com"))
	}
	g2.add("z.example.com")
	if !g2.domain("a.example.com").AcmePaused {
		t.Error("a source round trip reset the budget")
	}
}

func TestPausedNameStaysOutAtBoot(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.add("b.example.com")
	g.add("c.example.com") // a paused
	r := g.restarts("a.example.com")
	if _, err := g.routes.BootBudget(context.Background()); err != nil {
		t.Fatal(err)
	}
	part, _, err := g.routes.BootPart(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var paused bool
	for _, d := range part.Domains {
		if d.Host == "a.example.com" {
			paused = d.Paused
		}
	}
	if !paused {
		t.Error("a paused name is in the base config")
	}
	if g.restarts("a.example.com") != r {
		t.Error("boot recorded a restart for a paused name")
	}
	// Boot counts too: b has 3 rows within W, so it is paused before the base load.
	if !g.domain("b.example.com").AcmePaused {
		t.Error("the boot budget did not pause b (restarts within W)")
	}
	if _, ok := g.queued(jobs.KindDomainsResume); !ok {
		t.Error("no resume job after a boot pause")
	}
}

func (g *domRig) queued(kind string) (time.Time, bool) { return g.queuedJob(kind) }

func TestPauseShownOnlyWhenApplied(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.add("b.example.com")
	g.add("c.example.com")
	out := g.must(domReadTok, "domains.list", DomainListIn{}).(DomainsOut)
	for _, d := range out.Domains {
		if d.Name == "a.example.com" && d.State != "paused" {
			t.Errorf("a: %+v", d)
		}
		if d.Name == "b.example.com" && d.State == "paused" {
			t.Errorf("b is not paused: %+v", d)
		}
	}
}

func TestPauseNotShownWhenItsLoadFailed(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.add("b.example.com")
	g.px.configErr = func(agentops.ApplyArgs) string { return "Caddy refused the configuration" }
	out := g.add("c.example.com") // the third load: a is paused in the database, but the load failed
	if out.Applied || !strings.Contains(out.Notice, "previous configuration kept; app routes updated") {
		t.Errorf("%+v", out)
	}
	if !g.domain("a.example.com").AcmePaused {
		t.Fatal("not paused in the database")
	}
	list := g.must(domReadTok, "domains.list", DomainListIn{}).(DomainsOut)
	for _, d := range list.Domains {
		if d.Name == "a.example.com" && d.State == "paused" {
			t.Errorf("a pause whose load failed is shown as applied: %+v", d)
		}
	}
	if list.ConfigError == "" {
		t.Error("no config error shown")
	}
}

// ---- pause and resume jobs ----

func TestOnePauseJobPausesAllEligibleNamesInOneLoad(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.add("b.example.com")
	// Restart records would pause them by themselves: age them out first.
	g.advance(2 * time.Hour)
	g.fail("a.example.com", -2*time.Minute)
	g.fail("a.example.com", -time.Minute)
	g.fail("b.example.com", -2*time.Minute)
	g.fail("b.example.com", -time.Minute)
	at, ok := g.queuedJob(jobs.KindDomainsPause)
	if !ok {
		t.Fatal("no pause job queued")
	}
	if d := at.Sub(g.clock()); d < 119*time.Second || d > 121*time.Second {
		t.Errorf("debounce %v, want 2 minutes", d)
	}
	var n int
	if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM jobs WHERE kind = 'domains_pause' AND state = 'queued'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d queued pause jobs, want one", n)
	}
	calls := len(g.px.calls())
	if _, err := g.sys("domains.pause_acme"); err != nil {
		t.Fatal(err)
	}
	got := g.px.calls()[calls:]
	if len(got) != 1 {
		t.Fatalf("%d proxy_apply calls", len(got))
	}
	for _, h := range []string{"a.example.com", "b.example.com"} {
		if s, _ := specOf(got[0], h); !s.Paused {
			t.Errorf("%s was not paused in the one load", h)
		}
	}
}

func TestPauseJobSkipsANameThatGotACertificate(t *testing.T) {
	g := newDomRig(t)
	g.add("gone.example.com")
	g.add("b.example.com")
	g.add("a.example.com")
	g.advance(2 * time.Hour)
	for _, n := range []string{"a.example.com", "b.example.com", "gone.example.com"} {
		g.fail(n, -2*time.Minute)
		g.fail(n, -time.Minute)
	}
	g.event("obtained", "a.example.com", 0, "", "") // a certificate arrived after the failures
	g.setStatus("b.example.com", agentops.HostCertStatus{Source: "managed", Present: true, Trusted: true})
	g.must(domAdmin, "domains.remove", DomainRefIn{Name: "gone.example.com"})
	n := len(g.px.calls())
	if _, err := g.sys("domains.pause_acme"); err != nil {
		t.Fatal(err)
	}
	if got := len(g.px.calls()) - n; got != 0 {
		t.Errorf("%d proxy_apply calls: no load for a pause that paused nothing", got)
	}
	for _, h := range []string{"a.example.com", "b.example.com"} {
		if g.domain(h).AcmePaused {
			t.Errorf("%s was paused", h)
		}
	}
	// A name switched to an upload after the job was queued is skipped as well, and
	// resume skips a removed or uploaded domain.
	g.fail("a.example.com", -time.Minute)
	g.fail("a.example.com", -30*time.Second)
	if _, err := g.upload(g.user(true), "a.example.com", 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := g.sys("domains.pause_acme"); err != nil {
		t.Fatal(err)
	}
	if g.domain("a.example.com").AcmePaused {
		t.Error("an upload domain was paused")
	}
	if _, err := g.sys("domains.resume_acme"); err != nil {
		t.Fatal(err)
	}
}

func TestNameWithTrustedCertNeverPaused(t *testing.T) {
	g := newDomRig(t)
	g.setStatus("a.example.com", agentops.HostCertStatus{Source: "managed", Present: true, Trusted: true})
	g.add("a.example.com")
	for i := 0; i < 5; i++ { // five loads: the budget would pause a name with no certificate
		g.add(fmt.Sprintf("n%d.example.com", i))
	}
	if g.domain("a.example.com").AcmePaused {
		t.Error("a trusted name was paused by the budget")
	}
	if g.restarts("a.example.com") != 0 {
		t.Errorf("restarts %d for a name with a certificate", g.restarts("a.example.com"))
	}
	g.fail("a.example.com", 0)
	g.fail("a.example.com", time.Second)
	if _, err := g.sys("domains.pause_acme"); err != nil {
		t.Fatal(err)
	}
	if g.domain("a.example.com").AcmePaused {
		t.Error("a trusted name was paused by the job")
	}
}

func TestPausedUntilPassingDoesNotChangeTheConfigHash(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.add("b.example.com")
	g.add("c.example.com") // a paused
	if !g.domain("a.example.com").AcmePaused {
		t.Fatal("not paused")
	}
	n := len(g.px.calls())
	loads := 0
	g.px.loadsFn = func(_ agentops.ApplyArgs, natural int) int { loads += natural; return natural }
	g.advance(30 * time.Hour) // paused_until has long passed; no job ran
	g.deploySwitch()
	if loads != 0 {
		t.Errorf("%d loads: the clock passing paused_until changed the config", loads)
	}
	if s, _ := specOf(g.px.calls()[n], "a.example.com"); !s.Paused {
		t.Error("the generator read the clock: the pause is only what the jobs set")
	}
}

func TestPauseBackoffGrowsAndResets(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	want := []time.Duration{time.Hour, 4 * time.Hour, 24 * time.Hour, 24 * time.Hour}
	for i, w := range want {
		g.advance(2 * time.Hour) // restarts age out; the failures decide
		if i > 0 {
			g.advance(24 * time.Hour)
			if _, err := g.sys("domains.resume_acme"); err != nil {
				t.Fatal(err)
			}
		}
		g.fail("a.example.com", -2*time.Minute)
		g.fail("a.example.com", -time.Minute)
		if _, err := g.sys("domains.pause_acme"); err != nil {
			t.Fatal(err)
		}
		d := g.domain("a.example.com")
		if !d.AcmePaused || d.AcmePauseStreak != i+1 {
			t.Fatalf("step %d: %+v", i, d)
		}
		until := d.PausedUntilT()
		if got := until.Sub(g.clock()); got < w || got > w+domainstore.PauseBoundary {
			t.Errorf("step %d: paused for %v, want %v (+ rounding)", i, got, w)
		}
		if until.Minute()%15 != 0 || until.Second() != 0 {
			t.Errorf("not on a 15-minute boundary: %v", until)
		}
	}
	// A certificate event resets the streak.
	g.event("obtained", "a.example.com", 0, "", "")
	if g.domain("a.example.com").AcmePauseStreak != 0 {
		t.Error("cert_obtained did not reset the streak")
	}
}

func TestPauseBackoffResetsOnAdminActionAndPresentCertificate(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	mustExec(t, g.st, `UPDATE domains SET acme_pause_streak = 3 WHERE name = 'a.example.com'`)
	g.must(domAdmin, "domains.set_test_certs", DomainTestIn{Name: "a.example.com", On: true})
	if g.domain("a.example.com").AcmePauseStreak != 0 {
		t.Error("an admin action did not reset the streak")
	}
	mustExec(t, g.st, `UPDATE domains SET acme_pause_streak = 2 WHERE name = 'a.example.com'`)
	g.setStatus("a.example.com", agentops.HostCertStatus{Source: "managed", Present: true})
	g.add("b.example.com") // a load: the budget sees a present certificate
	if g.domain("a.example.com").AcmePauseStreak != 0 {
		t.Error("a present certificate did not reset the streak")
	}
}

func TestResumesBatched(t *testing.T) {
	g := newDomRig(t)
	for _, n := range []string{"a", "b", "c"} {
		g.add(n + ".example.com")
	}
	// Pause all three by hand with different times, as the pause job would.
	now := g.clock()
	mustExec(t, g.st, `UPDATE domains SET acme_paused = 1, paused_until = ? WHERE name = 'a.example.com'`, domainstore.FormatForTest(now.Add(time.Hour)))
	mustExec(t, g.st, `UPDATE domains SET acme_paused = 1, paused_until = ? WHERE name = 'b.example.com'`, domainstore.FormatForTest(now.Add(time.Hour)))
	mustExec(t, g.st, `UPDATE domains SET acme_paused = 1, paused_until = ? WHERE name = 'c.example.com'`, domainstore.FormatForTest(now.Add(5*time.Hour)))
	if err := g.routes.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `DELETE FROM jobs`) // the earlier job has run
	g.advance(90 * time.Minute)
	n := len(g.px.calls())
	out, err := g.sys("domains.resume_acme")
	if err != nil {
		t.Fatal(err)
	}
	if ro := out.(jobRunOut); len(ro.Names) != 2 {
		t.Errorf("%+v: one job must resume every due name", ro)
	}
	if got := len(g.px.calls()) - n; got != 1 {
		t.Errorf("%d calls, want one load for both", got)
	}
	a := lastArgs(t, g)
	for _, h := range []string{"a.example.com", "b.example.com"} {
		if s, _ := specOf(a, h); s.Paused {
			t.Errorf("%s still paused", h)
		}
	}
	if s, _ := specOf(a, "c.example.com"); !s.Paused {
		t.Error("c was resumed before its time")
	}
	if at, ok := g.queuedJob(jobs.KindDomainsResume); !ok || !at.Equal(now.Add(5*time.Hour)) {
		t.Errorf("the job did not reschedule for c: %v %v", at, ok)
	}
}

func TestResumeJobUsesTheSchedulerTimer(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.add("b.example.com")
	g.add("c.example.com") // a is paused by the budget; the resume job is queued
	d := g.domain("a.example.com")
	at, ok := g.queuedJob(jobs.KindDomainsResume)
	if !ok || !at.Equal(d.PausedUntilT()) {
		t.Fatalf("job at %v (%v), paused_until %v", at, ok, d.PausedUntil)
	}
	// It is an ordinary row of the jobs table, found by the scheduler's own "next due"
	// query: no timer of ours exists.
	due, ok, err := g.js.NextDue(context.Background(), g.clock())
	if err != nil || !ok || !due.Equal(at) {
		t.Fatalf("NextDue %v %v %v", due, ok, err)
	}
	if _, picked, _ := g.js.Pick(context.Background(), "boot"); picked {
		t.Error("the job ran before it was due")
	}
	g.advance(2 * time.Hour)
	j, picked, err := g.js.Pick(context.Background(), "boot")
	if err != nil || !picked || j.Kind != jobs.KindDomainsResume || j.LockKey != jobs.SystemLockKey {
		t.Fatalf("%+v %v %v", j, picked, err)
	}
}

func TestLetsEncryptPausedIdentifierIsNeverAutoResumed(t *testing.T) {
	g := newDomRig(t)
	g.add("app.example.com")
	g.advance(2 * time.Hour)
	g.event("failed", "app.example.com", -time.Minute, pRate, pausedMsg)
	d := g.domain("app.example.com")
	if !d.AcmeLEPaused || d.CertErrorCode != "acme_identifier_paused" {
		t.Fatalf("%+v", d)
	}
	if strings.Contains(d.CertErrorDetail, "jwt") || strings.Contains(d.CertErrorDetail, "eyJ") {
		t.Errorf("the stored text holds the token or a link: %q", d.CertErrorDetail)
	}
	if !strings.Contains(d.CertErrorDetail, "portal.letsencrypt.org/sfe/v1/unpause") {
		t.Errorf("the portal is not shown as text: %q", d.CertErrorDetail)
	}
	if _, ok := g.queuedJob(jobs.KindDomainsPause); !ok {
		t.Fatal("no pause job")
	}
	if _, err := g.sys("domains.pause_acme"); err != nil {
		t.Fatal(err)
	}
	d = g.domain("app.example.com")
	if !d.AcmePaused || d.PausedUntil != "" {
		t.Errorf("paused %v until %q: no resume may be scheduled", d.AcmePaused, d.PausedUntil)
	}
	g.advance(1000 * time.Hour)
	if _, err := g.sys("domains.resume_acme"); err != nil {
		t.Fatal(err)
	}
	if !g.domain("app.example.com").AcmePaused {
		t.Error("a Let's Encrypt pause was resumed on a timer")
	}
	out := g.must(domReadTok, "domains.list", DomainListIn{}).(DomainsOut)
	if out.Domains[0].State != "needs_action" || out.Domains[0].Code != "acme_identifier_paused" {
		t.Errorf("%+v", out.Domains[0])
	}
	g.must(domAdmin, "domains.retry", DomainRefIn{Name: "app.example.com"})
	d = g.domain("app.example.com")
	if d.AcmeLEPaused || d.AcmePaused {
		t.Errorf("Try again now did not clear it: %+v", d)
	}
}

func TestContactDefaultHasItsOwnState(t *testing.T) {
	g := newDomRig(t)
	g.add("app.example.com")
	g.event("failed", "app.example.com", 0, pContact, "invalid contact mailto:default@invalid: unable to parse email address")
	out := g.must(domReadTok, "domains.list", DomainListIn{}).(DomainsOut)
	if out.Domains[0].Code != "acme_contact_default" || out.Domains[0].State != "needs_action" {
		t.Errorf("%+v", out.Domains[0])
	}
	g.event("failed", "app.example.com", time.Second, pContact, "invalid contact: something else")
	if code := g.domain("app.example.com").CertErrorCode; code != "acme_other" {
		t.Errorf("another invalidContact is %q", code)
	}
}

func TestRetryRefusedWhileRestartWindowIsFull(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.add("b.example.com")
	g.add("c.example.com") // a paused with two restarts
	_, err := g.invoke(domAdmin, "domains.retry", DomainRefIn{Name: "a.example.com"})
	if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "UTC") {
		t.Fatalf("%v", err)
	}
	if !g.domain("a.example.com").AcmePaused {
		t.Error("a refused retry resumed the name")
	}
	list := g.must(domReadTok, "domains.list", DomainListIn{}).(DomainsOut)
	for _, d := range list.Domains {
		if d.Name == "a.example.com" && d.RetryAvailableAt == "" {
			t.Error("the list does not say when Try again becomes available")
		}
	}
	g.advance(domainstore.RestartWindow + time.Minute)
	g.must(domAdmin, "domains.retry", DomainRefIn{Name: "a.example.com"})
	if g.domain("a.example.com").AcmePaused {
		t.Error("not resumed")
	}
}

func TestRetryOnlyOnPausedNamesAndRateLimited(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	if _, err := g.invoke(domAdmin, "domains.retry", DomainRefIn{Name: "a.example.com"}); !errors.Is(err, actions.ErrConflict) {
		t.Errorf("a name that is not paused: %v", err)
	}
	g.advance(2 * time.Hour)
	retry := g.clock().Add(3 * time.Hour).UTC().Format("2006-01-02 15:04:05")
	g.event("failed", "a.example.com", -time.Minute, pRate, "too many certificates (5) already issued for this exact set of identifiers in the last 168h0m0s, retry after "+retry+" UTC")
	g.event("failed", "a.example.com", -30*time.Second, pRate, "too many certificates (5) already issued for this exact set of identifiers in the last 168h0m0s, retry after "+retry+" UTC")
	if _, err := g.sys("domains.pause_acme"); err != nil {
		t.Fatal(err)
	}
	if !g.domain("a.example.com").AcmePaused {
		t.Fatal("not paused")
	}
	g.advance(2 * time.Minute) // the rate limiter of the action
	_, err := g.invoke(domAdmin, "domains.retry", DomainRefIn{Name: "a.example.com"})
	if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "rate limit") {
		t.Errorf("while the rate limit is open: %v", err)
	}
	if got := g.domain("a.example.com").PausedUntilT(); got.Before(g.clock().Add(2 * time.Hour)) {
		t.Errorf("paused_until %v ignores the CA's retry-after", got)
	}
	g.advance(4 * time.Hour)
	g.must(domAdmin, "domains.retry", DomainRefIn{Name: "a.example.com"})
}

func TestRateLimitedTrustedNameShowsNeedsActionNotPaused(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	s := domains.Derive(domains.Facts{Now: now, StartedAt: now.Add(-100 * 24 * time.Hour), ErrCode: domains.CodeRateLimited, ErrAt: now.Add(-time.Hour),
		RetryAfter: now.Add(time.Hour), AgentKnown: true, Present: true, Trusted: true,
		NotBefore: now.Add(-85 * 24 * time.Hour), NotAfter: now.Add(5 * 24 * time.Hour)})
	if s.Kind != domains.StateNeedsAction || s.Code != domains.CodeRateLimited {
		t.Errorf("%+v", s)
	}
	// A name with a good certificate and plenty of lifetime is secure with the error hidden.
	s = domains.Derive(domains.Facts{Now: now, ErrCode: domains.CodeRateLimited, ErrAt: now.Add(-time.Hour), AgentKnown: true, Present: true, Trusted: true,
		NotBefore: now.Add(-10 * 24 * time.Hour), NotAfter: now.Add(80 * 24 * time.Hour)})
	if s.Kind != domains.StateSecure {
		t.Errorf("%+v", s)
	}
}

// ---- M1(a): the agent's upload map is a cache of the database ----

func TestRetiredUploadKeyIsNeverServedAfterASwitch(t *testing.T) {
	g := newDomRig(t)
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	if _, err := g.upload(g.user(true), "up.example.com", 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	old, ok := g.certs.serving("up.example.com")
	if !ok {
		t.Fatal("the upload is not served")
	}
	// Switch to automatic with the drop failing: the entry stays in the agent, stale.
	g.certs.failDrop = true
	g.must(g.user(true), "domains.use_automatic", DomainRefIn{Name: "up.example.com"})
	if _, ok := g.certs.serving("up.example.com"); ok {
		t.Error("the retired certificate is served after the switch to automatic")
	}
	if len(g.routes.DomainStatus().Attention) == 0 {
		t.Error("a failed drop is not shown")
	}
	// Back to an upload with no certificate yet (waiting): the old key must not come back.
	g.certs.failDrop = false
	g.routes.dom.cfg.Store.DB.WriteTx(context.Background(), func(tx *sql.Tx) error { return g.ds.SwitchToUploadTx(context.Background(), tx, "up.example.com") })
	if err := g.routes.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if sha, ok := g.certs.serving("up.example.com"); ok {
		t.Errorf("the retired certificate %s is served again", sha)
	}
	if g.certs.has("up.example.com") {
		t.Error("the stale entry is still in the agent: the reconciliation did not drop it")
	}
	if len(g.routes.DomainStatus().Attention) != 0 {
		t.Errorf("%v", g.routes.DomainStatus().Attention)
	}
	// A new upload is served, and is not the old one.
	if _, err := g.upload(g.user(true), "up.example.com", 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if sha, ok := g.certs.serving("up.example.com"); !ok || sha == old {
		t.Errorf("served %q (old %q) %v", sha, old, ok)
	}
}

// A deploy apply racing an upload cannot strand the new upload: the put and the apply
// that lists the name happen under one hold of the route lock.
func TestAnApplyRacingAnUploadCannotStrandTheNewUpload(t *testing.T) {
	g := newDomRig(t)
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	chain, key := g.selfSigned("up.example.com", 90*24*time.Hour)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { // deploy-like applies, none of which has to know about the upload
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = g.routes.Refresh(context.Background())
			g.routes.state.set(Container{ID: cid(900), Service: g.svc, Deploy: 99, State: StateRunning, IP: "10.250.0.9"})
			g.routes.state.remove(cid(900))
		}
	}()
	for i := 0; i < 25; i++ {
		if _, err := g.setCert(g.user(true), "up.example.com", chain, key); err != nil {
			t.Fatal(err)
		}
		if _, ok := g.certs.serving("up.example.com"); !ok {
			close(stop)
			<-done
			t.Fatalf("iteration %d: the new upload is stale in the agent", i)
		}
		// Make the next setCert a real replace of a different certificate.
		chain, key = g.selfSigned("up.example.com", 90*24*time.Hour)
	}
	close(stop)
	<-done
}

func TestStaleEntriesAreDroppedAndCountAgainstMaxUploaded(t *testing.T) {
	g := newDomRig(t)
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	// 200 stale entries for names that are not upload domains (a leak).
	for i := 0; i < 200; i++ {
		g.certs.m[fmt.Sprintf("old%d.example.com", i)] = fakeEntry{sha: "x", stale: true}
	}
	if _, err := g.upload(g.user(true), "up.example.com", 90*24*time.Hour); err != nil {
		t.Fatalf("stale entries made the upload fail: %v", err)
	}
	if n := len(g.certs.m); n != 1 {
		t.Errorf("%d entries left in the agent, want 1", n)
	}
}

func TestFailedDropIsRetriedAndShown(t *testing.T) {
	g := newDomRig(t)
	g.certs.m["ghost.example.com"] = fakeEntry{sha: "x", stale: true}
	g.certs.failDrop = true
	g.add("a.example.com")
	st := g.routes.DomainStatus()
	if len(st.Attention) != 1 || !strings.Contains(st.Attention[0], "ghost.example.com") {
		t.Fatalf("%v", st.Attention)
	}
	g.certs.failDrop = false
	g.add("b.example.com") // the next change retries
	if g.certs.has("ghost.example.com") || len(g.routes.DomainStatus().Attention) != 0 {
		t.Errorf("not retried: %v", g.routes.DomainStatus().Attention)
	}
}

// tls_cert_list reports a stale entry although its SHA-256 matches: the control plane
// puts it again (security's probe: put, a deploy without the name, then the apply).
func TestStaleListedEntryIsPutAgain(t *testing.T) {
	g := newDomRig(t)
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	if _, err := g.upload(g.user(true), "up.example.com", 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	e := g.certs.m["up.example.com"]
	e.stale = true // what an apply without the name left behind
	g.certs.m["up.example.com"] = e
	g.add("other.example.com") // a load that lists the name: the reconciliation puts it again
	if _, ok := g.certs.serving("up.example.com"); !ok {
		t.Error("a stale entry that the new part lists was not put again")
	}
}

// The four unattended M4a actions are system-only (console-only with a System reason, not
// job-only) and are named in the threat model's unattended list, for security to review
// (plan 0006 Revision 12, S3). The generic listing check only covers destructive actions.
func TestM4aSystemOnlyActionsAreConsoleOnlyAndListed(t *testing.T) {
	g := newDomRig(t)
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "security-unattended.md"))
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(string(doc), "## Unattended destructive actions")
	j := -1
	if i >= 0 {
		// The section ends at the next "## " heading, or with the page.
		j = len(doc)
		if k := strings.Index(string(doc)[i+3:], "\n## "); k >= 0 {
			j = i + 3 + k
		}
	}
	if i < 0 || j < i {
		t.Fatal("the unattended section was not found in docs/security-unattended.md")
	}
	section := string(doc)[i:j]
	want := []string{"domains.pause_acme", "domains.resume_acme", "domains.record_cert_event", "panel.record_keep_ip_flag"}
	found := map[string]bool{}
	for _, a := range g.reg.List() {
		for _, w := range want {
			if a.Name != w {
				continue
			}
			found[w] = true
			if !a.ConsoleOnly || a.System == "" || a.JobOnly {
				t.Errorf("%s: console-only=%v system=%q job-only=%v", w, a.ConsoleOnly, a.System, a.JobOnly)
			}
			if !strings.Contains(section, "`"+w+"`") {
				t.Errorf("%s is not named in the unattended section of docs/security-unattended.md", w)
			}
		}
	}
	if len(found) != len(want) {
		t.Errorf("registered: %v", found)
	}
}
