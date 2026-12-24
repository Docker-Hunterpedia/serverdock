package agentops

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// The largest proxy_apply the other limits allow is built by the hub and accepted by the agent:
// 200 names of 253 characters with every mark, all of them uploaded, 100 ports and the site
// rules at their limit, with the fields of plan 0040 (guard and closed).
func TestTheLargestProxyApplyFitsItsRequestLine(t *testing.T) {
	name := func(i int) string {
		l := strings.Repeat("a", 63)
		return fmt.Sprintf("d%03d%s.%s.%s.%s", i, l[4:], l, l, l[:61])
	}
	if n, err := domains.ParseName(name(199)); err != nil || len(n.ASCII) != 253 {
		t.Fatalf("the test's names: %d characters, %v", len(n.ASCII), err)
	}
	const upstream = "100.127.255.254:65535"
	a := ApplyArgs{RetryFailed: true, Tunnel: true, ACME: &ACMESpec{Email: strings.Repeat("e", 60) + "@example.com"},
		Panel: &PanelSpec{Domain: name(0), KeepIP: true, Paused: true, FailedAt: "2026-01-01T00:00:00Z"}}
	for i := range MaxRoutes {
		a.Routes = append(a.Routes, Route{Port: 65000 + i%500, Upstream: upstream, Rules: MaxRoutes, Guard: maxGuard, Closed: true})
	}
	for i := range MaxDomains {
		a.Domains = append(a.Domains, DomainSpec{Host: name(i), Upstream: upstream, Rules: MaxRoutes, Test: true, Paused: true, Proxied: true, Guard: maxGuard, Closed: true,
			Challenge: proxyspec.ChallengeDNS, Via: proxyspec.ViaMoving})
		a.Uploaded = append(a.Uploaded, name(i))
		if i%10 != 0 { // a redirect stays within a service's ten names
			a.Domains[i].Redirect = &proxyspec.HostRedirect{Host: name(i - i%10), Permanent: true}
		}
	}
	// Plan 0043: a server holds at most 150 containers once a service wants more than one, so
	// the most that pools can add is 75 of two addresses (each is named once), and every
	// route and domain names one.
	for range 75 {
		a.Pools = append(a.Pools, []string{upstream, upstream})
	}
	last := len(a.Pools) - 1
	for i := range a.Routes {
		a.Routes[i].Pool = &last
	}
	for i := range a.Domains {
		a.Domains[i].Pool = &last
	}
	// The rules of all apps together are bounded as JSON.
	a.Rules = []proxyspec.SiteRules{{Maintenance: true, Message: strings.Repeat("m", proxyspec.MaxRulesBytes-64)}}

	line, err := agent.MarshalRequest(agent.OpProxyApply, a, agent.ProtocolVersion)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.ParseV1Request(line[:len(line)-1]); err != nil {
		t.Fatal(err)
	}
	size := len(line)
	t.Logf("%d bytes of %d", size, agent.MaxProxyApplyRequest)
	if size > agent.MaxProxyApplyRequest || size <= agent.MaxRequestLine {
		t.Errorf("the largest proxy_apply is %d bytes", size)
	}
}
