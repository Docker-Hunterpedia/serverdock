package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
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
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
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
	x.dns.Moves = func(ctx context.Context, name string) error {
		raw, err := json.Marshal(MovesIn{Name: name})
		if err != nil {
			return err
		}
		_, err = x.inv.Invoke(ctx, "domains.finish_moves", raw, actions.Options{})
		return err
	}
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

// loseTunnel is what enrolling the server again does, and a second create.
func (v *viaRig) newTunnel() TunnelCreateOut {
	v.t.Helper()
	mustExec(v.t, v.st, `UPDATE tunnels SET secret = NULL, state = 'lost' WHERE state = 'on'`)
	out := v.must(v.user(true), "tunnel.create", TunnelCreateIn{Accept: true, AccountToken: accountToken}).(TunnelCreateOut)
	v.cn = out.Tunnel.TunnelID + ".cfargotunnel.com"
	return out
}

// A move never finishes onto a lost tunnel, and a new tunnel takes the records over.
func TestSetViaNeverFinishesOntoALostTunnel(t *testing.T) {
	v := newViaRig(t)
	v.direct(viaName1)
	v.mustSet(viaName1, "tunnel")
	old := v.cn
	mustExec(t, v.st, `UPDATE tunnels SET secret = NULL, state = 'lost'`)
	v.later()
	if _, err := v.set(viaName1, "tunnel", finish); err == nil || !strings.Contains(err.Error(), "tunnel is gone") {
		t.Errorf("finished onto a lost tunnel: %v", err)
	}
	if o := v.finishMoves(); len(o.Finished) != 0 {
		t.Errorf("%+v", o)
	}
	v.newTunnel()
	if old == v.cn {
		t.Fatal("same tunnel")
	}
	v.is(viaName1, "moving>tunnel", atTunnel)
	v.mustSet(viaName1, "tunnel", finish)
	v.is(viaName1, "tunnel", atTunnel)
}

func TestNewTunnelRepointsItsNames(t *testing.T) {
	v := newViaRig(t)
	v.direct(viaName1)
	v.mustSet(viaName1, "tunnel")
	v.mustSet(viaName1, "tunnel", finish)
	v.direct("back.tunnel-zone.com")
	v.mustSet("back.tunnel-zone.com", "tunnel")
	v.mustSet("back.tunnel-zone.com", "tunnel", finish)
	v.mustSet("back.tunnel-zone.com", "direct") // waits for its certificate
	out := v.newTunnel()
	v.is(viaName1, "tunnel", atTunnel)
	if !strings.Contains(out.Problem, "back.tunnel-zone.com") || strings.Contains(out.Problem, viaName1) {
		t.Errorf("problem: %q", out.Problem)
	}
	// Its record is not repaired daily, so the check says why the move itself waits.
	if why := v.dns.moveProblem(context.Background(), "back.tunnel-zone.com"); why == "" || strings.Contains(why, "old tunnel") {
		t.Errorf("move problem: %q", why)
	}
	// A repoint that failed is done by set_via with the same way.
	v.cf.Fail(cftest.Failure{Method: "PUT", Status: 502})
	out = v.newTunnel()
	if !strings.Contains(out.Problem, viaName1) {
		t.Errorf("problem: %q", out.Problem)
	}
	v.cf.Heal()
	if res := v.mustSet(viaName1, "tunnel").RecordResult; res == nil || !res.Done {
		t.Errorf("%+v", res)
	}
	v.is(viaName1, "tunnel", atTunnel)
}

func TestSetViaDirectAfterAnAddressChange(t *testing.T) {
	v := newViaRig(t)
	v.direct(viaName1)
	v.mustSet(viaName1, "tunnel")
	v.mustSet(viaName1, "tunnel", finish)
	v.mustSet(viaName1, "direct", switchNow)
	v.address("", "93.184.216.99", "")
	v.cf.Fail(cftest.Failure{Method: "PUT", Status: 502})
	if out := v.mustSet(viaName1, "direct", finish); out.RecordResult.Done {
		t.Errorf("finished on the old address: %+v", out.RecordResult)
	}
	v.cf.Heal()
	v.mustSet(viaName1, "direct", finish)
	v.is(viaName1, "direct", "A 93.184.216.99")
}

