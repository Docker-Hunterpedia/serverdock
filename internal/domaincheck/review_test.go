package domaincheck

import (
	"context"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

func envWith(own []string, nets []string, complete bool) func(context.Context) (Env, error) {
	return func(context.Context) (Env, error) {
		p := netpolicy.Policy{}
		for _, a := range own {
			p.Own = append(p.Own, netip.MustParseAddr(a))
		}
		for _, n := range nets {
			p.Nets = append(p.Nets, netip.MustParsePrefix(n))
		}
		return Env{Policy: p, Complete: complete}, nil
	}
}

// An address on one of this server's interfaces counts as "this server" only when it is
// public: no CA can reach a private one.
func TestOwnPrivateAddressIsNotThisServer(t *testing.T) {
	d := &dialLog{}
	for _, a := range []string{"10.0.0.5", "192.168.1.9", "100.64.3.3", "fd00::5"} {
		c := checker(res(nil, nil), d)
		r := res(nil, nil)
		if strings.Contains(a, ":") {
			r.v6[example] = []string{a}
		} else {
			r.v4[example] = []string{a}
		}
		c.Resolver = r
		c.Env = envWith([]string{a, myIP}, nil, true)
		got, _ := c.Check(context.Background(), Input{Name: example})
		if got.Code != "dns_private" || got.Addrs[0].Verdict != VerdictPrivate || !strings.Contains(got.Message.Happened, a) || !strings.Contains(got.Message.ToDo, myIP) {
			t.Errorf("%s: %s %+v", a, got.Code, got.Message)
		}
	}
	// A public interface address next to it does not hide the problem.
	c := checker(res([]string{"10.0.0.5", myIP}, nil), d)
	c.Env = envWith([]string{"10.0.0.5", myIP}, nil, true)
	if got, _ := c.Check(context.Background(), Input{Name: example}); got.Code != "dns_private" || got.Findings[0].Code != "dns_private" {
		t.Errorf("%s", got.Code)
	}
}

// NXDOMAIN needs both families to say so; one NXDOMAIN and one "no data" is "no records".
func TestNXDomainNeedsBothFamilies(t *testing.T) {
	d := &dialLog{}
	r := res(nil, nil)
	r.nx[example] = true // the fake answers NXDOMAIN for both
	if got, _ := checker(r, d).Check(context.Background(), Input{Name: example}); got.Code != "dns_nxdomain" {
		t.Errorf("%s", got.Code)
	}
	m := &mixedResolver{res(nil, nil)}
	if got, _ := checker(m, d).Check(context.Background(), Input{Name: example}); got.Code != "dns_none" {
		t.Errorf("one NXDOMAIN and one empty answer: %s", got.Code)
	}
}

// mixedResolver answers NXDOMAIN to A and "no data" to AAAA.
type mixedResolver struct{ *fakeResolver }

func (m *mixedResolver) LookupAddrs(ctx context.Context, name string, v6 bool) ([]netip.Addr, Status, error) {
	if !v6 {
		return nil, StatusNXDomain, nil
	}
	return nil, StatusOK, nil
}

// The CA name must match exactly; an unknown critical tag gives no verdict.
func TestCAAExactMatchAndCriticalTags(t *testing.T) {
	for value, blocked := range map[string]bool{
		"letsencrypt.org": false, "LetsEncrypt.org": false, " letsencrypt.org ; accounturi=x": false,
		"notletsencrypt.org": true, "letsencrypt.org.evil.example": true, "xletsencrypt.org": true, "sub.letsencrypt.org": true, "": true, ";": true,
	} {
		r, ok := evalCAA("example.com", []CAA{{Tag: "issue", Value: value}}, "letsencrypt.org")
		if !ok || r.Blocked != blocked {
			t.Errorf("%q: blocked=%v ok=%v", value, r.Blocked, ok)
		}
	}
	if _, ok := evalCAA("example.com", []CAA{{Flag: 128, Tag: "futuretag", Value: "x"}, {Tag: "issue", Value: "digicert.com"}}, "letsencrypt.org"); ok {
		t.Error("an unknown critical tag gave a verdict")
	}
	if r, ok := evalCAA("example.com", []CAA{{Flag: 128, Tag: "iodef", Value: "x"}, {Tag: "issue", Value: "digicert.com"}}, "letsencrypt.org"); !ok || !r.Blocked {
		t.Error("a known critical tag changed the verdict")
	}
	if r, ok := evalCAA("example.com", []CAA{{Flag: 0, Tag: "futuretag", Value: "x"}}, "letsencrypt.org"); !ok || r.Blocked {
		t.Error("an unknown tag that is not critical blocked")
	}
}

// A hung Docker (an Env that waits for its context) cannot use up the check: DNS is
// answered, nothing is probed, and the text says the view was incomplete.
func TestHungEnvDoesNotEatTheCheck(t *testing.T) {
	srv := newProbeServer(t, "answer", "")
	d := &dialLog{to: srv.Listener.Addr().String()}
	c := checker(res([]string{pubA, myIP}, nil), d)
	c.Deadline = 3 * time.Second
	c.Env = func(ctx context.Context) (Env, error) {
		<-ctx.Done()
		return Env{Policy: netpolicy.Policy{Own: []netip.Addr{netip.MustParseAddr(myIP)}}}, ctx.Err()
	}
	start := time.Now()
	got, _ := c.Check(context.Background(), Input{Name: example})
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("took %v", el)
	}
	if len(d.asked()) != 0 || srv.hits.Load() != 0 {
		t.Errorf("probed with an incomplete view: %v", d.asked())
	}
	for _, a := range got.Addrs {
		if a.Addr == pubA && a.Verdict != VerdictNotTested || a.Addr == myIP && a.Verdict != VerdictThisServer {
			t.Errorf("%+v", a)
		}
	}
	if got.Code != "reach_unknown" || !strings.Contains(got.Message.Happened, "didn't send a test request this time") || !strings.Contains(got.Message.Happened, "couldn't read all of this server's networks") || strings.Contains(got.Message.Happened, "routers") {
		t.Errorf("%s: %s", got.Code, got.Message.Happened)
	}
	// DNS findings are still right with the same hung Env.
	c.Resolver = res(nil, nil)
	if got, _ = c.Check(context.Background(), Input{Name: example}); got.Code != "dns_none" {
		t.Errorf("%s", got.Code)
	}
}

