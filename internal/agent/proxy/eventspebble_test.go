package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
)

// The D7 subscription under the production shape: the deny permission and the
// manager policy, short-validity Pebble certificates renewed by certmagic's
// maintenance goroutine (renew_interval under 1 s, a test-only edit of the generated
// JSON), and reloads without Stop, while events are delivered. Run it with -race:
// a config subscription (E1) would race here. It needs Pebble (pebble_test.go) and
// skips without it; plan 0006 step 11 runs it in CI against the pinned image.
//
// Modelled on the step 1 spike's TestEventsSubscribedInProvisionHaveNoRace.
func TestEventSubscribedOnceDeliveredOnce(t *testing.T) {
	resetSink(t)
	resetUploads(t)
	needPebble(t)
	httpPort, tlsPort := freePort(t), freePort(t)
	p := startPebble(t, pebbleOpts{validity: 20, httpPort: httpPort, tlsPort: tlsPort})
	s := newSite(t, TLSPart{}, func(c *Config) {
		c.Listen, c.Panel.Listen = ":"+strconv.Itoa(httpPort), ":"+strconv.Itoa(tlsPort)
	})
	var mu sync.Mutex
	type key struct {
		kind, id string
		renewal  bool
	}
	got := map[key]int{}
	obtained := 0
	SetEventWriter(func(_ context.Context, e CertEvent) error {
		mu.Lock()
		defer mu.Unlock()
		got[key{e.Kind, e.Identifier, e.Renewal}]++
		if e.Kind == EventObtained {
			obtained++
		}
		return nil
	})
	up := newUpload(t, time.Hour, "up.example.com")
	mustPut(t, "up.example.com", up)

	subs0 := subscriptions.Load()
	loads := 0
	load := func(names ...string) {
		t.Helper()
		tl := TLSPart{Uploaded: []string{"up.example.com"}, ACME: ACME{Directory: p.dirURL, CARootFile: p.root}}
		tl.Domains = append(tl.Domains, Domain{Host: "up.example.com", Upstream: hostPort(s.app)})
		for _, n := range names {
			tl.Domains = append(tl.Domains, Domain{Host: n, Upstream: hostPort(s.app)})
		}
		c := s.cfg
		c.TLS = tl
		b, err := BuildConfig(c)
		if err != nil {
			t.Fatal(err)
		}
		// Test only: certmagic's maintenance loop checks every 500 ms, so the 20 s
		// certificates are renewed inside the test (V16).
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		m["apps"].(map[string]any)["tls"].(map[string]any)["automation"].(map[string]any)["renew_interval"] = "500ms"
		b, _ = json.Marshal(m)
		if err := caddy.Load(b, true); err != nil { // reloads, never Stop
			t.Fatal(err)
		}
		loads++
	}
	load("a.example.com", "b.example.com")
	end := time.Now().Add(32 * time.Second)
	for i := 3; time.Now().Before(end); i++ {
		time.Sleep(2500 * time.Millisecond)
		// Reload with a changing name set while renewals run.
		load("a.example.com", "b.example.com", "n"+strconv.Itoa(i%3)+".example.com")
		if got := serialServed(s, "up.example.com"); got != up.serial {
			t.Fatalf("the upload was not served during the reloads: %d", got)
		}
	}
	time.Sleep(3 * time.Second) // let the last attempts finish
	mu.Lock()
	defer mu.Unlock()
	issued := p.issued()
	renewals := 0
	for k, n := range got {
		if k.kind == EventObtained && k.renewal {
			renewals += n
		}
	}
	t.Logf("%d loads, %d subscriptions, %d certificates issued by Pebble, %d cert_obtained delivered (%d renewals), %d cert_failed, %d dropped",
		loads, subscriptions.Load()-subs0, issued, obtained, renewals, sumKind(got, EventFailed), DroppedEvents())
	if int(subscriptions.Load()-subs0) != loads {
		t.Errorf("%d subscriptions for %d loads: not exactly once per load", subscriptions.Load()-subs0, loads)
	}
	// Exactly once: never more deliveries than issuances (a double subscription would
	// deliver each twice), and the maintenance goroutine's renewals did arrive.
	if obtained > issued || obtained < issued-3 {
		t.Errorf("%d cert_obtained for %d issued certificates", obtained, issued)
	}
	if renewals == 0 {
		t.Error("no renewal was delivered: the test did not exercise the maintenance goroutine")
	}
	_ = fmt.Sprint
}

func sumKind[K interface {
	~struct {
		kind, id string
		renewal  bool
	}
}](m map[K]int, kind string) int {
	n := 0
	for k, v := range m {
		if s := struct {
			kind, id string
			renewal  bool
		}(k); s.kind == kind {
			n += v
		}
	}
	return n
}