// A token's check reads; a user's check asks for the audited system action, which the write gate
// refuses during an update; a check does not restart the wait.
func TestCheckOfAMovingName(t *testing.T) {
	v := newViaRig(t)
	v.direct(viaName1)
	v.certFor(viaName1)
	v.cf.Fail(cftest.Failure{Method: "POST", Path: "/dns_records/batch", Status: 429, RetryAfter: "1"})
	out := v.mustSet(viaName1, "tunnel")
	if strings.Contains(out.RecordResult.Message, "Fix it") || out.RecordResult.Done {
		t.Errorf("%+v", out.RecordResult)
	}
	v.cf.Heal()
	time.Sleep(1100 * time.Millisecond) // the limit is over: the client keeps real time
	check := func(a actions.Actor) DomainCheckOut {
		v.t.Helper()
		return v.must(a, "domains.check", DomainCheckIn{Name: viaName1}).(DomainCheckOut)
	}
	token := actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin)
	if got := check(token).MoveProblem; got == "" || strings.Contains(got, "Fix it") {
		t.Errorf("why: %q", got)
	}
	v.is(viaName1, "moving>tunnel", atDirect)
	closed := true
	v.reg.SetWriteGate(func() bool { return closed })
	check(v.user(true))
	v.is(viaName1, "moving>tunnel", atDirect)
	closed = false
	n := v.count(`SELECT count(*) FROM audit_log WHERE action = 'domains.finish_moves'`)
	check(v.user(true))
	v.is(viaName1, "moving>tunnel", atTunnel)
	if v.count(`SELECT count(*) FROM audit_log WHERE action = 'domains.finish_moves'`) <= n {
		t.Error("not audited")
	}
	v.later()
	check(v.user(true))
	if got := v.wayIs(viaName1); got != "tunnel" {
		t.Errorf("a check did not finish: %s", got)
	}
}

// The direct way stays open while the tunnel is down; only Finish with switch_now closes it.
func TestSetViaKeepsDirectWhileTheTunnelIsDown(t *testing.T) {
	v := newViaRig(t)
	v.direct(viaName1)
	v.mustSet(viaName1, "tunnel")
	v.box.set(func() { v.box.state = agentops.TunnelNotConnected })
	v.later()
	v.finishMoves()
	if out := v.mustSet(viaName1, "tunnel", finish); out.RecordResult.Done || !strings.Contains(out.RecordResult.Message, "switch_now") {
		t.Errorf("%+v", out.RecordResult)
	}
	v.is(viaName1, "moving>tunnel", atTunnel)
	v.mustSet(viaName1, "tunnel", finish, switchNow)
	v.is(viaName1, "tunnel", atTunnel)
}

