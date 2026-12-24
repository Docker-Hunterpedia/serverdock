package deploy

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare/cftest"
	"github.com/Docker-Hunterpedia/serverdock/internal/domaincheck"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
)

const (
	viaName1    = "shop.tunnel-zone.com"
	viaWildcard = "*.tunnel-zone.com"
)

// viaRig is the tunnel rig with a connected tunnel on this server and an address for it.
type viaRig struct {
	*dnsRig
	box *tunnelBox
	cn  string // the CNAME's target
}

func newViaRig(t *testing.T) *viaRig {
	t.Helper()
	x, box := newTunnelRig(t)
	x.inv = x.reg.SystemInvoker()
	x.address("", addr4, "")
	out := x.must(x.user(true), "tunnel.create", TunnelCreateIn{Accept: true, AccountToken: accountToken}).(TunnelCreateOut)
	v := &viaRig{dnsRig: x, box: box, cn: out.Tunnel.TunnelID + ".cfargotunnel.com"}
	v.answers(domaincheck.VerdictCloudflare, "104.16.0.1")
	return v
}

// answers is what DNS says about any name.
func (v *viaRig) answers(verdict, addr string) {
	v.chk.set(func(_ context.Context, in domaincheck.Input) (domaincheck.Result, error) {
		return domaincheck.Result{Name: in.Name, Addrs: []domaincheck.AddrResult{{Addr: addr, Family: "ipv4", Verdict: verdict}}}, nil
	})
}

// direct makes name a direct domain with ServerDock's own A record.
func (v *viaRig) direct(name string) {
	v.t.Helper()
	v.addWith(name, DNSAddIn{Create: true})
}

func (v *viaRig) certFor(name string) {
	v.stMu.Lock()
	defer v.stMu.Unlock()
	v.status[name] = agentops.HostCertStatus{Source: "managed", Present: true, Trusted: true}
}

func (v *viaRig) set(name, via string, mod ...func(*DomainViaIn)) (DomainChangeOut, error) {
	v.t.Helper()
	in := DomainViaIn{Name: name, Via: via}
	for _, f := range mod {
		f(&in)
	}
	out, err := v.invoke(v.user(true), "domains.set_via", in)
	o, _ := out.(DomainChangeOut)
	return o, err
}

func (v *viaRig) mustSet(name, via string, mod ...func(*DomainViaIn)) DomainChangeOut {
	v.t.Helper()
	out, err := v.set(name, via, mod...)
	if err != nil {
		v.t.Fatal(err)
	}
	return out
}

func (v *viaRig) wayIs(name string) string {
	v.t.Helper()
	w, _, err := domainstore.Way(context.Background(), v.st.R, name)
	if err != nil {
		v.t.Fatal(err)
	}
	if w.ViaTo != "" {
		return w.Via + ">" + w.ViaTo
	}
	return w.Via
}

// dnsAt is what Cloudflare holds for name, and it is never nothing.
func (v *viaRig) dnsAt(name string) string {
	v.t.Helper()
	var out []string
	for _, r := range v.cf.Records("z9") {
		if r.Name == name {
			c := r.Content
			if c == v.cn {
				c = "tunnel"
			}
			s := r.Type + " " + c
			if r.Proxied {
				s += " proxied"
			}
			out = append(out, s)
		}
	}
	slices.Sort(out)
	if len(out) == 0 {
		v.t.Errorf("%s has no record", name)
	}
	return strings.Join(out, ", ")
}

func (v *viaRig) is(name, way, at string) {
	v.t.Helper()
	if got := v.wayIs(name); got != way {
		v.t.Errorf("way of %s: %q, want %q", name, got, way)
	}
	if got := v.dnsAt(name); got != at {
		v.t.Errorf("record of %s: %q, want %q", name, got, at)
	}
}

func (v *viaRig) sent(name string) string {
	for _, d := range v.lastProxyArgs().Domains {
		if d.Host == name {
			return d.Via
		}
	}
	return "absent"
}

func (v *viaRig) later() { v.now = v.now.Add(moveSettle + time.Minute) }

func (v *viaRig) finishMoves() MovesOut {
	v.t.Helper()
	out, err := v.sys("domains.finish_moves")
	if err != nil {
		v.t.Fatal(err)
	}
	return out.(MovesOut)
}

