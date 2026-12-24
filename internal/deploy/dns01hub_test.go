package deploy

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare/cftest"
	"github.com/Docker-Hunterpedia/serverdock/internal/domaincheck"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

type askRig struct {
	*remoteDomRig
	cf  *cftest.Server
	dns *DNS
}

const askName = "_acme-challenge.example.com"

// newAskRig is the remote rig with the DNS side on a fake Cloudflare, web1 an agent that
// makes DNS checks, and the zone example.com stored.
func newAskRig(t *testing.T, panelHosts ...string) *askRig {
	t.Helper()
	g := &askRig{remoteDomRig: newRemoteDomRig(t), cf: cftest.New(t)}
	g.box.caps = []string{agent.CapDeploy, agent.CapProxy, agent.CapDNS01}
	g.cf.AddZone(cftest.Zone{ID: "z1", Name: "example.com"})
	g.cf.SetToken(zoneToken, cftest.Token{Zones: []string{"z1"}})
	log := slog.New(slog.NewTextHandler(t.Output(), nil))
	box, err := secretbox.New(bytes.Repeat([]byte{3}, 32))
	if err != nil {
		t.Fatal(err)
	}
	g.dns = &DNS{DB: g.DB, Box: box, Log: log, Now: time.Now, API: g.cf.API(), Install: "1a2b3c4d5e6f7a8b"}
	g.ss.cfg.DNS01 = g.dns
	t.Cleanup(func() { // a loop backing off must not outlive its rig: it reads what quick sets back
		g.ss.dns01.stop("web1")
		g.ss.dns01.running.Wait()
	})
	g.ss.cfg.Log = log
	g.ss.cfg.PanelHosts = func() []string { return panelHosts }
	g.routes.dom.cfg.PanelHosts = g.ss.cfg.PanelHosts
	g.reg = actions.New(g.al, log)
	RegisterServiceActions(g.reg, ServiceDeps{DB: g.DB, Routes: g.routes, DomainStore: g.ds, DNS: g.dns, Servers: g.ss, Gate: g.res, Log: log})
	if _, err := g.call("dns.zone_set", ZoneSetIn{Zone: "example.com", Token: zoneToken}); err != nil {
		t.Fatal(err)
	}
	return g
}

func (g *askRig) add(service, name string, accept ...string) error {
	_, err := g.call("domains.add", DomainAddIn{Service: service, Name: name, AcceptNames: accept})
	return err
}

func (g *askRig) txt() (out []string) {
	for _, r := range g.cf.Records("z1") {
		if r.Type == "TXT" {
			out = append(out, r.Name+"="+cloudflare.UnquoteTXT(r.Content))
		}
	}
	return out
}

// agentQueue answers dns01_next with a real agent's queue; each reply may be dropped.
func (g *askRig) agentQueue(drop func(proxyspec.DNS01Request) bool) {
	ap := &proxy.Applier{}
	g.box.extra = map[string]agent.Handler{agent.OpDNS01Next: func(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
		var a agentops.DNS01NextArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		req, err := ap.DNS01Next(ctx, time.Duration(a.WaitS)*time.Second, a.Done)
		if err == nil && drop != nil && drop(req) {
			return nil, errors.New("the reply was lost")
		}
		return req, err
	}}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("waiting for " + what)
		}
	}
}

func quick(t *testing.T) {
	wait, delay := dns01Wait, dns01Delay
	dns01Wait, dns01Delay = 2*time.Second, 2*time.Millisecond
	t.Cleanup(func() { dns01Wait, dns01Delay = wait, delay })
}

// ask makes one record through the agent's queue, as its proxy does, and removes it.
func (g *askRig) ask(t *testing.T, value string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := proxy.HubDNS().PresentTXT(ctx, askName, value); err != nil {
		t.Fatalf("present: %v", err)
	}
	if got := g.txt(); !slices.Equal(got, []string{askName + "=" + value}) {
		t.Fatalf("records %v", got)
	}
	if err := proxy.HubDNS().CleanUpTXT(ctx, askName, value); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if got := g.txt(); len(got) != 0 {
		t.Fatalf("left %v", got)
	}
}

