package proxy

import (
	"context"
	"testing"
)

// Plan 0041: a block row is a table value, so it takes effect without a load, goes again with
// the next state, and the proxied mark reaches the host table the same way.
func TestBlockRowsAndProxiedMarksNeedNoLoad(t *testing.T) {
	ctx := context.Background()
	f := &fakeLoad{}
	ap := started(t, f, TLSPart{})
	d := domainDesired("10.0.0.2:80", "a.example.com")
	if _, err := ap.ApplyDesired(ctx, d, false); err != nil {
		t.Fatal(err)
	}
	n := f.count()
	d = domainDesired("10.0.0.2:80", "a.example.com")
	d.TLS.Domains[0].Proxied = true
	d.TLS.Domains = append(d.TLS.Domains, Domain{Host: "other.example.com", Block: true})
	if res, err := ap.ApplyDesired(ctx, d, false); err != nil || res.Loads != 0 || f.count() != n {
		t.Fatalf("%v %+v %d", err, res, f.count()-n)
	}
	if !hosts.Load().apps["a.example.com"].proxied || hostAnswer("other.example.com") != BodyNotRunning {
		t.Errorf("table: %+v, %q", hosts.Load().apps["a.example.com"], hostAnswer("other.example.com"))
	}
	if res, err := ap.ApplyDesired(ctx, domainDesired("10.0.0.2:80", "a.example.com"), false); err != nil || res.Loads != 0 {
		t.Fatalf("%v %+v", err, res)
	}
	if hosts.Load().apps["a.example.com"].proxied || hostAnswer("other.example.com") != "unknown" {
		t.Errorf("after: %q", hostAnswer("other.example.com"))
	}
}
