package agentops

import (
	"slices"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// Losing a certificate, through the handler the hub calls: the name reaches the proxy as a
// block row, and the answer names it.
func TestProxyApplyReportsAndBlocksALostCertificate(t *testing.T) {
	f := &fakeDesired{}
	rg := newRigMode(t, agent.ModeEnrolled, func(d *Deps) {
		d.Remote, d.Proxy, d.SiteCerts = true, f, fakeSiteCerts{has: "mine.example.com"}
	})
	res, err := rg.cl.ProxyApplyArgs(ctx5(t), ApplyArgs{
		Uploaded: []string{"mine.example.com", "lost.example.com"},
		Domains:  []DomainSpec{{Host: "mine.example.com", Page: PageNotRunning}, {Host: "lost.example.com", Page: PageNotRunning}},
	})
	if err != nil || !res.Applied || !slices.Equal(res.NoCert, []string{"lost.example.com"}) {
		t.Fatalf("%+v %v", res, err)
	}
	if len(f.want) != 1 {
		t.Fatalf("%d applies", len(f.want))
	}
	got := f.want[0].TLS
	if !slices.Equal(got.Uploaded, []string{"mine.example.com"}) || len(got.Domains) != 2 ||
		got.Domains[0].Block || !got.Domains[1].Block || got.Domains[1].Upstream != "" || got.Domains[1].Static != nil {
		t.Fatalf("%+v", got)
	}
}