// The hub makes the records of an enrolled server's checks: also when a reply is lost, after
// the server reconnects (an upgrade) and after the hub starts to ask anew (a restart). The
// parked question holds off no upgrade.
func TestHubMakesRecordsForItsAgent(t *testing.T) {
	quick(t)
	g := newAskRig(t)
	var lost sync.Once
	g.agentQueue(func(r proxyspec.DNS01Request) (drop bool) {
		if r.Op != "" {
			lost.Do(func() { drop = true })
		}
		return drop
	})
	s := g.start(t, "web1")
	if err := g.add("shop/api", "*.example.com"); err != nil {
		t.Fatal(err)
	}
	g.ask(t, valueOne)

	release, ok := g.res.TryExclusive("web1")
	if !ok {
		t.Fatal("the parked question holds off an upgrade")
	}
	release()

	g.Hub.CloseSession(s, "upgrade")
	g.WaitSession(t, "web1", s.Seq)
	g.ask(t, valueTwo)

	g.ss.dns01.stop("web1") // the hub ends in mid-order
	res := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	go func() { res <- proxy.HubDNS().PresentTXT(ctx, askName, valueOne) }()
	time.Sleep(50 * time.Millisecond)
	g.ss.DNS01Changed("web1")
	if err := <-res; err != nil {
		t.Fatal(err)
	}
	if err := proxy.HubDNS().CleanUpTXT(ctx, askName, valueOne); err != nil {
		t.Fatal(err)
	}

	// The last DNS-01 name goes: the question ends.
	if _, err := g.call("domains.remove", DomainRemoveIn{Name: "*.example.com"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the question to end", func() bool {
		g.ss.dns01.mu.Lock()
		defer g.ss.dns01.mu.Unlock()
		return len(g.ss.dns01.loops) == 0
	})
}

// A server that answers at once, forever, is asked ten times when it asks for what it may
// not have, and ever more slowly when it has nothing; nothing is written for it.
func TestAHostileAgent(t *testing.T) {
	quick(t)
	for name, c := range map[string]struct {
		reply proxyspec.DNS01Request
		max   int
	}{
		"another's name": {proxyspec.DNS01Request{ID: 1, Op: "present", Name: "_acme-challenge.other.test", Value: valueOne}, dns01Refusals},
		"not a request":  {proxyspec.DNS01Request{ID: 1, Op: "delete-all", Name: askName, Value: valueOne}, dns01Refusals},
		"nothing":        {proxyspec.DNS01Request{}, 20},
	} {
		t.Run(name, func(t *testing.T) {
			g := newAskRig(t)
			var mu sync.Mutex
			var calls int
			g.box.extra = map[string]agent.Handler{agent.OpDNS01Next: func(context.Context, json.RawMessage, *agent.Out) (any, error) {
				mu.Lock()
				defer mu.Unlock()
				calls++
				return c.reply, nil
			}}
			g.start(t, "web1")
			writes := g.cf.Writes()
			if err := g.add("shop/api", "*.example.com"); err != nil {
				t.Fatal(err)
			}
			time.Sleep(3 * time.Second)
			mu.Lock()
			n := calls
			mu.Unlock()
			if n == 0 || n > c.max {
				t.Errorf("asked %d times, at most %d", n, c.max)
			}
			alerted := slices.DeleteFunc(g.alertKinds(), func(k string) bool { return k != alerts.KindDNS01Refused })
			if c.max == dns01Refusals && len(alerted) != 1 {
				t.Errorf("alerts %v", g.alertKinds())
			}
			if g.cf.Writes() != writes {
				t.Errorf("Cloudflare was written for it: %d writes", g.cf.Writes()-writes)
			}
		})
	}
}

