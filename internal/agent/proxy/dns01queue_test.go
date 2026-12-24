package proxy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

func resetDNSQueue(t *testing.T) {
	clear := func() {
		dnsQueue.mu.Lock()
		dnsQueue.asked, dnsQueue.added, dnsQueue.parked, dnsQueue.seen = nil, nil, 0, time.Time{}
		dnsQueue.mu.Unlock()
	}
	clear()
	t.Cleanup(clear)
}

func checkCode(err error) string {
	var ce *domains.CheckError
	if errors.As(err, &ce) {
		return ce.Code
	}
	return ""
}

func askRecord(ctx context.Context, name string) chan error {
	res := make(chan error, 1)
	go func() { res <- HubDNS().PresentTXT(ctx, name, strings.Repeat("v", 43)) }()
	return res
}

// A record waits until the hub answers it; one whose offer was lost is offered again, and an
// answer for one that was never offered is ignored.
func TestDNSQueueOffersUntilAnswered(t *testing.T) {
	resetDNSQueue(t)
	ctx := context.Background()
	ap := &Applier{}
	if req, err := ap.DNS01Next(ctx, time.Millisecond, nil); err != nil || req != (proxyspec.DNS01Request{}) {
		t.Fatal(req, err)
	}
	res := askRecord(ctx, "_acme-challenge.a.example.com")
	first, err := ap.DNS01Next(ctx, 5*time.Second, nil)
	// Not 1, 2, 3: a restarted agent must not be matched by an answer for the one before.
	if err != nil || first.Op != proxyspec.DNS01Present || first.ID < 1e12 {
		t.Fatal(first, err)
	}
	// The hub restarts, or the reply is lost: the next question gets it again.
	again, _ := ap.DNS01Next(ctx, time.Second, nil)
	if again != first {
		t.Fatalf("offered again %+v, first %+v", again, first)
	}
	if req, _ := ap.DNS01Next(ctx, time.Millisecond, &proxyspec.DNS01Done{ID: first.ID + 99, OK: true}); req != first {
		t.Fatal("an answer for another record took this one", req)
	}
	if req, _ := ap.DNS01Next(ctx, time.Millisecond, &proxyspec.DNS01Done{ID: first.ID, OK: true}); req != (proxyspec.DNS01Request{}) {
		t.Fatal(req)
	}
	if err := <-res; err != nil {
		t.Fatal(err)
	}
	// A refusal comes back as its code; an unknown word is not taken over.
	for code, want := range map[string]string{domains.CodeDNSToken: domains.CodeDNSToken, "rm -rf": domains.CodeDNSAPIDown} {
		res := askRecord(ctx, "_acme-challenge.a.example.com")
		req, _ := ap.DNS01Next(ctx, 5*time.Second, nil)
		ap.DNS01Next(ctx, time.Millisecond, &proxyspec.DNS01Done{ID: req.ID, Code: code})
		if got := checkCode(<-res); got != want {
			t.Errorf("%q: %q", code, got)
		}
	}
}

