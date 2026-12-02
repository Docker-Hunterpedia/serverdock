//go:build m4aspike

package m4a

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/mholt/acmez/v3/acme"
)

// V8 (second half): Emit is synchronous in certmagic's goroutine (a slow handler
// delays the certificate becoming available), the error in cert_failed can be
// classified with errors.As, and a Load cancels the context of events from the
// old config.
func TestV8EmitIsSynchronousAndErrorsClassify(t *testing.T) {
	s := startStack(t, pebbleOpts{})
	stopCaddy(t)
	resetEvents()
	good, bad := "slow.example.com", "badp.example.com"
	s.unreachable(bad)
	var obtainedAt time.Time
	evMu.Lock()
	evHook = func(ctx context.Context, e caddy.Event) {
		if e.Name() == "cert_obtained" {
			obtainedAt = time.Now()
			time.Sleep(1500 * time.Millisecond) // a slow callback
		}
		if e.Name() == "cert_failed" {
			if err, ok := e.Data["error"].(error); ok {
				var p acme.Problem
				t.Logf("V8 cert_failed: errors.As(acme.Problem)=%v type=%q status=%d", errors.As(err, &p), p.Type, p.Status)
			}
		}
	}
	evMu.Unlock()
	if _, err := s.load(cfgOpts{Names: []string{good, bad}, Storage: filepath.Join(s.dir, "caddy"), Events: true}); err != nil {
		t.Fatal(err)
	}
	var servedAt time.Time
	waitFor(t, 20*time.Second, "cert", func() bool {
		if hasManagedCert(good) {
			servedAt = time.Now()
			return true
		}
		return false
	})
	evMu.Lock()
	oa := obtainedAt
	evMu.Unlock()
	t.Logf("V8 slow handler (1.5 s sleep): event at %s, certificate first served %v after the event (synchronous Emit blocks certmagic's goroutine before it caches the certificate)", oa.Format("15:04:05.000"), servedAt.Sub(oa).Round(10*time.Millisecond))
	time.Sleep(2 * time.Second)

	// events during/after a Load: remove the failing name while its retry is pending, check ctx
	if _, err := s.load(cfgOpts{Names: []string{good}, Storage: filepath.Join(s.dir, "caddy"), Events: true}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	for _, e := range events() {
		t.Logf("V8 recorded %s identifier=%v ctxErr=%v", e.Name, e.Data["identifier"], e.Ctx)
	}
}
