package proxy

import (
	"testing"
	"time"

	"github.com/caddyserver/certmagic"
)

// W = 70 min (D10a) rests on certmagic's ACME limiter of 10 events per 10 s: the lag at the
// 200-name cap is about 190 s (step 11 measured 42 s at 50 names). A Caddy or certmagic
// upgrade that changes either number must re-run TestLagAtFiftyFailingNames and revisit W.
func TestCertmagicACMERateLimiterIsStillTenPerTenSeconds(t *testing.T) {
	if certmagic.RateLimitEvents != 10 || certmagic.RateLimitEventsWindow != 10*time.Second {
		t.Fatalf("certmagic's limiter is now %d events per %s: re-measure the lag that decides W (plan 0006 D10a, step 14 upgrade checklist)",
			certmagic.RateLimitEvents, certmagic.RateLimitEventsWindow)
	}
}
