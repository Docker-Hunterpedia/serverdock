package proxyspec

import (
	"slices"
	"testing"
)

// Plan 0041: challenge, via and the tunnel flag are config inputs; proxied marks and block rows
// are not, and a block row is never automated.
func TestNewDomainFieldsInTheHashAndAutomation(t *testing.T) {
	old := publicCert
	defer func() { publicCert = old }()
	publicCert = func(string) bool { return true }
	base := TLSPart{Domains: []Domain{{Host: "a.example.com", Upstream: "10.0.0.1:80"}}}
	want := base.Hash()
	same := base
	same.Domains = []Domain{{Host: "a.example.com", Upstream: "10.0.0.1:80", Proxied: true}, {Host: "b.example.com", Block: true}}
	if same.Hash() != want {
		t.Error("a proxied mark or a block row changed the hash")
	}
	if got, _, _ := same.Automated(nil); !slices.Contains(got, "a.example.com") || slices.Contains(got, "b.example.com") {
		t.Errorf("automated %v", got)
	}
	for name, p := range map[string]TLSPart{
		"challenge": {Domains: []Domain{{Host: "a.example.com", Upstream: "10.0.0.1:80", Challenge: ChallengeDNS}}},
		"via":       {Domains: []Domain{{Host: "a.example.com", Upstream: "10.0.0.1:80", Via: ViaTunnel}}},
		"tunnel":    {Domains: base.Domains, Tunnel: true},
	} {
		if p.Hash() == want {
			t.Errorf("%s does not change the hash", name)
		}
	}
	if (TLSPart{Tunnel: true}).Empty() {
		t.Error("a part with only a tunnel is empty")
	}
}
