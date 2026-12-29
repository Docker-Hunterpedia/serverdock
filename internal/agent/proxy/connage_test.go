package proxy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/connproof"
)

func selfSigned(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}, DNSNames: []string{"localhost"},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	k, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	b := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: k})...)
	p := filepath.Join(t.TempDir(), "panel.pem")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// Keep needs a connection accepted after the new rules (plan 0050 D5): the accept time is
// ServerDock's own, and a connection that is too old is closed, over HTTP/1.1 and HTTP/2.
func TestPanelConnectionAge(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == keepPath {
			w.Header().Set(connproof.HeaderReconnect, "1")
		}
		_, _ = io.WriteString(w, r.Header.Get(connproof.HeaderAccepted))
	}))
	defer up.Close()
	panel := freeAddr(t)
	if err := Load(Config{DataDir: t.TempDir(), Listen: freeAddr(t), Upstream: hostPort(up), Panel: &Panel{Listen: panel, CertFile: selfSigned(t)}}); err != nil {
		t.Fatal(err)
	}
	defer Stop()

	for _, proto := range []string{"HTTP/1.1", "HTTP/2.0"} {
		t.Run(proto, func(t *testing.T) {
			tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: proto == "HTTP/2.0"}
			defer tr.CloseIdleConnections()
			get := func(path string) (at int64, reused bool) {
				t.Helper()
				req, err := http.NewRequest(http.MethodPost, "https://"+panel+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set(connproof.HeaderAccepted, "1") // forged
				req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { reused = i.Reused }}))
				res, err := tr.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				b, _ := io.ReadAll(res.Body)
				if res.Proto != proto || res.Header.Get(connproof.HeaderReconnect) != "" {
					t.Fatalf("%s %v", res.Proto, res.Header)
				}
				at, err = strconv.ParseInt(string(b), 10, 64)
				if err != nil || at <= 1 {
					t.Fatalf("accept time %q", b)
				}
				return at, reused
			}
			before := connproof.Now()
			first, _ := get("/a")
			if first < before {
				t.Fatalf("accepted %d before the client dialled at %d", first, before)
			}
			if again, reused := get("/b"); again != first || !reused {
				t.Fatalf("one connection, two times: %d %d (reused %v)", first, again, reused)
			}
			get(keepPath)
			time.Sleep(200 * time.Millisecond)
			if next, reused := get("/c"); reused || next <= first {
				t.Fatalf("the old connection stayed: %d then %d (reused %v)", first, next, reused)
			}
		})
	}
}
