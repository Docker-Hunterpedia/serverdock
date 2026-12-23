package agentops

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// The size of the largest proxy_apply with the fields of plan 0041 and of plan 0040 (guard and
// closed, on every route and domain), at 40 characters a name.
//
// The plans expected the largest allowed request to fit one line. It does not once every name
// carries every mark and the rules are at their limit, so a change that would not fit has to be
// refused when it is saved (plans 0040 and 0041, the steps that open these fields). The second
// half pins that, so nobody takes the fit for granted.
func TestLargestProxyApplyAgainstTheRequestLine(t *testing.T) {
	name := func(i int) string { return fmt.Sprintf("d%03d.%s.example.com", i, strings.Repeat("a", 23)) }
	const upstream = "100.127.255.254:65535"
	const guard = 1 << 53 // the largest service id a policy may name

	a := ApplyArgs{RetryFailed: true, ACME: &ACMESpec{Email: strings.Repeat("e", 60) + "@example.com"}}
	for i := range MaxRoutes {
		a.Routes = append(a.Routes, Route{Port: 65000 + i%500, Upstream: upstream, Rules: MaxRoutes, Guard: guard, Closed: true})
	}
	for i := range MaxDomains {
		a.Domains = append(a.Domains, DomainSpec{Host: name(i), Upstream: upstream, Rules: MaxRoutes, Guard: guard, Closed: true})
	}
	a.Rules = []proxyspec.SiteRules{{Maintenance: true}}
	raw, err := json.Marshal(a.Rules)
	if err != nil {
		t.Fatal(err)
	}
	a.Rules[0].Message = strings.Repeat("m", proxyspec.MaxRulesBytes-len(raw)-len(`,"message":""`))

	size := func() int {
		line, err := json.Marshal(map[string]any{"op": agent.OpProxyApply, "args": a})
		if err != nil {
			t.Fatal(err)
		}
		return len(line)
	}
	plain := size()
	t.Logf("every name plain: %d bytes of %d", plain, agent.MaxRequestLine)
	if plain > agent.MaxRequestLine {
		t.Errorf("a full install with no marks is %d bytes; one line holds %d", plain, agent.MaxRequestLine)
	}

	a.Tunnel = true
	for i := range a.Domains {
		d := &a.Domains[i]
		d.Test, d.Paused, d.Proxied, d.Challenge, d.Via = true, true, true, proxyspec.ChallengeDNS, proxyspec.ViaMoving
		if i%10 != 0 { // a redirect stays within a service's ten names
			d.Redirect = &proxyspec.HostRedirect{Host: name(i - i%10), Permanent: true}
		}
	}
	full := size()
	t.Logf("every name with every mark: %d bytes of %d", full, agent.MaxRequestLine)
	if full <= agent.MaxRequestLine {
		t.Errorf("the worst case fits now (%d bytes): assert that instead", full)
	}
}
