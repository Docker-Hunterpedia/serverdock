//go:build m4aspike

package m4a

import (
	"path/filepath"
	"testing"
	"time"
)

// V5 (second half): which bad TLS/domain inputs make caddy.Load itself fail
// (the D3 one-level fallback) and which are asynchronous.
//
// Not included on purpose: names that are not public DNS names (an IP literal,
// a space, a wildcard, an empty name). In a first run those made Caddy select its
// internal issuer and the pki app tried to install a root with sudo (it failed
// without a terminal); see Revision 4. D16 keeps such names out of the config.
func TestV5BadInputsAtLoad(t *testing.T) {
	s := startStack(t, pebbleOpts{})
	stopCaddy(t)
	storage := filepath.Join(s.dir, "caddy")
	cases := []struct {
		name string
		o    cfgOpts
	}{
		{"dead ACME directory (port closed)", cfgOpts{Names: []string{"a.example.com"}, Issuer: func(iss m) { iss["ca"] = "https://127.0.0.1:1/dir" }}},
		{"missing CA root file", cfgOpts{Names: []string{"a.example.com"}, Issuer: func(iss m) { iss["trusted_roots_pem_files"] = []string{"/nonexistent/root.pem"} }}},
		{"email without @", cfgOpts{Names: []string{"a.example.com"}, Issuer: func(iss m) { iss["email"] = "not-an-email" }}},
		{"email with a newline", cfgOpts{Names: []string{"a.example.com"}, Issuer: func(iss m) { iss["email"] = "a@b.example\nbcc: x@y" }}},
		{"uppercase name", cfgOpts{Names: []string{"UPPER.example.com"}}},
		{"directory is HTTP not HTTPS", cfgOpts{Names: []string{"a.example.com"}, Issuer: func(iss m) { iss["ca"] = "http://127.0.0.1:1/dir" }}},
	}
	for _, c := range cases {
		c.o.Storage = storage
		d, err := s.load(c.o)
		t.Logf("V5b %-40s -> Load err=%v (%v)", c.name, err, d.Round(time.Millisecond))
	}
}
