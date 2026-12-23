package edgepolicy

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"
)

func full() *Policy {
	return &Policy{Version: 3, CloudflareOnly: true, Proxy: &OwnProxy{Header: HeaderRealIP, CIDRs: []string{"203.0.113.0/24", "2001:db8::/48"}},
		RequestID: RequestIDSeparate, Log: &Log{Mode: LogAll, Sample: 1, Days: 7, Address: AddressFull, Hide: []string{"/x"}},
		VisitorPerMin: 600, VisitorBurst: 100, Probes: &Phase{Mode: ModeWatch, WatchUntil: 1}, Excluded: []string{"/api/"},
		Headers: &Headers{NoSniff: true, Frame: "deny"},
		Rules:   []Rule{{ID: 1, Name: "office", Action: ActionOnly, Match: Match{CIDRs: []string{"192.0.2.7/32"}}}}}
}

func TestValidate(t *testing.T) {
	if err := full().ValidateFor(7); err != nil {
		t.Fatal(err)
	}
	global := &Policy{Version: 1, LogMB: 200, Rules: []Rule{{ID: 2, Name: "b", Action: ActionBlock, Match: Match{Countries: []string{"DE"}}}}}
	if err := global.ValidateFor(0); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Policy){
		"no version":       func(p *Policy) { p.Version = 0 },
		"wide proxy":       func(p *Policy) { p.Proxy.CIDRs = []string{"10.0.0.0/8"} },
		"wide v6 proxy":    func(p *Policy) { p.Proxy.CIDRs = []string{"2001::/16"} },
		"host bits":        func(p *Policy) { p.Proxy.CIDRs = []string{"203.0.113.1/24"} },
		"mapped":           func(p *Policy) { p.Proxy.CIDRs = []string{"::ffff:192.0.2.0/120"} },
		"other header":     func(p *Policy) { p.Proxy.Header = "Forwarded" },
		"17 ranges":        func(p *Policy) { p.Proxy.CIDRs = make([]string, 17) },
		"request id":       func(p *Policy) { p.RequestID = "x" },
		"log":              func(p *Policy) { p.Log.Sample = 0 },
		"burst alone":      func(p *Policy) { p.VisitorPerMin = 0 },
		"mode":             func(p *Policy) { p.Probes.Mode = "off" },
		"path":             func(p *Policy) { p.Excluded = []string{"api"} },
		"header":           func(p *Policy) { p.Headers.Frame = "x\r\ny" },
		"control in name":  func(p *Policy) { p.Rules[0].Name = "a\x00" },
		"only with a path": func(p *Policy) { p.Rules[0].Match.Paths = []string{"/a"} },
		"unknown action":   func(p *Policy) { p.Rules[0].Action = "deny" },
		"state off":        func(p *Policy) { p.Rules[0].State = "off" },
		"too many rules":   func(p *Policy) { p.Rules = make([]Rule, MaxRules+1) },
		"too many cidrs": func(p *Policy) {
			for i := range MaxCIDRs + 1 {
				p.Rules[0].Match.CIDRs = append(p.Rules[0].Match.CIDRs, fmt.Sprintf("10.%d.%d.0/24", i/250, i%250))
			}
		},
		"too large": func(p *Policy) {
			for i := range 31 {
				r := Rule{ID: int64(i + 2), Name: "u", Action: ActionBlock}
				for range 8 {
					r.Match.UserAgent = append(r.Match.UserAgent, strings.Repeat("u", 256))
				}
				p.Rules = append(p.Rules, r)
			}
		},
		"log size on an app": func(p *Policy) { p.LogMB = 100 },
	} {
		p := full()
		change(p)
		if p.ValidateFor(7) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, p := range map[string]*Policy{"limits": {Version: 1, VisitorPerMin: 1, VisitorBurst: 1},
		"only": {Version: 1, Rules: full().Rules}, "proxy": {Version: 1, Proxy: full().Proxy}} {
		if p.ValidateFor(0) == nil {
			t.Errorf("policy 0 with %s: accepted", name)
		}
	}
	if full().ValidateFor(-1) == nil || full().ValidateFor(MaxService+1) == nil {
		t.Error("a service out of range was accepted")
	}
}

func TestRestrictsAndEmpty(t *testing.T) {
	var none *Policy
	if none.Restricts() || !none.Empty() || !(&Policy{Version: 4}).Empty() || (&Policy{Version: 1, RequestID: RequestIDSeparate}).Empty() {
		t.Error("Empty")
	}
	only := Rule{ID: 1, Name: "o", Action: ActionOnly, Match: Match{CIDRs: []string{"192.0.2.0/24"}}}
	watch := only
	watch.State = ModeWatch
	if !(&Policy{CloudflareOnly: true}).Restricts() || !(&Policy{Rules: []Rule{only}}).Restricts() ||
		(&Policy{Rules: []Rule{watch}, VisitorPerMin: 1}).Restricts() {
		t.Error("Restricts")
	}
}

func TestProxyNetworks(t *testing.T) {
	o := &OwnProxy{Header: HeaderForwardedFor, CIDRs: []string{"10.1.0.0/24"}}
	if o.CheckProxyNetworks([]netip.Prefix{netip.MustParsePrefix("10.1.0.128/25")}) == nil {
		t.Error("an overlap with a container network was accepted")
	}
	if err := o.CheckProxyNetworks([]netip.Prefix{netip.MustParsePrefix("10.2.0.0/24")}); err != nil {
		t.Error(err)
	}
}

func TestAProxyNobodyElseCanUse(t *testing.T) {
	for _, c := range []string{"173.245.48.0/20", "104.16.1.0/24", "2606:4700::/32", "10.250.3.0/24", "10.250.0.0/16"} {
		o := &OwnProxy{Header: HeaderRealIP, CIDRs: []string{"203.0.113.0/24", c}}
		if _, err := o.Prefixes(); err == nil {
			t.Error(c, "was accepted")
		}
		if (&Policy{Version: 1, Proxy: o}).ValidateFor(1) == nil { // what the agent runs
			t.Error(c, "was accepted in a policy")
		}
	}
}