// The hub's checks of one request: whose name, the panel, the limits, and only the server's
// own records are removed.
func TestWhatAServerMayAskFor(t *testing.T) {
	g := newAskRig(t, "admin.apps.example.com")
	s := g.start(t, "web1")
	if err := g.add("shop/api", "*.example.com"); err == nil || !strings.Contains(err.Error(), "panel's name") {
		t.Fatalf("a check over a --panel-host: %v", err)
	}
	if err := g.add("shop/api", "*.shop.example.com"); err != nil {
		t.Fatal(err)
	}
	g.ss.dns01.stop("web1")
	ctx := context.Background()
	const name = "_acme-challenge.shop.example.com"
	ask := func(op, n, v string) string {
		code, stale := g.ss.dns01Handle(ctx, "web1", s.Seq, proxyspec.DNS01Request{ID: 1, Op: op, Name: n, Value: v})
		if stale {
			return "stale"
		}
		return code
	}
	if _, stale := g.ss.dns01Handle(ctx, "web1", s.Seq+1, proxyspec.DNS01Request{ID: 1, Op: "present", Name: name, Value: valueOne}); !stale || len(g.txt()) != 0 {
		t.Error("another session's answer was acted on")
	}
	for why, got := range map[string]string{
		"another name":  ask("present", askName, valueOne),
		"below it":      ask("present", "_acme-challenge.a.shop.example.com", valueOne),
		"not a check":   ask("present", "shop.example.com", valueOne),
		"a short value": ask("present", name, "v"),
	} {
		if got != domains.CodeDNSRefused {
			t.Errorf("%s: %q", why, got)
		}
	}
	// The hub's own record of the same name is not the server's to remove.
	mustExec(t, g.DB, `INSERT INTO domains(name, kind, service_id, cert_source, challenge, zone_id, created_at) SELECT 'shop.example.com', 'app', ?, 'acme', 'dns', id, 'x' FROM dns_zones`, g.lsvc)
	if err := g.dns.PresentTXT(ctx, name, valueTwo); err != nil {
		t.Fatal(err)
	}
	if got := ask("cleanup", name, valueTwo); got != "" || len(g.txt()) != 1 {
		t.Errorf("cleanup of the hub's record: %q %v", got, g.txt())
	}
	for i := range dns01OpenMax + 1 {
		got := ask("present", name, strings.Repeat(string(rune('c'+i)), 43))
		if want := map[bool]string{true: domains.CodeDNSLimit}[i == dns01OpenMax]; got != want {
			var n int
			_ = g.DB.R.QueryRow(`SELECT count(*) FROM dns_records WHERE server_name = ?`, "web1").Scan(&n)
			t.Errorf("record %d: %q, %d rows", i+1, got, n)
		}
	}
	if got := ask("present", name, strings.Repeat("c", 43)); got != "" {
		t.Errorf("one that stands already: %q", got)
	}
	now := time.Now()
	for range dns01PerHour {
		g.ss.dns01.allow("web1", now)
	}
	if got := ask("cleanup", name, strings.Repeat("c", 43)); got != domains.CodeDNSLimit {
		t.Errorf("over the hour's limit: %q", got)
	}
	if !g.ss.dns01.allow("web1", now.Add(2*time.Hour)) {
		t.Error("the limit is for one hour")
	}
}

