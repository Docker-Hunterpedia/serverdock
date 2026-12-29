package proxy

import (
	"fmt"
	"strings"
	"testing"
)

// Plan 0056 D3: a guest's configuration holds no certificate automation, whatever the
// domains table says.
func TestAGuestAsksForNoCertificate(t *testing.T) {
	part := TLSPart{PanelDomain: "panel.example.com", ACME: ACME{Email: "a@example.net"}}
	for i := range 10 {
		part.Domains = append(part.Domains, Domain{Host: fmt.Sprintf("app%d.example.com", i), Test: i%2 == 0})
	}
	part.Uploaded = []string{"app3.example.com"}
	for _, sticky := range []bool{false, true} { // sticky: names were loaded in this process before
		c := serverCfg(part)
		c.Guest, c.KeepAutomation = true, sticky
		b, err := BuildConfig(c)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"acme", "automation", "automate", "get_certificate", "app0.example.com", "panel.example.com"} {
			if strings.Contains(string(b), bad) {
				t.Errorf("sticky=%v: the config of a guest holds %q: %s", sticky, bad, b)
			}
		}
	}
	// The same part on a server that holds the ports does ask.
	b, err := BuildConfig(serverCfg(part))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"automation"`) {
		t.Fatal("the control: no automation without guest")
	}
}

// A domain that comes through a tunnel needs no port and no certificate: it stays served.
func TestAGuestKeepsItsTunnel(t *testing.T) {
	c := serverCfg(TLSPart{Tunnel: true, Domains: []Domain{{Host: "t.example.com", Via: "tunnel"}}})
	c.Guest = true
	b, err := BuildConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"tunnel"`) || strings.Contains(string(b), "acme") {
		t.Fatalf("%s", b)
	}
}

// A guest that was not given --listen opens no port 80 at all.
func TestNoHTTPOpensNoRedirectPort(t *testing.T) {
	c := serverCfg(TLSPart{})
	c.Guest, c.NoHTTP = true, true
	b, err := BuildConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"`+c.Listen+`"`) || !strings.Contains(string(b), `"`+c.Panel.Listen+`"`) {
		t.Errorf("listeners of %s", b)
	}
}
