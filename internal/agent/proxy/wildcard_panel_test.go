package proxy

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

// An app's uploaded wildcard never takes over the panel: not a --panel-host name, not the
// panel's domain while it has no certificate of its own, also not when the upload expired.
func TestUploadedWildcardLeavesThePanelAlone(t *testing.T) {
	for name, valid := range map[string]time.Duration{"in date": time.Hour, "expired": -time.Hour} {
		t.Run(name, func(t *testing.T) {
			resetUploads(t)
			dir := lateTempDir(t)
			leaf, err := pki.EnsurePanelLeaf(pki.PanelOptions{Dir: filepath.Join(dir, "pki"), Hosts: []string{"panel.example.com"}})
			if err != nil {
				t.Fatal(err)
			}
			s := newSite(t, TLSPart{}, func(c *Config) { c.Panel.CertFile, c.Panel.Hosts = leaf.CertFile, []string{"panel.example.com"} })
			up := newUpload(t, valid, "*.example.com")
			mustPut(t, "*.example.com", up)
			part := s.domains(true, "*.example.com")
			part.Uploaded = []string{"*.example.com"}
			part.PanelDomain = "admin.example.com"
			part.PanelPaused = true // no certificate of its own
			s.apply(t, Desired{TLS: part})
			waitUntil(t, 20*time.Second, "the upload", func() bool {
				_, n := certFor(s, "app.example.com")
				return n == up.serial
			})
			for _, sni := range []string{"panel.example.com", "admin.example.com"} {
				if got, n := certFor(s, sni); n == up.serial {
					t.Errorf("%s is served the app's upload (%s)", sni, got)
				}
			}
		})
	}
}