func finish(in *DomainViaIn)    { in.Finish = true }
func switchNow(in *DomainViaIn) { in.Now = true }

const (
	atDirect = "A " + addr4
	atTunnel = "CNAME tunnel proxied"
)

func TestSetViaBothWays(t *testing.T) {
	for _, name := range []string{viaName1, viaWildcard} {
		t.Run(name, func(t *testing.T) {
			v := newViaRig(t)
			v.direct(name)
			v.is(name, "direct", atDirect)

			out := v.mustSet(name, "tunnel")
			v.is(name, "moving>tunnel", atTunnel)
			if v.sent(name) != "moving" || out.Domain.Via != "moving" || out.Domain.ViaTo != "tunnel" || out.RecordResult.Done {
				t.Errorf("served %q, %+v", v.sent(name), out.RecordResult)
			}
			if _, err := v.invoke(v.user(true), "tunnel.remove", TunnelRemoveIn{}); err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("removal during a move: %v", err)
			}
			// DNS answers, but a resolver may still keep the old answer.
			if o := v.finishMoves(); len(o.Finished) != 0 {
				t.Errorf("too early: %+v", o)
			}
			v.later()
			if o := v.finishMoves(); !slices.Equal(o.Finished, []string{name}) {
				t.Fatalf("%+v", o)
			}
			v.is(name, "tunnel", atTunnel)
			if v.sent(name) != "tunnel" {
				t.Errorf("served %q", v.sent(name))
			}

			// Back: without a certificate the record stays until the admin accepts the gap.
			out = v.mustSet(name, "direct")
			v.is(name, "moving>direct", atTunnel)
			if v.sent(name) != "moving" || out.RecordResult.Message == "" {
				t.Errorf("served %q, %+v", v.sent(name), out.RecordResult)
			}
			v.later()
			if o := v.finishMoves(); len(o.Finished) != 0 {
				t.Errorf("without a certificate: %+v", o)
			}
			v.certFor(name)
			v.answers(domaincheck.VerdictReaches, addr4)
			v.finishMoves()
			v.is(name, "moving>direct", atDirect)
			v.later()
			v.finishMoves()
			v.is(name, "direct", atDirect)
			if v.sent(name) != "" {
				t.Errorf("served %q", v.sent(name))
			}
		})
	}
}

func TestSetViaSwitchNowAndFinish(t *testing.T) {
	v := newViaRig(t)
	v.direct(viaName1)
	v.mustSet(viaName1, "tunnel")
	out := v.mustSet(viaName1, "tunnel", finish)
	v.is(viaName1, "tunnel", atTunnel)
	if !out.RecordResult.Done {
		t.Errorf("%+v", out.RecordResult)
	}
	v.mustSet(viaName1, "direct", switchNow)
	v.is(viaName1, "moving>direct", atDirect)
	v.mustSet(viaName1, "direct", finish)
	v.is(viaName1, "direct", atDirect)
	// The same way again changes nothing.
	n := len(v.cf.Log())
	if out := v.mustSet(viaName1, "direct"); !out.Applied || len(v.cf.Log()) != n {
		t.Errorf("%+v", out)
	}
}

