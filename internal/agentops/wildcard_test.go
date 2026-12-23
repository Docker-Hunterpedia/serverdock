package agentops

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0041, with real requests: a name of a refused list, or of one whose configuration did not
// load, never gets the wildcard's answer, also after a restart from the saved file. The wildcard
// answers the maintenance page, so "not running" is a name that was kept from it.
func TestRefusedNamesNeverGetTheWildcardsAnswer(t *testing.T) {
	addr := func() string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().String()
	}
	dir, err := os.MkdirTemp("", "sdw") // certmagic may still write while the test ends
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		buf := make([]byte, 1<<20)
		for range 100 { // certmagic's lock refresher ends at its next tick after an order
			if !strings.Contains(string(buf[:runtime.Stack(buf, true)]), "keepLockfileFresh") {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		_ = os.RemoveAll(dir)
	})
	tlsAddr := addr()
	httpAddr := addr()
	for httpAddr == tlsAddr {
		httpAddr = addr()
	}
	store := NewProxyStateStore(dir)
	start := func() (*proxy.Applier, agent.Handler) {
		ap := proxy.NewApplier(proxy.Config{DataDir: dir, Listen: httpAddr, Edge: &proxy.Edge{HTTPSListen: tlsAddr}})
		if err := ap.Start(); err != nil {
			t.Fatal(err)
		}
		ops, err := Handlers(Deps{Docker: dockerapi.New("/nonexistent"), Instance: testInstance, CheckCreate: policy.CheckCreateAgent,
			Proxy: ap, ProxyStore: store, AppSubnet: func(context.Context) (string, error) { return testSubnet, nil },
			Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		return ap, ops[agent.OpProxyApply]
	}
	ap, apply := start()
	t.Cleanup(func() { _ = ap.Stop() })
	call := func(acme ACMESpec, extra ...DomainSpec) (ApplyResult, error) {
		t.Helper()
		acme.Issuer = proxy.IssuerInternal
		raw, _ := json.Marshal(ApplyArgs{ACME: &acme, Domains: append([]DomainSpec{{Host: "*.example.com", Page: PageMaintenance}}, extra...)})
		res, err := apply(context.Background(), raw, nil)
		if err != nil {
			return ApplyResult{}, err
		}
		return res.(ApplyResult), nil
	}
	// get is what a visitor with a cookie is answered.
	get := func(host string) string {
		t.Helper()
		tr := &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", tlsAddr)
			},
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true, ServerName: host},
		}
		defer tr.CloseIdleConnections()
		req, _ := http.NewRequest("GET", "https://"+host+"/", nil)
		req.Header.Set("Cookie", "session=secret")
		var last error
		for range 50 {
			resp, err := (&http.Client{Transport: tr}).Do(req)
			if err == nil {
				b, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				return string(b)
			}
			last = err
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("%s: %v", host, last)
		return ""
	}
	if res, err := call(ACMESpec{}); err != nil || res.ConfigError != "" {
		t.Fatalf("%v %+v", err, res)
	}
	wild := get("shop.example.com")
	if wild != proxy.Maintenance().Body {
		t.Fatalf("the wildcard: %q", wild)
	}
	// One bad upstream refuses the list before the applier is called.
	if _, err := call(ACMESpec{}, DomainSpec{Host: "shop.example.com", Upstream: "10.9.9.9:80"}); err == nil {
		t.Fatalf("%v", err)
	}
	if got := get("shop.example.com"); got != proxy.NotRunning().Body {
		t.Errorf("after the refusal: %q", got)
	}
	// A configuration that does not load: the next list still wants the first name.
	if res, err := call(ACMESpec{CARootFile: "/nonexistent/ca.pem"}, DomainSpec{Host: "shop.example.com", Page: PageNotRunning},
		DomainSpec{Host: "cart.example.com", Page: PageNotRunning}); err != nil || res.ConfigError == "" {
		t.Fatalf("%v %+v", err, res)
	}
	check := func(when string) {
		t.Helper()
		for _, host := range []string{"shop.example.com", "cart.example.com"} {
			if got := get(host); got != proxy.NotRunning().Body {
				t.Errorf("%s, %s: %q", when, host, got)
			}
		}
		if got := get("other.example.com"); got != wild {
			t.Errorf("%s, the wildcard: %q", when, got)
		}
	}
	check("running")
	// The agent restarts and the hub is away.
	if err := ap.Stop(); err != nil {
		t.Fatal(err)
	}
	ap, apply = start()
	if !RestoreProxyState(context.Background(), store, apply, slog.New(slog.NewTextHandler(t.Output(), nil))) {
		t.Fatal("the saved state was not applied")
	}
	check("restarted")
}