// Without a hub a record fails after a time, a parked question keeps it waiting, an order
// that gives up withdraws it, and the queue is bounded.
func TestDNSQueueWithoutAHub(t *testing.T) {
	resetDNSQueue(t)
	old := dnsHubAway
	dnsHubAway = 100 * time.Millisecond
	t.Cleanup(func() { dnsHubAway = old })
	ctx := context.Background()
	if got := checkCode(<-askRecord(ctx, "_acme-challenge.a.example.com")); got != domains.CodeDNSHubAway {
		t.Errorf("no hub: %q", got)
	}
	ap := &Applier{}
	res := askRecord(ctx, "_acme-challenge.b.example.com")
	req, _ := ap.DNS01Next(ctx, 5*time.Second, nil)
	dnsQueue.mu.Lock()
	dnsQueue.parked++ // the hub is waiting on another question
	dnsQueue.mu.Unlock()
	select {
	case err := <-res:
		t.Fatal("given up while the hub waits", err)
	case <-time.After(300 * time.Millisecond):
	}
	ap.DNS01Next(ctx, time.Millisecond, &proxyspec.DNS01Done{ID: req.ID, OK: true})
	if err := <-res; err != nil {
		t.Fatal(err)
	}
	dnsHubAway = time.Hour
	cctx, cancel := context.WithCancel(ctx)
	res = askRecord(cctx, "_acme-challenge.c.example.com")
	ap.DNS01Next(ctx, 5*time.Second, nil)
	cancel()
	if got := checkCode(<-res); got != domains.CodeDNSAPIDown {
		t.Errorf("gave up: %q", got)
	}
	if req, _ := ap.DNS01Next(ctx, time.Millisecond, nil); req != (proxyspec.DNS01Request{}) {
		t.Error("not withdrawn", req)
	}
	cctx, cancel = context.WithCancel(ctx)
	var asked []chan error
	defer func() { // they read dnsHubAway, which the clean-up sets back
		cancel()
		for _, res := range asked {
			<-res
		}
	}()
	for range maxDNSAsked {
		asked = append(asked, askRecord(cctx, "_acme-challenge.d.example.com"))
	}
	waitUntil(t, 5*time.Second, "a full queue", func() bool {
		dnsQueue.mu.Lock()
		defer dnsQueue.mu.Unlock()
		return len(dnsQueue.asked) == maxDNSAsked
	})
	if got := checkCode(HubDNS().PresentTXT(ctx, "_acme-challenge.e.example.com", "x")); got != domains.CodeDNSAPIDown {
		t.Errorf("full: %q", got)
	}
}

// An enrolled server gets a wildcard by DNS-01 with its records made by whoever asks its
// queue, as the hub does; it holds no token.
func TestPebbleIssuesAWildcardThroughTheAgentQueue(t *testing.T) {
	needPebble(t)
	resetDNSQueue(t)
	resetUploads(t)
	p := startPebble(t, pebbleOpts{})
	d := &txtServer{p: p, left: map[string]int{}}
	SetDNS01(HubDNS())
	dns01Resolvers = []string{zoneDNS(t, p.DNS)}
	t.Cleanup(func() { SetDNS01(nil); dns01Resolvers = nil })
	ap := NewApplier(Config{DataDir: lateTempDir(t), Listen: freeAddr(t), Edge: &Edge{HTTPSListen: freeAddr(t)}})
	if err := ap.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ap.Stop() })

	ctx, cancel := context.WithCancel(context.Background())
	hubDone := make(chan struct{})
	go func() {
		defer close(hubDone)
		var done *proxyspec.DNS01Done
		for {
			req, err := ap.DNS01Next(ctx, time.Minute, done)
			if err != nil {
				return
			}
			done = nil
			switch req.Op {
			case proxyspec.DNS01Present:
				done = &proxyspec.DNS01Done{ID: req.ID, OK: d.PresentTXT(ctx, req.Name, req.Value) == nil}
			case proxyspec.DNS01Cleanup:
				done = &proxyspec.DNS01Done{ID: req.ID, OK: d.CleanUpTXT(ctx, req.Name, req.Value) == nil}
			}
		}
	}()
	defer func() { cancel(); <-hubDone }()

	part := TLSPart{ACME: ACME{Directory: p.dirURL, CARootFile: p.root}, Domains: []Domain{{Host: "*.example.com", Challenge: "dns"}}}
	if _, err := ap.ApplyDesired(ctx, Desired{TLS: part}, false); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 90*time.Second, "the wildcard certificate", func() bool { return CertStatus([]string{"*.example.com"})[0].Present })
	waitUntil(t, 20*time.Second, "the record to be removed", func() bool { d.mu.Lock(); defer d.mu.Unlock(); return len(d.left) == 0 })
}