// Each step fails or is cut off in turn, both ways: the name keeps a record, the old way stays
// open, and running it again finishes it.
func TestSetViaFailuresAndCrashes(t *testing.T) {
	batch := func(f cftest.Failure) cftest.Failure {
		f.Method, f.Path, f.Once = "POST", "/dns_records/batch", true
		return f
	}
	steps := []struct {
		name string
		// arm makes the next try fail; heal ends it.
		arm, heal func(v *viaRig)
		changed   bool // the record did change at Cloudflare
		refused   bool // nothing was stored
	}{
		{name: "the rules refuse", refused: true,
			arm: func(*viaRig) {
				edgeCheckTest = func(context.Context, *sql.Tx, int64, string, EdgeKind) error {
					return actions.Conflict("a rule would be broken")
				}
			},
			heal: func(*viaRig) { edgeCheckTest = nil }},
		{name: "the proxy fails",
			arm:  func(v *viaRig) { v.proxyFails(errors.New("boom")) },
			heal: func(v *viaRig) { v.proxyFails(nil) }},
		{name: "Cloudflare refuses the batch",
			arm:  func(v *viaRig) { v.cf.Fail(batch(cftest.Failure{Status: 400, Code: 1004})) },
			heal: func(v *viaRig) { v.cf.Heal() }},
		{name: "Cloudflare is away",
			arm:  func(v *viaRig) { v.cf.Fail(batch(cftest.Failure{Status: 502})) },
			heal: func(v *viaRig) { v.cf.Heal() }},
		{name: "the answer is lost", changed: true,
			arm:  func(v *viaRig) { v.cf.Fail(batch(cftest.Failure{Status: 502, After: true})) },
			heal: func(v *viaRig) { v.cf.Heal() }},
	}
	for _, name := range []string{viaName1, viaWildcard} {
		for _, to := range []string{"tunnel", "direct"} {
			for _, s := range steps {
				t.Run(name+" to "+to+": "+s.name, func(t *testing.T) {
					v := newViaRig(t)
					t.Cleanup(func() { edgeCheckTest = nil })
					v.direct(name)
					from, was, then := "direct", atDirect, atTunnel
					if to == "direct" {
						v.mustSet(name, "tunnel")
						v.mustSet(name, "tunnel", finish)
						v.certFor(name)
						from, was, then = "tunnel", atTunnel, atDirect
						if s.refused { // the rules are asked for a direct name only when it is proxied
							mustExec(t, v.st, `UPDATE domains SET proxied = 1 WHERE name = ?`, name)
						}
					}
					s.arm(v)
					_, err := v.set(name, to)
					if s.refused {
						if err == nil {
							t.Fatal("accepted")
						}
						v.is(name, from, was)
					} else if s.changed {
						v.is(name, "moving>"+to, then)
					} else {
						v.is(name, "moving>"+to, was)
					}
					s.heal(v)
					// The daily run does what a crashed process left.
					if !s.refused {
						v.finishMoves()
					} else {
						v.mustSet(name, to)
					}
					want := then
					if to == "direct" && s.refused {
						want = atDirect + " proxied"
					}
					v.is(name, "moving>"+to, want)
					v.mustSet(name, to, finish)
					v.is(name, to, want)
					if n := v.count(`SELECT count(*) FROM dns_records WHERE name = ? AND state <> 'ok'`, name); n != 0 {
						t.Errorf("%d rows are not ok", n)
					}
					if n := v.count(`SELECT count(*) FROM dns_records WHERE name = ?`, name); n != 1 {
						t.Errorf("%d rows", n)
					}
				})
			}
		}
	}
}

func TestSetViaTurnsRound(t *testing.T) {
	v := newViaRig(t)
	v.direct(viaName1)
	// Before the record changed: back at once, once DNS answers this server.
	v.cf.Fail(cftest.Failure{Method: "POST", Path: "/dns_records/batch", Status: 400, Code: 1004})
	v.mustSet(viaName1, "tunnel")
	v.cf.Heal()
	v.answers(domaincheck.VerdictReaches, addr4)
	v.later()
	n := v.cf.Writes()
	v.mustSet(viaName1, "direct")
	v.is(viaName1, "direct", atDirect)
	if got := v.cf.Writes(); got != n {
		t.Errorf("%d writes", got-n)
	}
}