// A name one and three labels below a DNS-01 name of an enrolled server, in both orders: the
// list is shown and has to be sent back, a fresh second factor is needed, and the panel's
// name is never covered.
func TestNamesUnderAnotherServersCheck(t *testing.T) {
	names := []string{"a.example.com", "x.y.z.example.com"}
	t.Run("the names are there first", func(t *testing.T) {
		g := newAskRig(t)
		g.start(t, "web1")
		for _, n := range names {
			if err := g.add("p/web", n); err != nil {
				t.Fatal(err)
			}
		}
		for _, sent := range [][]string{nil, names[:1], append([]string{"more.example.com"}, names...)} {
			err := g.add("shop/api", "*.example.com", sent...)
			var ue *actions.UserError
			if !errors.As(err, &ue) || ue.Code != "names_covered" || !strings.Contains(ue.Msg, "a.example.com, x.y.z.example.com") || strings.Join(ue.Names, " ") != "a.example.com x.y.z.example.com" {
				t.Fatalf("sent %v: %v", sent, err)
			}
		}
		if err := g.add("shop/api", "*.example.com", names[1], names[0]); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("the check is there first", func(t *testing.T) {
		g := newAskRig(t)
		g.start(t, "web1")
		if err := g.add("shop/api", "*.example.com"); err != nil {
			t.Fatal(err)
		}
		for _, n := range names {
			raw, _ := json.Marshal(DomainAddIn{Service: "p/web", Name: n})
			for why, a := range map[string]actions.Actor{
				"a token": domAdmin,
				"stale":   actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Minute)),
			} {
				var de *actions.DeniedError
				if _, err := g.reg.Invoke(context.Background(), a, "domains.add", raw, actions.Options{}); !errors.As(err, &de) || (why == "stale") != (de.Code == "mfa_required") {
					t.Errorf("%s, %s: %v", why, n, err)
				}
			}
			var ue *actions.UserError
			if err := g.add("p/web", n); !errors.As(err, &ue) || ue.Code != "names_covered" || !strings.Contains(ue.Msg, "*.example.com") {
				t.Fatalf("%s without the list: %v", n, err)
			}
			if err := g.add("p/web", n, "*.example.com"); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("the panel's name", func(t *testing.T) {
		for _, host := range []string{"a.example.com", "x.y.z.example.com"} {
			g := newAskRig(t, host)
			g.start(t, "web1")
			if err := g.add("shop/api", "*.example.com"); err == nil || !strings.Contains(err.Error(), "panel's name") {
				t.Errorf("%s: %v", host, err)
			}
			g = newAskRig(t)
			g.start(t, "web1")
			if err := g.add("shop/api", "*.example.com"); err != nil {
				t.Fatal(err)
			}
			err := g.DB.WriteTx(context.Background(), func(tx *sql.Tx) error { return checkPanelName(context.Background(), tx, host) })
			if !errors.Is(err, actions.ErrConflict) {
				t.Errorf("panel.set_domain %s: %v", host, err)
			}
		}
	})
}

// An agent without dns01/1 gets no wildcard.
func TestAnOlderAgentGetsNoWildcard(t *testing.T) {
	g := newAskRig(t)
	g.box.caps = []string{agent.CapDeploy, agent.CapProxy}
	g.start(t, "web1")
	var ue *actions.UserError
	if err := g.add("shop/api", "*.example.com"); !errors.As(err, &ue) || ue.Code != "server_agent_old" {
		t.Fatal(err)
	}
}

// domains.dns_set asks for a DNS check of an app on an enrolled server: the trust rules of
// domains.add apply, and a refusal leaves the name as it was.
func TestDNSSetWithADNSCheckOnAnEnrolledServer(t *testing.T) {
	const name, below = "shop.example.com", "a.shop.example.com"
	set := func(t *testing.T, g *askRig, accept ...string) error {
		t.Helper()
		if _, err := g.DB.W.Exec(`UPDATE servers SET info_json = '{"caps":["dns01/1"]}' WHERE name = 'web1'`); err != nil {
			t.Fatal(err)
		}
		chk := &switchableCheck{}
		chk.set(func(_ context.Context, in domaincheck.Input) (domaincheck.Result, error) {
			return domaincheck.Result{Name: in.Name, Addrs: []domaincheck.AddrResult{{Verdict: domaincheck.VerdictCloudflare}}}, nil
		})
		g.reg = actions.New(g.al, slog.New(slog.NewTextHandler(t.Output(), nil)))
		RegisterServiceActions(g.reg, ServiceDeps{DB: g.DB, Routes: g.routes, DomainStore: g.ds, DNS: g.dns, Servers: g.ss, Gate: g.res, Check: chk})
		_, err := g.call("domains.dns_set", DNSSetIn{Name: name, Proxied: true, DNS01: true, AcceptNames: accept})
		return err
	}
	challenge := func(t *testing.T, g *askRig) string {
		t.Helper()
		d, err := g.ds.Get(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		return d.Challenge
	}
	rig := func(t *testing.T, panelHosts ...string) *askRig {
		g := newAskRig(t, panelHosts...)
		g.start(t, "web1")
		if err := g.add("shop/api", name); err != nil {
			t.Fatal(err)
		}
		return g
	}
	t.Run("names of other servers", func(t *testing.T) {
		g := rig(t)
		if err := g.add("p/web", below); err != nil {
			t.Fatal(err)
		}
		var ue *actions.UserError
		if err := set(t, g); !errors.As(err, &ue) || ue.Code != "names_covered" || !strings.Contains(ue.Msg, below) || challenge(t, g) == "dns" {
			t.Fatalf("without the list: %v, %q", err, challenge(t, g))
		}
		if err := set(t, g, below); err != nil || challenge(t, g) != "dns" {
			t.Fatalf("%v, %q", err, challenge(t, g))
		}
	})
	t.Run("the panel's name", func(t *testing.T) {
		g := rig(t, below)
		if err := set(t, g); err == nil || !strings.Contains(err.Error(), "panel's name") || challenge(t, g) == "dns" {
			t.Fatalf("%v, %q", err, challenge(t, g))
		}
	})
	t.Run("an older agent", func(t *testing.T) {
		g := newAskRig(t)
		g.box.caps = []string{agent.CapDeploy, agent.CapProxy}
		g.start(t, "web1")
		if err := g.add("shop/api", name); err != nil {
			t.Fatal(err)
		}
		var ue *actions.UserError
		if err := set(t, g); !errors.As(err, &ue) || ue.Code != "server_agent_old" || challenge(t, g) == "dns" {
			t.Fatalf("%v, %q", err, challenge(t, g))
		}
	})
}

// A failure that certainly made no record leaves no row, so it does not fill the limit of
// 8: a CNAME, Cloudflare down or saying no. A row whose record may exist stays, counts, and
// is swept at the limit once it is old. This server's checks (C3) leave no row either.
func TestFailedChecksDoNotFillTheLimit(t *testing.T) {
	g := newAskRig(t)
	s := g.start(t, "web1")
	if err := g.add("shop/api", "*.shop.example.com"); err != nil {
		t.Fatal(err)
	}
	g.ss.dns01.stop("web1")
	mustExec(t, g.DB, `INSERT INTO domains(name, kind, service_id, cert_source, challenge, zone_id, created_at) SELECT '*.here.example.com', 'app', ?, 'acme', 'dns', id, 'x' FROM dns_zones`, g.lsvc)
	ctx := context.Background()
	const name, here = "_acme-challenge.shop.example.com", "_acme-challenge.here.example.com"
	n := 0
	value := func() string { n++; return fmt.Sprintf("%043d", n) }
	ask := func() string {
		g.ss.dns01.calls = nil // the share is TestTwentyNamesAtOnce's
		code, _ := g.ss.dns01Handle(ctx, "web1", s.Seq, proxyspec.DNS01Request{ID: 1, Op: proxyspec.DNS01Present, Name: name, Value: value()})
		return code
	}
	rows := func() (n int) {
		if err := g.DB.R.QueryRow(`SELECT count(*) FROM dns_records WHERE kind = 'challenge'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// Twelve tries of each, more than the limit and than the refusals that stop a loop.
	fails := func(why, want string) {
		t.Helper()
		for range 12 {
			if got := ask(); got != want || rows() != 0 {
				t.Fatalf("%s: %q, %d rows", why, got, rows())
			}
			var ce *domains.CheckError
			if err := g.dns.PresentTXT(ctx, here, value()); !errors.As(err, &ce) || ce.Code != want || rows() != 0 {
				t.Fatalf("%s on this server: %v, %d rows", why, err, rows())
			}
		}
	}
	var cnames []string
	for _, at := range []string{name, here} {
		cnames = append(cnames, g.cf.Put("z1", rec("CNAME", at, "elsewhere.example.net", "")))
	}
	fails("a CNAME", domains.CodeDNSCNAME)
	zs, err := domainstore.Zones(ctx, g.DB.R, `1`)
	if err != nil {
		t.Fatal(err)
	}
	c, err := g.dns.Client(zs[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range cnames {
		if err := c.DeleteRecord(ctx, "z1", id); err != nil {
			t.Fatal(err)
		}
	}
	g.cf.Fail(cftest.Failure{Method: "GET", Path: "dns_records", Status: 503})
	fails("Cloudflare down", domains.CodeDNSAPIDown)
	g.cf.Heal()
	g.cf.Fail(cftest.Failure{Method: "POST", Path: "dns_records", Status: 400})
	fails("Cloudflare says no", domains.CodeDNSAPIDown)
	g.cf.Heal()
	if got := ask(); got != "" || rows() != 1 {
		t.Fatalf("after all that: %q, %d rows", got, rows())
	}
	mustExec(t, g.DB, `DELETE FROM dns_records WHERE kind = 'challenge'`)

	// A 5xx to the write: the record may be there, so the row stays and counts.
	g.cf.Fail(cftest.Failure{Method: "POST", Path: "dns_records", Status: 503})
	for i := range dns01OpenMax {
		if got := ask(); got != domains.CodeDNSAPIDown || rows() != i+1 {
			t.Fatalf("unknown %d: %q, %d rows", i+1, got, rows())
		}
	}
	g.cf.Heal()
	if got := ask(); got != domains.CodeDNSLimit || rows() != dns01OpenMax {
		t.Fatalf("at the limit: %q, %d rows", got, rows())
	}
	mustExec(t, g.DB, `UPDATE dns_records SET created_at = ? WHERE kind = 'challenge'`, time.Now().Add(-challengeStale-time.Minute).UTC().Format(domainstore.TimeLayout))
	if got := ask(); got != "" || rows() != 1 {
		t.Fatalf("once they are old: %q, %d rows", got, rows())
	}
}

// Over the limit is not a refusal: the loop goes on and no alert says one.
func TestALimitDoesNotStopTheQuestion(t *testing.T) {
	quick(t)
	g := newAskRig(t)
	var mu sync.Mutex
	var told int
	g.box.extra = map[string]agent.Handler{agent.OpDNS01Next: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
		var a agentops.DNS01NextArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		if a.Done != nil && a.Done.Code == domains.CodeDNSLimit {
			told++
		}
		return proxyspec.DNS01Request{ID: 1, Op: proxyspec.DNS01Present, Name: askName, Value: valueOne}, nil
	}}
	for range dns01PerHour {
		g.ss.dns01.allow("web1", time.Now())
	}
	g.start(t, "web1")
	if err := g.add("shop/api", "*.example.com"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "more answers than the refusals that stop a loop", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return told > dns01Refusals
	})
	if slices.Contains(g.alertKinds(), alerts.KindDNS01Refused) {
		t.Error("an alert for a limit")
	}
}

// What a server says serves a name is shown only when it is the stored wildcard over it.
func TestServedByAStoredWildcardOnly(t *testing.T) {
	g := newAskRig(t)
	g.start(t, "web1")
	if err := g.add("shop/api", "*.example.com"); err != nil {
		t.Fatal(err)
	}
	d := &svcDeps{ServiceDeps: ServiceDeps{DomainStore: g.ds}}
	for by, want := range map[string]bool{"*.example.com": true, "*.other.com": false, "call this number": false, "": false} {
		if got := d.servedBy(context.Background(), "a.example.com", by); got != want {
			t.Errorf("%q: %t", by, got)
		}
	}
}

// 20 names at once on one server, more than the 8 records it may have open: those over the
// limit are told "not now", nothing stops, and with certmagic's retries all 20 get theirs.
func TestTwentyNamesAtOnce(t *testing.T) {
	quick(t)
	g := newAskRig(t)
	g.agentQueue(nil)
	// The hub's limits run on a clock 300 times as fast: a window of 5 minutes is a second.
	start := time.Now()
	clock := func() time.Time { return start.Add(300 * time.Since(start)) }
	g.ss.cfg.Now = clock
	g.start(t, "web1")
	if err := g.add("shop/api", "*.example.com"); err != nil {
		t.Fatal(err)
	}
	began, calls := clock(), len(g.cf.Log())
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	var limited atomic.Int32
	for i := range 20 {
		wg.Go(func() {
			v := fmt.Sprintf("%043d", i)
			for {
				err := proxy.HubDNS().PresentTXT(ctx, askName, v)
				if err == nil {
					break
				}
				var ce *domains.CheckError
				if !errors.As(err, &ce) || ce.Code != domains.CodeDNSLimit {
					t.Errorf("name %d: %v", i, err)
					return
				}
				limited.Add(1)
				time.Sleep(300 * time.Millisecond)
			}
			time.Sleep(100 * time.Millisecond) // the order's validation
			if err := proxy.HubDNS().CleanUpTXT(ctx, askName, v); err != nil {
				t.Errorf("cleanup %d: %v", i, err)
			}
		})
	}
	wg.Wait()
	took, made := clock().Sub(began), len(g.cf.Log())-calls
	t.Logf("20 names took %s of the hub's time, %d Cloudflare calls", took.Round(time.Second), made)
	// No more than a share in each window, so the second window was needed.
	if windows := int(took/cloudflare.RateWindow) + 1; took < cloudflare.RateWindow || made > windows*dns01Share {
		t.Errorf("%d calls in %s", made, took)
	}
	if got := g.txt(); len(got) != 0 || limited.Load() == 0 {
		t.Errorf("left %v; %d answers at the limit", got, limited.Load())
	}
	if slices.Contains(g.alertKinds(), alerts.KindDNS01Refused) {
		t.Error("an alert for a limit")
	}
}

// One server's requests cause at most a quarter of the hub's Cloudflare calls in a window,
// whatever it asks: the removal of a record is paid for with its making, once.
func TestAServersShareOfCloudflareCalls(t *testing.T) {
	var a dns01Asks
	now := time.Now()
	for i := range dns01Share / dns01NameCalls {
		if !a.pay("web1", now, dns01NameCalls, fmt.Sprint(i)) {
			t.Fatal("refused inside the share", i)
		}
	}
	if a.pay("web1", now, dns01NameCalls, "more") {
		t.Error("over the share")
	}
	if !a.pay("web2", now, dns01NameCalls, "x") {
		t.Error("one server's share held another off")
	}
	if !a.prepaid("web1", "0") || a.prepaid("web1", "0") || a.prepaid("web2", "1") {
		t.Error("a removal is free once, for its own server")
	}
	if !a.pay("web1", now.Add(cloudflare.RateWindow), dns01NameCalls, "later") {
		t.Error("the share is for one window")
	}
}

// A create that was not confirmed may still land: the cleanup removes what it finds and keeps
// the row, and once the row is old the sweep removes what landed since.
func TestAnUnconfirmedRecordKeepsItsRow(t *testing.T) {
	g := newAskRig(t)
	if err := g.add("p/web", "*.here.example.com"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const name = "_acme-challenge.here.example.com"
	rows := func() (n int) {
		if err := g.DB.R.QueryRow(`SELECT count(*) FROM dns_records WHERE kind = 'challenge'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	g.cf.Fail(cftest.Failure{Method: "POST", Path: "dns_records", Status: 503})
	if err := g.dns.PresentTXT(ctx, name, valueOne); err == nil {
		t.Fatal("made")
	}
	g.cf.Heal()
	if err := g.dns.CleanUpTXT(ctx, name, valueOne); err != nil || rows() != 1 {
		t.Fatalf("%v, %d rows", err, rows())
	}
	g.cf.Put("z1", rec("TXT", name, valueOne, g.dns.RecordComment())) // the create lands late
	mustExec(t, g.DB, `UPDATE dns_records SET created_at = ? WHERE kind = 'challenge'`, time.Now().Add(-challengeStale-time.Minute).UTC().Format(domainstore.TimeLayout))
	g.dns.SweepChallenges(ctx)
	if got := g.txt(); len(got) != 0 || rows() != 0 {
		t.Fatalf("left %v, %d rows", got, rows())
	}
}

// Old rows that cannot be swept count for their own zone only: the server's other zones go
// on, and that zone stops at 32.
func TestUnsweptRowsBlockOnlyTheirZone(t *testing.T) {
	g := newAskRig(t)
	g.cf.AddZone(cftest.Zone{ID: "z2", Name: "example.net"})
	netToken := strings.Repeat("n", 40)
	g.cf.SetToken(netToken, cftest.Token{Zones: []string{"z2"}})
	if _, err := g.call("dns.zone_set", ZoneSetIn{Zone: "example.net", Token: netToken}); err != nil {
		t.Fatal(err)
	}
	s := g.start(t, "web1")
	for _, n := range []string{"*.example.com", "*.example.net"} {
		if err := g.add("shop/api", n); err != nil {
			t.Fatal(err)
		}
	}
	g.ss.dns01.stop("web1")
	ask := func(name string) string {
		code, _ := g.ss.dns01Handle(context.Background(), "web1", s.Seq, proxyspec.DNS01Request{ID: 1, Op: proxyspec.DNS01Present, Name: name, Value: valueOne})
		return code
	}
	// Eight old rows of the first zone, which no longer answers.
	old := time.Now().Add(-challengeStale - time.Minute).UTC().Format(domainstore.TimeLayout)
	for i := range dns01OpenMax {
		mustExec(t, g.DB, `INSERT INTO dns_records(zone_id, kind, server_name, type, name, content, state, created_at, updated_at)
			SELECT id, 'challenge', 'web1', 'TXT', ?, ?, 'creating', ?, ? FROM dns_zones WHERE name = 'example.com'`, askName, fmt.Sprintf("%043d", i), old, old)
	}
	g.cf.Fail(cftest.Failure{Path: "zones/z1/dns_records", Status: 503})
	if got := ask("_acme-challenge.example.net"); got != "" {
		t.Errorf("the other zone: %q", got)
	}
	// Its own zone is not at its cap: the outage is the reason told, not a limit.
	if got := ask(askName); got != domains.CodeDNSAPIDown {
		t.Errorf("the broken zone: %q", got)
	}
	// Once its token is refused, no sweep tries its rows, so none is paid for: the other zone
	// has the server's whole share.
	mustExec(t, g.DB, `UPDATE dns_zones SET state = ? WHERE name = 'example.com'`, domainstore.ZoneRefused)
	for i := range 20 {
		mustExec(t, g.DB, `INSERT INTO dns_records(zone_id, kind, server_name, type, name, content, state, created_at, updated_at)
			SELECT id, 'challenge', 'web1', 'TXT', ?, ?, 'creating', ?, ? FROM dns_zones WHERE name = 'example.com'`, askName, fmt.Sprintf("r%042d", i), old, old)
	}
	g.ss.dns01.mu.Lock() // a new window
	g.ss.dns01.calls, g.ss.dns01.swept = nil, nil
	g.ss.dns01.mu.Unlock()
	if got := ask("_acme-challenge.example.net"); got != "" {
		t.Errorf("the other zone: %q", got)
	}
	if left := g.ss.dns01.pay("web1", time.Now(), dns01Share-dns01NameCalls, "rest"); !left {
		t.Error("rows that no sweep tries were paid for")
	}
}

func TestOneZonesRowsStopAt32(t *testing.T) {
	g := newAskRig(t)
	s := g.start(t, "web1")
	if err := g.add("shop/api", "*.example.com"); err != nil {
		t.Fatal(err)
	}
	g.ss.dns01.stop("web1")
	old := time.Now().Add(-challengeStale - time.Minute).UTC().Format(domainstore.TimeLayout)
	g.cf.Fail(cftest.Failure{Path: "dns_records", Status: 503}) // nothing can be swept
	for i := range dns01ZoneMax {
		mustExec(t, g.DB, `INSERT INTO dns_records(zone_id, kind, server_name, type, name, content, state, created_at, updated_at)
			SELECT id, 'challenge', 'web1', 'TXT', ?, ?, 'creating', ?, ? FROM dns_zones`, askName, fmt.Sprintf("%043d", i), old, old)
	}
	code, _ := g.ss.dns01Handle(context.Background(), "web1", s.Seq, proxyspec.DNS01Request{ID: 1, Op: proxyspec.DNS01Present, Name: askName, Value: valueOne})
	if code != domains.CodeDNSLimit {
		t.Errorf("%q", code)
	}
}