func TestRevokedServersNamesDoNotKeepItsTunnel(t *testing.T) {
	v := newViaRig(t)
	mustExec(t, v.st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('web1', 'revoked', 'x', 'x')`)
	mustExec(t, v.st, `INSERT INTO tunnels(server_name, cf_account_id, cf_tunnel_id, name, secret, state, created_at, updated_at) VALUES ('web1', ?, 't-web1', 'n', x'00', 'on', 'x', 'x')`, cfAccount)
	v.direct(viaName1)
	mustExec(t, v.st, `INSERT INTO projects(name, server_name, created_at) VALUES ('far', 'web1', 'x')`)
	var pid int64
	if err := v.st.R.QueryRow(`SELECT id FROM projects WHERE name = 'far'`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	mustExec(t, v.st, `UPDATE domains SET via = 'tunnel', service_id = ?`, addServiceTo(t, v.st, pid, "web"))
	rm := v.must(v.user(true), "tunnel.remove", TunnelRemoveIn{Server: "web1", AccountToken: accountToken}).(TunnelRemoveOut)
	if v.count(`SELECT count(*) FROM tunnels WHERE server_name = 'web1'`) != 0 {
		t.Errorf("%+v", rm)
	}
}

// A backup from before a move knows the address record; Cloudflare holds our CNAME.
func TestSetViaAfterARestoreFromBeforeTheMove(t *testing.T) {
	v := newViaRig(t)
	v.direct(viaName1)
	v.mustSet(viaName1, "tunnel")
	mustExec(t, v.st, `UPDATE domains SET via = 'direct', via_to = NULL`)
	mustExec(t, v.st, `UPDATE dns_records SET kind = 'address', type = 'A', content = ?, cf_record_id = 'gone', proxied = 0, state = 'ok'`, addr4)
	v.mustSet(viaName1, "tunnel")
	v.is(viaName1, "moving>tunnel", atTunnel)
	v.mustSet(viaName1, "tunnel", finish)
	v.is(viaName1, "tunnel", atTunnel)
	if n := v.count(`SELECT count(*) FROM dns_records`); n != 1 {
		t.Errorf("%d rows", n)
	}
}

func TestSetViaSaysThatTheTunnelIsGone(t *testing.T) {
	v := newViaRig(t)
	v.direct(viaName1)
	v.mustSet(viaName1, "tunnel")
	v.mustSet(viaName1, "tunnel", finish)
	v.direct("half.tunnel-zone.com")
	v.mustSet("half.tunnel-zone.com", "tunnel")
	mustExec(t, v.st, `UPDATE tunnels SET secret = NULL, state = 'lost'`)
	out := v.mustSet(viaName1, "tunnel")
	if out.RecordResult == nil || out.RecordResult.Done || len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0], "not reachable") {
		t.Errorf("%+v %v", out.RecordResult, out.Warnings)
	}
	for _, name := range []string{"half.tunnel-zone.com", "new.tunnel-zone.com"} {
		if name == "new.tunnel-zone.com" {
			v.direct(name)
		}
		if _, err := v.set(name, "tunnel"); err == nil || !strings.Contains(err.Error(), "tunnel") {
			t.Errorf("%s: %v", name, err)
		}
	}
	v.is("new.tunnel-zone.com", "direct", atDirect)
}

// A Cloudflare that hangs holds a new tunnel's repointing for one budget, not for each name;
// what is left is said by domains.check and repointed by the daily run.
func TestRepointWithAHangingCloudflare(t *testing.T) {
	v := newViaRig(t)
	names := []string{"a.tunnel-zone.com", "b.tunnel-zone.com", "c.tunnel-zone.com"}
	for _, n := range names {
		v.must(v.user(true), "domains.add", DomainAddIn{Service: "p/web", Name: n, viaAddIn: viaAddIn{Via: "tunnel"}})
	}
	old := sweepBudget
	sweepBudget = time.Second
	t.Cleanup(func() { sweepBudget = old })
	v.cf.Fail(cftest.Failure{Method: "PUT", Path: "/dns_records/", Hang: true})
	writes := v.cf.Writes()
	start := time.Now()
	out := v.newTunnel()
	if d := time.Since(start); d > 8*time.Second {
		t.Errorf("took %v", d)
	}
	// One tunnel made, one record tried.
	if got := v.cf.Writes() - writes; got > 2 {
		t.Errorf("%d writes", got)
	}
	for _, n := range names {
		if !strings.Contains(out.Problem, n) {
			t.Errorf("%s is not named: %q", n, out.Problem)
		}
	}
	for _, n := range names {
		got := v.must(v.user(true), "domains.check", DomainCheckIn{Name: n}).(DomainCheckOut).MoveProblem
		if !strings.Contains(got, "old tunnel") {
			t.Errorf("%s: %q", n, got)
		}
	}
	v.cf.Heal()
	h := &Housekeeping{DNS: v.dns, DB: v.st, Run: v.inv}
	if _, err := h.DNSRecordsTask(context.Background()); err != nil && !errors.Is(err, housekeeping.ErrSkipped) {
		t.Fatal(err)
	}
	for _, n := range names {
		v.is(n, "tunnel", atTunnel)
	}
}

// The reason a move waited goes with its domain, and the reason of now replaces an older one.
func TestMoveProblemIsTheOneOfNow(t *testing.T) {
	v := newViaRig(t)
	v.direct(viaName1)
	v.mustSet(viaName1, "tunnel")
	why := func() string { return v.dns.moveProblem(context.Background(), viaName1) }
	if !strings.Contains(why(), "Finish closes it") {
		t.Fatalf("%q", why())
	}
	v.dns.replaceMoveProblem(context.Background(), viaName1, errors.New("the server is offline"))
	if !strings.Contains(why(), "offline") || strings.Contains(why(), "Finish") {
		t.Errorf("%q", why())
	}
	v.remove(viaName1, false)
	if n := v.count(`SELECT count(*) FROM meta WHERE key LIKE 'dns.move_problem.%'`); n != 0 {
		t.Errorf("%d kept", n)
	}
	// A domain that went with its service: the sweep tidies up.
	mustExec(t, v.st, `INSERT INTO meta(key, value) VALUES ('dns.move_problem.gone.example.com', 'x')`)
	v.sweepNow()
	if n := v.count(`SELECT count(*) FROM meta WHERE key LIKE 'dns.move_problem.%'`); n != 0 {
		t.Errorf("%d kept", n)
	}
}
