package proxy

import (
	"testing"
	"time"

	"go.uber.org/goleak"
)

// After Stop, nothing of ours is left running: no goroutine of the event adapter, the
// manager, the handlers or the applier. Caddy's own few leftovers after caddy.Stop
// (spike V10: "4 more than baseline", harness and library goroutines) are named here
// so a new one fails the test.
func TestStopLeavesNoGoroutinesOfOurs(t *testing.T) {
	resetSink(t)
	resetUploads(t)
	u := newUpload(t, time.Hour, "up.example.com")
	mustPut(t, "up.example.com", u)
	// Warm up once so one-time library goroutines (http transport, DNS) are in the baseline.
	warm := newSite(t, TLSPart{}, nil)
	warm.tlsDo(t, "localhost", "127.0.0.1", "/", nil)
	_ = warm.ap.Stop()
	time.Sleep(200 * time.Millisecond)
	base := goleak.IgnoreCurrent()

	s := newSite(t, TLSPart{}, nil)
	tl := TLSPart{Domains: []Domain{{Host: "up.example.com", Upstream: hostPort(s.app)}, {Host: "auto.example.com", Upstream: hostPort(s.app)}},
		Uploaded: []string{"up.example.com"}, ACME: ACME{Issuer: IssuerInternal}}
	s.apply(t, Desired{TLS: tl})
	waitUntil(t, 20*time.Second, "an internal certificate", func() bool { return len(matchingCerts("auto.example.com")) > 0 })
	s.tlsDo(t, "up.example.com", "up.example.com", "/", nil)
	s.plainDo(t, "GET", "up.example.com", "/")
	SetEventWriter(nil)
	if err := s.ap.Stop(); err != nil {
		t.Fatal(err)
	}
	// certmagic's lock-file refresher (upstream code, plan 0006 footprint exception) ends
	// at its next 5 s tick once the lock is released; the test's own httptest servers
	// are closed by their cleanups, after this check.
	var err error
	for i := 0; i < 40; i++ {
		if err = goleak.Find(base, goleak.IgnoreAnyFunction("net/http/httptest.(*Server).goServe.func1"),
			goleak.IgnoreAnyFunction("net/http.(*Server).Serve")); err == nil {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Errorf("goroutines left after Stop: %v", err)
}
