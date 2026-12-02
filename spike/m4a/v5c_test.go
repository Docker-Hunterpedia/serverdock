//go:build m4aspike

package m4a

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Extra finding: Caddy expands placeholders in the ACME issuer's email and
// directory (caddytls/acmeissuer.go L136-L160 use ReplaceOrErr with the global
// replacer, which knows {env.NAME} and {file.PATH}). A harmless variable shows
// whether the expansion reaches the CA: the CA's "contact is invalid" error echoes it.
func TestEmailPlaceholderIsExpanded(t *testing.T) {
	t.Setenv("SPIKE_PROBE", "probe-value")
	s := startStack(t, pebbleOpts{})
	stopCaddy(t)
	resetEvents()
	subscribeInProvision.Store(true)
	defer subscribeInProvision.Store(false)
	if _, err := s.load(cfgOpts{Names: []string{"a.example.com"}, Storage: filepath.Join(s.dir, "caddy"), Deny: true,
		Issuer: func(iss m) { iss["email"] = "{env.SPIKE_PROBE}" }}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, "cert_failed", func() bool { return len(events()) > 0 })
	txt := fmt.Sprint(events()[0].Data["error"])
	i := strings.Index(txt, "contact")
	t.Logf("CA's error text: %.120q", txt[i:])
	t.Logf("placeholder expanded in what the CA received: %v", strings.Contains(txt, "probe-value"))
}