func TestSetViaRefusals(t *testing.T) {
	v := newViaRig(t)
	v.direct(viaName1)
	refused := func(what, name, via, want string) {
		t.Helper()
		_, err := v.set(name, via)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", what, err)
		}
		if n := v.count(`SELECT count(*) FROM domains WHERE via <> 'direct'`); n != 0 {
			t.Errorf("%s: stored", what)
		}
	}
	for _, a := range []actions.Actor{v.user(false), actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin)} {
		if _, err := v.invoke(a, "domains.set_via", DomainViaIn{Name: viaName1, Via: "tunnel"}); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%T: %v", a, err)
		}
		if _, err := v.invoke(a, "domains.add", DomainAddIn{Service: "p/web", Name: "new.tunnel-zone.com", viaAddIn: viaAddIn{Via: "tunnel"}}); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("add %T: %v", a, err)
		}
	}
	v.add("other.example.org")
	refused("no zone", "other.example.org", "tunnel", "no stored Cloudflare zone")
	const other = "other-token-eeeeeeeeeeeeeeeeeeeeeeeeeee1111"
	v.cf.SetToken(other, cftest.Token{Zones: []string{"z1"}})
	if _, err := v.dnsRig.set("example.com", other); err != nil {
		t.Fatal(err)
	}
	v.add("app.example.com")
	refused("another account", "app.example.com", "tunnel", "another Cloudflare account")
	v.add("a.b.tunnel-zone.com")
	refused("deep", "a.b.tunnel-zone.com", "tunnel", "this deep")
	v.add("hand.tunnel-zone.com")
	v.cf.Put("z9", cloudflare.Record{Type: "A", Name: "hand.tunnel-zone.com", Content: "203.0.113.9"})
	refused("a foreign record", "hand.tunnel-zone.com", "tunnel", "203.0.113.9")
	v.box.set(func() { v.box.state = agentops.TunnelNotConnected })
	refused("not connected", viaName1, "tunnel", "not connected")
	v.box.set(func() { v.box.state = agentops.TunnelConnected })
	mustExec(t, v.st, `INSERT INTO domains (name, kind, created_at) VALUES ('panel.tunnel-zone.com', 'panel', '2026-12-01T00:00:00Z')`)
	refused("the panel", "panel.tunnel-zone.com", "tunnel", "panel")
	v.must(v.user(true), "tunnel.remove", TunnelRemoveIn{})
	refused("no tunnel", viaName1, "tunnel", "create it first")
	v.is(viaName1, "direct", atDirect)
}

func TestAddViaTunnel(t *testing.T) {
	v := newViaRig(t)
	name := "new.tunnel-zone.com"
	out := v.must(v.user(true), "domains.add", DomainAddIn{Service: "p/web", Name: name, viaAddIn: viaAddIn{Via: "tunnel"}}).(DomainChangeOut)
	v.is(name, "tunnel", atTunnel)
	if out.Domain.Via != "tunnel" || out.RecordResult == nil || !out.RecordResult.Done || v.sent(name) != "tunnel" {
		t.Errorf("%+v %+v", out.Domain, out.RecordResult)
	}
	// Fix it writes the tunnel's record again, not an address.
	mustExec(t, v.st, `UPDATE dns_records SET state = 'missing', cf_record_id = NULL`)
	for _, r := range v.cf.Records("z9") {
		c, err := v.dns.API.Client(zoneToken)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.DeleteRecord(context.Background(), "z9", r.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := v.fix(name); err != nil {
		t.Fatal(err)
	}
	v.is(name, "tunnel", atTunnel)
	// A new address leaves the CNAME alone.
	v.address("", "93.184.216.99", "")
	v.is(name, "tunnel", atTunnel)
	// Removing the domain queues the CNAME and deletes it.
	v.remove(name, false)
	if n := len(v.cf.Records("z9")); n != 0 {
		t.Errorf("%d records stay", n)
	}
}

func (v *viaRig) proxyFails(err error) {
	v.px.mu2.Lock()
	defer v.px.mu2.Unlock()
	v.px.failWith = err
}

func TestAddWildcardViaTunnel(t *testing.T) {
	v := newViaRig(t)
	v.must(v.user(true), "domains.add", DomainAddIn{Service: "p/web", Name: viaWildcard, viaAddIn: viaAddIn{Via: "tunnel"}})
	v.is(viaWildcard, "tunnel", atTunnel)
	if v.sent(viaWildcard) != "tunnel" {
		t.Errorf("served %q", v.sent(viaWildcard))
	}
}

// A lost tunnel (its server was enrolled again) does not keep a name: it moves back to direct.
func TestSetViaDirectFromALostTunnel(t *testing.T) {
	v := newViaRig(t)
	v.direct(viaName1)
	v.mustSet(viaName1, "tunnel")
	v.mustSet(viaName1, "tunnel", finish)
	mustExec(t, v.st, `UPDATE tunnels SET secret = NULL, state = 'lost'`)
	v.mustSet(viaName1, "direct", switchNow)
	v.mustSet(viaName1, "direct", finish)
	v.is(viaName1, "direct", atDirect)
	v.must(v.user(true), "tunnel.remove", TunnelRemoveIn{})
}
