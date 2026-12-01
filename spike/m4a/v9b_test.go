//go:build m4aspike

package m4a

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
)

// Extra finding: with no ACME email configured, two names starting at once on a
// fresh ACME storage can make certmagic register the account with the contact
// "mailto:default" (the name of the storage folder for e-mail-less accounts),
// which the CA rejects; certmagic then remembers "default" process-wide
// (discoveredEmail). This test counts how often that happens and whether a later
// fresh-storage start in the same process is poisoned.
func TestNoEmailTwoNamesFreshStorage(t *testing.T)        { noEmailLoop(t, false, 20, false) }
func TestNoEmailTwoFailingNamesFreshStorage(t *testing.T) { noEmailLoop(t, true, 12, false) }

// TestEventsViaConfigControl is the control for the race: the same loop with the
// handler subscribed through apps.events.subscriptions, as plan D7 first wrote it.
// Under -race it is expected to FAIL intermittently with a data race in
// caddyevents (App.Subscribe in Start against App.Emit/ShouldEmit).
func TestEventsViaConfigControl(t *testing.T) { noEmailLoop(t, true, 12, true) }

func noEmailLoop(t *testing.T, failing bool, n int, viaConfig bool) {
	s := startStack(t, pebbleOpts{})
	stopCaddy(t)
	subscribeInProvision.Store(!viaConfig) // events without apps.events (see the race test below)
	defer subscribeInProvision.Store(false)
	bad := 0
	for i := 0; i < n; i++ {
		resetEvents()
		a, b := fmt.Sprintf("a%d.example.com", i), fmt.Sprintf("b%d.example.com", i)
		if failing {
			s.unreachable(a)
			s.unreachable(b)
		}
		if _, err := s.load(cfgOpts{Names: []string{a, b}, Storage: filepath.Join(s.dir, fmt.Sprintf("c%d", i)), Deny: true, Events: viaConfig}); err != nil {
			t.Fatal(err)
		}
		issued := false
		for end := time.Now().Add(4 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			if !failing && hasManagedCert(a) && hasManagedCert(b) {
				issued = true
				break
			}
		}
		if failing {
			time.Sleep(4 * time.Second)
		}
		invalid := 0
		for _, e := range events() {
			if e.Name == "cert_failed" && strings.Contains(fmt.Sprint(e.Data["error"]), "invalidContact") {
				invalid++
			}
		}
		if invalid > 0 || (!failing && !issued) {
			bad++
		}
		t.Logf("run %2d: both issued=%v invalidContact failures=%d (events=%d)", i, issued, invalid, len(events()))
		caddy.Stop()
		time.Sleep(300 * time.Millisecond)
	}
	t.Logf("runs with an invalidContact failure or a missing certificate: %d of %d", bad, n)
}

// The same loop, but the handler is subscribed in the deny module's Provision.
// Run with -race: no report is expected, and the events still arrive.
func TestEventsSubscribedInProvisionHaveNoRace(t *testing.T) {
	s := startStack(t, pebbleOpts{})
	stopCaddy(t)
	subscribeInProvision.Store(true)
	defer subscribeInProvision.Store(false)
	total := 0
	for i := 0; i < 25; i++ {
		resetEvents()
		a, b := fmt.Sprintf("p%d.example.com", i), fmt.Sprintf("q%d.example.com", i)
		s.unreachable(a)
		if _, err := s.load(cfgOpts{Names: []string{a, b}, Storage: filepath.Join(s.dir, fmt.Sprintf("c%d", i)), Deny: true}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2500 * time.Millisecond)
		total += len(events())
		caddy.Stop()
		time.Sleep(300 * time.Millisecond)
	}
	t.Logf("25 loads, events delivered without apps.events: %d (expected 2 per load: one cert_failed, one cert_obtained)", total)
}
