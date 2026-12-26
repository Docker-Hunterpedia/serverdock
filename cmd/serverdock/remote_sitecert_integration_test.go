//go:build integration

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ownAuthority is the admin's certificate authority: it signs a server's request.
type ownAuthority struct {
	key  *ecdsa.PrivateKey
	cert *x509.Certificate
}

func newOwnAuthority(t *testing.T) ownAuthority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Company CA"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(2000 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return ownAuthority{key, cert}
}

// sign answers a signing request with the chain to install.
func (c ownAuthority) sign(t *testing.T, csr string) string {
	t.Helper()
	b, _ := pem.Decode([]byte(csr))
	if b == nil {
		t.Fatal("the signing request is not PEM")
	}
	req, err := x509.ParseCertificateRequest(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: req.DNSNames, NotBefore: time.Now().Add(-time.Minute),
		NotAfter: time.Now().Add(1000 * time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, c.cert, req.PublicKey, c.key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})) + string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.cert.Raw}))
}

// waitOwn waits until the edge serves want for host with a certificate that chains to the authority alone.
func (r *remoteRig) waitOwn(c ownAuthority, host, want string, limit time.Duration) {
	r.t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(c.cert)
	cl := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{ServerName: host, RootCAs: roots},
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", r.edgeHTTPS)
		}}}
	r.waitFor(host+" served with the own certificate", limit, func() bool {
		resp, err := cl.Get("https://" + host + "/cgi-bin/id")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return err == nil && resp.StatusCode == 200 && strings.TrimSpace(string(b)) == want
	})
}

// siteKeys are the private keys below an agent's data directory, as one base64 line of each.
func siteKeys(t *testing.T, data string) []string {
	t.Helper()
	var keys []string
	err := filepath.WalkDir(filepath.Join(data, "site-certs"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for block, rest := pem.Decode(b); block != nil; block, rest = pem.Decode(rest) {
			if strings.Contains(block.Type, "PRIVATE KEY") {
				keys = append(keys, strings.Split(string(pem.EncodeToMemory(block)), "\n")[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

// TestIntegrationRemoteOwnCertificate (plan 0046 46-D): an app deployed on an enrolled server takes a certificate
// of the admin's own authority, and the server's edge proxy serves it: after the install, after a redeploy, and
// after an agent restart with the hub away. The key stays on the server.
func TestIntegrationRemoteOwnCertificate(t *testing.T) {
	r := newRemoteRig(t, rigOpts{})
	const server, ref, host = "oc1", "oc/web", "web.oc.example.com"
	a := r.addAgent(server, true)
	r.waitSynced(server, 60*time.Second)
	_, c1 := r.deployWithDomain(ref, server, host, nil)
	ca := newOwnAuthority(t)

	csr, _ := r.admin.must("certificates.site_request", map[string]any{"name": host})["csr"].(string)
	keys := siteKeys(t, a.data)
	if len(keys) == 0 {
		t.Fatal("the server made no key")
	}
	for _, k := range keys {
		r.addSecret("the server's private key", k)
	}
	r.admin.must("certificates.site_install", map[string]any{"name": host, "chain_pem": ca.sign(t, csr)})
	r.waitOwn(ca, host, appOf(c1), 60*time.Second)

	r.admin.must("services.redeploy", map[string]any{"service": ref})
	d2 := r.waitSucceeded(ref, 2, 180*time.Second)
	c2 := r.containerOfDeploy(a.instance, d2.ID)
	if c2 == "" || c2 == c1 {
		t.Fatalf("deploy 2's container %q (deploy 1's %q)", c2, c1)
	}
	r.waitOwn(ca, host, appOf(c2), 60*time.Second)

	// The internal CA (46-G): a private name of the same app, signed by the panel for a key of the server.
	const private = "wiki.oc.internal"
	root, _ := r.admin.must("internal_ca.create", map[string]any{"name": "home", "zones": []string{"oc.internal"}})["root_pem"].(string)
	b, _ := pem.Decode([]byte(root))
	if b == nil {
		t.Fatal("no root to install")
	}
	rootCert, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	internal := ownAuthority{cert: rootCert}
	r.admin.must("domains.add", map[string]any{"service": ref, "name": private})
	r.admin.must("domains.use_internal_ca", map[string]any{"name": private})
	for _, k := range siteKeys(t, a.data) {
		r.addSecret("a private key of the server", k)
		keys = append(keys, k)
	}
	r.waitOwn(internal, private, appOf(c2), 60*time.Second)

	r.stopHub()
	r.killAgent(a)
	r.startAgent(a)
	r.waitOwn(ca, host, appOf(c2), 60*time.Second)
	r.waitOwn(internal, private, appOf(c2), 60*time.Second)

	// The hub's files hold no copy of the key.
	err = filepath.WalkDir(r.hubData, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, k := range keys {
			if strings.Contains(string(b), k) {
				t.Errorf("the server's private key is in the hub's file %s", filepath.Base(path))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
