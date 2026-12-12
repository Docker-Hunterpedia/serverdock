package domaincheck

import (
	"context"
	"errors"
	"testing"
)

const cfHelp = "https://developers.cloudflare.com/dns/manage-dns-records/how-to/create-dns-records/"

// Plan 0026 A: the table match is on whole labels at the end of the host.
func TestProviderForMatchesCloudflareOnly(t *testing.T) {
	for _, h := range []string{"bob.ns.cloudflare.com", "BOB.NS.CLOUDFLARE.COM.", " lia.ns.cloudflare.com "} {
		p := providerFor([]string{"ns1.other.example", h})
		if p == nil || p.Name != "Cloudflare" || p.HelpURL != cfHelp {
			t.Errorf("%q: %+v", h, p)
		}
	}
	for _, h := range []string{"ns.cloudflare.com.evil.example", "evilns.cloudflare.com", "ns.cloudflare.com", "xns.cloudflare.com.", "cloudflare.com", "", "bob.ns.cloudflare.com.evil.example."} {
		if p := providerFor([]string{h}); p != nil {
			t.Errorf("%q matched: %+v", h, p)
		}
	}
	if providerFor(nil) != nil {
		t.Error("no hosts matched")
	}
}

func TestProviderIsFoundForTheThreeCodes(t *testing.T) {
	// dns_none
	r := res(nil, nil)
	r.ns = map[string][]string{"example.com": {"bob.ns.cloudflare.com."}}
	got, err := checker(r, &dialLog{}).Check(context.Background(), Input{Name: example})
	if err != nil {
		t.Fatal(err)
	}
	if got.Code != "dns_none" || got.Provider == nil || got.Provider.Name != "Cloudflare" || got.Provider.HelpURL != cfHelp {
		t.Fatalf("%q %+v", got.Code, got.Provider)
	}
	// The walk went from the name up and stopped at the first answer.
	if len(r.nsAsked) != 2 || r.nsAsked[0] != example || r.nsAsked[1] != "example.com" {
		t.Fatalf("asked %v", r.nsAsked)
	}
	// dns_elsewhere
	wrong := newProbeServer(t, "wrong", "")
	r = res([]string{pubA}, nil)
	r.ns = map[string][]string{example: {"x.ns.cloudflare.com"}}
	got, err = checker(r, &dialLog{to: wrong.Listener.Addr().String()}).Check(context.Background(), Input{Name: example})
	if err != nil || got.Code != "dns_elsewhere" || got.Provider == nil || len(r.nsAsked) != 1 {
		t.Fatalf("%v %q %+v %v", err, got.Code, got.Provider, r.nsAsked)
	}
	// dns_aaaa_elsewhere: a good A here, an AAAA another server answers.
	r = res([]string{myIP}, []string{pub6A})
	r.ns = map[string][]string{example: {"x.ns.cloudflare.com"}}
	got, err = checker(r, &dialLog{to: wrong.Listener.Addr().String()}).Check(context.Background(), Input{Name: example})
	if err != nil || got.Code != "dns_aaaa_elsewhere" || got.Provider == nil {
		t.Fatalf("%v %q %+v", err, got.Code, got.Provider)
	}
}

func TestNoNSQueryForOtherCodes(t *testing.T) {
	for _, tc := range []struct {
		name string
		r    *fakeResolver
	}{
		{"ok", res([]string{myIP}, nil)},
		{"nxdomain", func() *fakeResolver { r := res(nil, nil); r.nx[example] = true; return r }()},
		{"unknown", func() *fakeResolver {
			r := res(nil, nil)
			r.errA, r.errAAAA = errors.New("x"), errors.New("x")
			return r
		}()},
	} {
		tc.r.ns = map[string][]string{example: {"x.ns.cloudflare.com"}}
		got, err := checker(tc.r, &dialLog{}).Check(context.Background(), Input{Name: example})
		if err != nil || got.Provider != nil || len(tc.r.nsAsked) != 0 {
			t.Errorf("%s: %q provider %+v asked %v", tc.name, got.Code, got.Provider, tc.r.nsAsked)
		}
	}
}

func TestNSWalkStopsAtFourQueries(t *testing.T) {
	r := &fakeResolver{v4: map[string][]string{}, v6: map[string][]string{}, nx: map[string]bool{}, caa: map[string][]CAA{}}
	// Only the sixth name up has name servers: the walk gives up before it.
	r.ns = map[string][]string{"example.com": {"bob.ns.cloudflare.com"}}
	got, err := checker(r, &dialLog{}).Check(context.Background(), Input{Name: "a.b.c.d.e.example.com"})
	if err != nil || got.Code != "dns_none" {
		t.Fatalf("%v %q", err, got.Code)
	}
	if len(r.nsAsked) != maxNSQueries || got.Provider != nil {
		t.Fatalf("asked %v, provider %+v", r.nsAsked, got.Provider)
	}
}

// A resolver failure leaves provider empty and the rest of the result as it was.
func TestNSFailureLeavesTheResultUnchanged(t *testing.T) {
	base, err := checker(res(nil, nil), &dialLog{}).Check(context.Background(), Input{Name: example})
	if err != nil {
		t.Fatal(err)
	}
	r := res(nil, nil)
	r.nsErr = errors.New("SERVFAIL")
	got, err := checker(r, &dialLog{}).Check(context.Background(), Input{Name: example})
	if err != nil || got.Provider != nil || got.Code != base.Code || got.Message != base.Message || len(got.Findings) != len(base.Findings) {
		t.Fatalf("%v %+v", err, got)
	}
}
