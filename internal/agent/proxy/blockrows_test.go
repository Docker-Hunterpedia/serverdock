package proxy

import (
	"context"
	"slices"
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

// A wanted name whose load failed is not served. Beside a running wildcard it gets a block row,
// so its requests do not reach the wildcard's app; without one it stays misdirected.
func TestFailedLoadBlocksWantedNamesBesideAWildcard(t *testing.T) {
	for _, wildcard := range []bool{false, true} {
		ctx := context.Background()
		f := &fakeLoad{}
		ap := started(t, f, TLSPart{})
		if _, err := ap.ApplyDesired(ctx, domainDesired("10.0.0.2:80", "a.example.com"), false); err != nil {
			t.Fatal(err)
		}
		// No state can name a wildcard yet (the validation refuses a star), so put one
		// into the committed part by hand.
		if wildcard {
			ap.committed.Domains = append(ap.committed.Domains, Domain{Host: "*.example.com"})
		}
		// The name is in the committed part as a block row, and is now to be served.
		ap.committed.Domains = append(ap.committed.Domains, Domain{Host: "b.example.com", Block: true})
		f.failTLS = func(c Config) bool { // only the new state does not load
			return slices.ContainsFunc(c.TLS.Domains, func(d Domain) bool { return d.Host == "b.example.com" && !d.Block })
		}
		res, err := ap.ApplyDesired(ctx, domainDesired("10.0.0.2:80", "a.example.com", "b.example.com"), false)
		if err != nil || res.ConfigError == "" {
			t.Fatalf("the load did not fail: %v %+v", err, res)
		}
		want := "unknown"
		if wildcard {
			want = BodyNotRunning
		}
		if got := hostAnswer("b.example.com"); got != want {
			t.Errorf("wildcard=%v: %q, want %q", wildcard, got, want)
		}
		if got := hostAnswer("a.example.com"); got != "up 10.0.0.2:80" {
			t.Errorf("wildcard=%v: a answers %q", wildcard, got)
		}
	}
}