// The on-link network of an interface is refused, public ones included.
func TestProbeRefusesTheOnLinkNetworkOfAnInterface(t *testing.T) {
	srv := newProbeServer(t, "answer", "")
	d := &dialLog{to: srv.Listener.Addr().String()}
	c := checker(res([]string{"1.1.1.9"}, []string{"2606:4700:4700::9"}), d)
	c.Env = envWith([]string{myIP}, []string{"1.1.1.0/24", "2606:4700:4700::/64"}, true)
	got, _ := c.Check(context.Background(), Input{Name: example})
	if len(d.asked()) != 0 || got.Code != "reach_unknown" || !strings.Contains(got.Message.Happened, "directly connected") {
		t.Errorf("%v %s %s", d.asked(), got.Code, got.Message.Happened)
	}
}

// The three "couldn't confirm" sentences: probed with no answer, not tested, private.
func TestReachUnknownVariants(t *testing.T) {
	d := &dialLog{} // refuses
	got, _ := checker(res([]string{pubA}, nil), d).Check(context.Background(), Input{Name: example})
	if !strings.Contains(got.Message.Happened, "routers") {
		t.Errorf("a probe with no answer: %s", got.Message.Happened)
	}
	c := checker(res([]string{pubA}, nil), d)
	c.ProbeAnswer = nil
	got, _ = c.Check(context.Background(), Input{Name: example})
	if !strings.Contains(got.Message.Happened, "didn't send a test request this time (testing isn't set up") || strings.Contains(got.Message.Happened, "routers") {
		t.Errorf("no prober: %s", got.Message.Happened)
	}
	d = &dialLog{}
	c = checker(res([]string{pubA}, nil), d)
	c.Rand = failingReader{}
	got, _ = c.Check(context.Background(), Input{Name: example})
	if !strings.Contains(got.Message.Happened, "didn't send a test request this time (it couldn't make a test code)") || len(d.asked()) != 0 {
		t.Errorf("nonce failure: %s", got.Message.Happened)
	}
	c = checker(res([]string{pubA, pubB, pubC}, nil), &dialLog{})
	got, _ = c.Check(context.Background(), Input{Name: example})
	if got.Addrs[2].Verdict != VerdictNotTested || got.Code != "reach_unknown" {
		t.Fatalf("%+v", got.Addrs)
	}
	c = checker(res([]string{pubA, pubB, pubC}, nil), &dialLog{to: newProbeServer(t, "answer", "").Listener.Addr().String()})
	got, _ = c.Check(context.Background(), Input{Name: example})
	if got.Code != "reach_unknown" || !strings.Contains(got.Message.Happened, "at most two addresses of each kind") {
		t.Errorf("cap: %s %s", got.Code, got.Message.Happened)
	}
}
