package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Plan 0041: the one lookup, on both listeners. An exact row wins whatever state it is in, a
// wildcard covers one label, and the way in is judged after the lookup.
func TestHostRoutingTable(t *testing.T) {
	const wildApp, exactApp = "10.0.0.1:80", "10.0.0.2:80"
	useSites(t,
		Domain{Host: "*.example.com", Upstream: wildApp},
		Domain{Host: "shop.example.com", Upstream: exactApp},
		Domain{Host: "hidden.example.com", Block: true},
		// A block row that carries an app, a redirect and rules serves none of them.
		Domain{Host: "full.example.com", Block: true, Upstream: exactApp, Redirect: &HostRedirect{Host: "shop.example.com"}},
		Domain{Host: "off.example.com", Static: proxyspec.Maintenance()},
		Domain{Host: "tun.example.com", Upstream: exactApp, Via: proxyspec.ViaTunnel},
		Domain{Host: "moving.example.com", Upstream: exactApp, Via: proxyspec.ViaMoving},
		Domain{Host: "*.tun.example.net", Upstream: wildApp, Via: proxyspec.ViaTunnel},
		Domain{Host: "*.off.example.net", Block: true},
		Domain{Host: "plain.example.net", Upstream: exactApp},
	)
	hosts.Load().panelDomain = "panel.example.com"
	ask := func(host string, tunnel bool) (status int, upstream string) {
		r := httptest.NewRequest("GET", "https://"+host+"/", nil)
		vars := map[string]any{}
		r = r.WithContext(context.WithValue(r.Context(), caddyhttp.VarsCtxKey, vars))
		w := httptest.NewRecorder()
		err := Handler{Mode: modeHost, Tunnel: tunnel}.ServeHTTP(w, r, caddyhttp.HandlerFunc(func(http.ResponseWriter, *http.Request) error { return nil }))
		if err != nil {
			t.Fatal(err)
		}
		up, _ := vars[upstreamVar].(string)
		return w.Code, up
	}
	type want struct {
		status int
		up     string
	}
	app, other, gone, down := want{200, wildApp}, want{200, exactApp}, want{421, ""}, want{503, ""}
	for _, c := range []struct {
		host           string
		direct, tunnel want
	}{
		{"any.example.com", app, gone},
		{"Any.Example.Com:8443", app, gone},
		{"shop.example.com", other, gone},
		{"hidden.example.com", down, down},
		{"full.example.com", down, down},
		{"off.example.com", down, gone},
		{"tun.example.com", gone, other},
		{"moving.example.com", other, other},
		{"x.tun.example.net", gone, app},
		{"x.off.example.net", down, down},
		{"plain.example.net", other, gone},
		{"example.com", gone, gone},     // never the name under the star
		{"a.b.example.com", gone, gone}, // one label only
		{"a.shop.example.com", gone, gone},
		{"*.example.com", gone, gone},     // not a Host value
		{"panel.example.com", gone, gone}, // the panel's name is never the wildcard's
		{".example.com", gone, gone},
		{"example.org", gone, gone},
	} {
		for tunnel, w := range map[bool]want{false: c.direct, true: c.tunnel} {
			if status, up := ask(c.host, tunnel); status != w.status || up != w.up {
				t.Errorf("%s (tunnel %v): %d %q, want %d %q", c.host, tunnel, status, up, w.status, w.up)
			}
		}
	}
}

// seenBy records what each app received.
type seenBy struct {
	mu   sync.Mutex
	list []string // "<app> <host> <cookie>"
}

func (s *seenBy) app(t *testing.T, name string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.list = append(s.list, name+" "+r.Host+" "+r.Header.Get("Cookie"))
		s.mu.Unlock()
		_, _ = w.Write([]byte(name))
	}))
	t.Cleanup(srv.Close)
	return hostPort(srv)
}

func (s *seenBy) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.list
	s.list = nil
	return out
}

