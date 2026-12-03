//go:build m4aspike

package m4a

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// V2 + V5 + V8 + V13 in one run: a managed name with automatic_https disabled
// on every server; a failing name next to it; events; file modes.
func TestV2V5V8V13(t *testing.T) {
	s := startStack(t, pebbleOpts{})
	stopCaddy(t)
	resetEvents()
	good, bad := "good.example.com", "bad.example.com"
	s.servfail(bad)
	storage := filepath.Join(s.dir, "caddy")

	d, err := s.load(cfgOpts{Names: []string{good, bad}, Storage: storage, Events: true})
	t.Logf("V5: Load with one good and one failing (SERVFAIL) name returned err=%v after %v", err, d)
	if err != nil {
		t.Fatalf("V5 FAILED: load error %v", err)
	}
	if d > 3*time.Second {
		t.Fatalf("V5: Load took %v (not asynchronous?)", d)
	}
	waitFor(t, 20*time.Second, "managed cert for good name (V2)", func() bool { return hasManagedCert(good) })
	t.Logf("V2 held: %s got a certificate with every server's automatic_https disabled", good)
	waitFor(t, 20*time.Second, "cert_failed event", func() bool {
		for _, e := range events() {
			if e.Name == "cert_failed" {
				return true
			}
		}
		return false
	})
	for _, e := range events() {
		keys := []string{}
		for k := range e.Data {
			keys = append(keys, k)
		}
		t.Logf("V8 event %s keys=%v identifier=%v renewal=%v issuer=%v issuers=%v errType=%T ctxErr=%v", e.Name, keys,
			e.Data["identifier"], e.Data["renewal"], e.Data["issuer"], e.Data["issuers"], e.Data["error"], e.Ctx)
		if e.Name == "cert_failed" {
			t.Logf("V8 cert_failed error text: %.300v", e.Data["error"])
		}
	}
	if hasManagedCert(bad) {
		t.Fatal("bad name has a cert?")
	}
	c, err := handshake(bad)
	cn := ""
	if c != nil {
		cn = c.Subject.CommonName
	}
	t.Logf("handshake for failing name: err=%v subjectCN=%q", err, cn)

	filepath.Walk(storage, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(storage, p)
		t.Logf("V13 %s %v", fi.Mode(), rel)
		return nil
	})
	t.Logf("pebble validations: HTTP=%d TLS-ALPN=%d", s.log.count("w/ HTTP"), s.log.count("w/ TLS"))
	t.Logf("pebble log tail:\n%s", tail(s.log.String(), 40))
}

func tail(s string, n int) string {
	l := strings.Split(s, "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n")
}