// Real requests with cookies through the embedded Caddy: a name that is wanted and not served
// never reaches the wildcard's app, when it is sent as a block row, when its load failed, and
// when the apply was cancelled or refused.
func TestWildcardNeverGetsANameThatIsWanted(t *testing.T) {
	s := newSite(t, TLSPart{}, nil)
	seen := &seenBy{}
	wild, shop := seen.app(t, "wild"), seen.app(t, "shop")
	part := func(extra ...Domain) TLSPart {
		return TLSPart{ACME: ACME{Issuer: IssuerInternal}, Domains: append([]Domain{
			{Host: "*.example.com", Upstream: wild}, {Host: "shop.example.com", Upstream: shop}}, extra...)}
	}
	s.apply(t, Desired{TLS: part(Domain{Host: "blocked.example.com", Block: true})})
	cookie := map[string]string{"Cookie": "session=secret"}
	// get asks for host over :443 and says what answered and which app saw the request.
	get := func(host string, status int, app string) {
		t.Helper()
		resp, body := s.tlsDo(t, host, host, "/", cookie)
		got := seen.take()
		var want []string
		if app != "" {
			want = []string{app + " " + host + " session=secret"}
		}
		if resp.StatusCode != status || !slices.Equal(got, want) {
			t.Errorf("%s: %d %q, apps saw %v; want %d, %v", host, resp.StatusCode, body, got, status, want)
		}
	}
	get("foo.example.com", 200, "wild")
	get("shop.example.com", 200, "shop")
	get("blocked.example.com", 503, "")
	// One label only, never the name itself: the certificate does not cover them, so the
	// Host is asked over a handshake for a name it does.
	for _, host := range []string{"a.b.example.com", "example.com"} {
		if resp, _ := s.tlsDo(t, "foo.example.com", host, "/", cookie); resp.StatusCode != 421 || len(seen.take()) != 0 {
			t.Errorf("%s: %d", host, resp.StatusCode)
		}
	}
	// The panel's host goes to the control plane, though a wildcard could cover its form.
	if _, body := s.tlsDo(t, "foo.example.com", "panel.lan.example", "/", cookie); body != "control plane" || len(seen.take()) != 0 {
		t.Errorf("panel: %q", body)
	}
	// :80 never proxies.
	for _, host := range []string{"blocked.example.com", "foo.example.com", "a.b.example.com"} {
		if resp, _ := s.plainDo(t, "GET", host, "/"); resp.StatusCode == 200 || len(seen.take()) != 0 {
			t.Errorf("%s on :80: %d", host, resp.StatusCode)
		}
	}

	// A load that fails: the new name is wanted and not served.
	bad := part(Domain{Host: "new.example.com", Upstream: shop})
	bad.ACME = ACME{Issuer: IssuerInternal, CARootFile: "/nonexistent/root.pem"}
	if res := s.apply(t, Desired{TLS: bad}); res.ConfigError == "" {
		t.Fatal("the load did not fail")
	}
	get("new.example.com", 503, "")
	get("foo.example.com", 200, "wild")
	get("shop.example.com", 200, "shop")

	// A cancelled apply, and a list the applier refuses: the tables stay, and the wanted name
	// gets a block row.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	late := part(Domain{Host: "late.example.com", Upstream: shop})
	late.ACME = ACME{Issuer: IssuerInternal, CARootFile: "/nonexistent/other.pem"}
	if _, err := s.ap.ApplyDesired(ctx, Desired{TLS: late}, false); err == nil {
		t.Fatal("the cancelled apply succeeded")
	}
	get("late.example.com", 503, "")
	if _, err := s.ap.ApplyDesired(context.Background(), Desired{TLS: part(Domain{Host: "odd.example.com", Upstream: "nonsense"})}, false); err == nil {
		t.Fatal("the bad list was taken")
	}
	get("odd.example.com", 503, "")
	get("foo.example.com", 200, "wild")

	// The exact name is removed: its visitors go to the wildcard's app (plan 0041).
	gone := part()
	gone.Domains = gone.Domains[:1]
	s.apply(t, Desired{TLS: gone})
	get("shop.example.com", 200, "wild")
}

// A wanted panel domain that is not the committed one must not fall to a wildcard over it.
func TestWantedPanelDomainIsNotTheWildcards(t *testing.T) {
	f := &fakeLoad{}
	ap := started(t, f, TLSPart{})
	ap.committed.Domains = []Domain{{Host: "*.example.com"}}
	d := Desired{TLS: TLSPart{Domains: []Domain{{Host: "*.example.com", Upstream: "10.0.0.2:80"}}, PanelDomain: "panel.example.com"}}
	ap.swapHosts(d)
	tb := hosts.Load()
	if e, ok := tb.lookup("panel.example.com"); !ok || !e.block {
		t.Errorf("%+v %v", e, ok)
	}
	if e, ok := tb.lookup("x.example.com"); !ok || e.upstream != "10.0.0.2:80" {
		t.Errorf("%+v %v", e, ok)
	}
}

// A --panel-host name is never a wildcard's, on any listener (the tunnel socket's handler has
// no panel route before it).
func TestAWildcardNeverAnswersAPanelHost(t *testing.T) {
	f := &fakeLoad{}
	ap := fakeApplier(f)
	ap.base.Panel = &Panel{Hosts: []string{"admin.example.com"}}
	ap.committed.Domains = []Domain{{Host: "*.example.com"}}
	old := hosts.Load()
	t.Cleanup(func() { hosts.Store(old) })
	ap.swapHosts(Desired{TLS: TLSPart{Domains: []Domain{{Host: "*.example.com", Upstream: "10.0.0.2:80"}}}})
	for host, want := range map[string]int{"admin.example.com": 421, "Admin.Example.Com:8443": 421, "app.example.com": 200} {
		r := httptest.NewRequest("GET", "https://"+host+"/", nil)
		r = r.WithContext(context.WithValue(r.Context(), caddyhttp.VarsCtxKey, map[string]any{}))
		r.Header.Set("Cookie", "session=secret")
		w := httptest.NewRecorder()
		reached := false
		err := serveHost(w, r, caddyhttp.HandlerFunc(func(http.ResponseWriter, *http.Request) error { reached = true; return nil }), false)
		if err != nil || w.Code != want || reached != (want == 200) {
			t.Errorf("%s: %d, reached %v, %v", host, w.Code, reached, err)
		}
	}
}
