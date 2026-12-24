package portca

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newCA(t testing.TB) (*CA, string) {
	t.Helper()
	data := t.TempDir()
	c, err := Open(data)
	if err != nil {
		t.Fatal(err)
	}
	return c, data
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func TestCAIsMadeOnceAndOnlyForServers(t *testing.T) {
	c, data := newCA(t)
	path := filepath.Join(data, Dir, file)
	if mode(t, path) != 0o600 || mode(t, filepath.Join(data, Dir)) != 0o700 {
		t.Error("modes:", mode(t, path), mode(t, filepath.Join(data, Dir)))
	}
	left, _ := os.ReadDir(filepath.Join(data, Dir))
	if len(left) != 1 {
		t.Error("left over:", left)
	}
	b, rest := pem.Decode(c.CertPEM())
	if b == nil || b.Type != "CERTIFICATE" || len(rest) != 0 || bytes.Contains(c.CertPEM(), []byte("PRIVATE")) {
		t.Fatalf("CertPEM: %s", c.CertPEM())
	}
	x := c.cert
	if !x.IsCA || !x.MaxPathLenZero || x.MaxPathLen != 0 || x.KeyUsage != x509.KeyUsageCertSign ||
		len(x.ExtKeyUsage) != 1 || x.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
		t.Errorf("not a CA for server certificates only: %+v", x)
	}
	again, err := Open(data)
	if err != nil || !bytes.Equal(again.CertPEM(), c.CertPEM()) {
		t.Fatal("another CA the second time:", err)
	}
	// A file others may read is closed to them.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(data); err != nil || mode(t, path) != 0o600 {
		t.Error("mode after open:", mode(t, path), err)
	}
}

func TestCAKeyIsNotPrinted(t *testing.T) {
	c, _ := newCA(t)
	var log bytes.Buffer
	slog.New(slog.NewTextHandler(&log, nil)).Info("x", "ca", c)
	j, _ := json.Marshal(c)
	out := fmt.Sprintf("%v %+v %#v %s %d", c, c, c, c, c) + log.String() + string(j)
	if strings.Contains(out, c.key.D.String()) || strings.Contains(out, "PrivateKey") || strings.Contains(out, "key:") {
		t.Error(out)
	}
}

// A CA that cannot be understood is never replaced: its clients would be cut off.
func TestDamagedCAIsAnErrorWithoutItsContent(t *testing.T) {
	_, data := newCA(t)
	path := filepath.Join(data, Dir, file)
	good, _ := os.ReadFile(path)
	_, odata := newCA(t)
	oraw, _ := os.ReadFile(filepath.Join(odata, Dir, file))
	_, okey := pem.Decode(oraw)
	cert, _ := pem.Decode(good)
	for what, raw := range map[string][]byte{
		"empty":         nil,
		"no key":        pem.EncodeToMemory(cert),
		"another's key": append(pem.EncodeToMemory(cert), okey...),
		"cut":           good[:len(good)-200],
		"a broken key":  append(pem.EncodeToMemory(cert), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: []byte("secret-looking")})...),
	} {
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Open(data)
		if err == nil || strings.Contains(err.Error(), "secret-looking") || strings.Contains(err.Error(), "PRIVATE") {
			t.Errorf("%s: %v", what, err)
		}
		if now, _ := os.ReadFile(path); !bytes.Equal(now, raw) {
			t.Errorf("%s: the file was replaced", what)
		}
	}
	// A link is not followed.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(t.TempDir(), "x")
	if err := os.WriteFile(elsewhere, good, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, path); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(data); err == nil {
		t.Error("a link was followed")
	}
	if _, err := open(data, func() time.Time { return time.Now().Add(30 * 365 * 24 * time.Hour) }); err == nil {
		t.Error("an expired CA")
	}
}

func TestServerCertificateNamesAndRenewal(t *testing.T) {
	c, _ := newCA(t)
	now := time.Now()
	c.now = func() time.Time { return now }
	for _, bad := range [][]string{nil, {""}, {"UPPER.example"}, {"a b"}, {"*.example.com"}, {"x.example,y"}, make([]string, 11)} {
		if _, err := c.TLS(bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	l, err := c.leaf([]string{"db.example.com", "203.0.113.7", "2001:db8::7"})
	if err != nil {
		t.Fatal(err)
	}
	get := func() *x509.Certificate {
		t.Helper()
		cert, err := l.get(&tls.ClientHelloInfo{})
		if err != nil {
			t.Fatal(err)
		}
		x, err := x509.ParseCertificate(cert.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(c.CertPEM())
	verify := func(x *x509.Certificate, name string, usage x509.ExtKeyUsage) error {
		_, err := x.Verify(x509.VerifyOptions{DNSName: name, Roots: roots, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{usage}})
		return err
	}
	first := get()
	for _, name := range []string{"db.example.com", "203.0.113.7", "2001:db8::7"} {
		if err := verify(first, name, x509.ExtKeyUsageServerAuth); err != nil {
			t.Error(name, err)
		}
	}
	if verify(first, "other.example.com", x509.ExtKeyUsageServerAuth) == nil || verify(first, "db.example.com", x509.ExtKeyUsageClientAuth) == nil {
		t.Error("a certificate for more than its names and purpose")
	}
	if !net.ParseIP("203.0.113.7").Equal(first.IPAddresses[0]) {
		t.Error(first.IPAddresses)
	}
	now = now.Add(leafLife - renewLeft - time.Minute)
	if get().SerialNumber.Cmp(first.SerialNumber) != 0 {
		t.Error("renewed early")
	}
	now = now.Add(2 * time.Minute)
	second := get()
	if second.SerialNumber.Cmp(first.SerialNumber) == 0 || verify(second, "db.example.com", x509.ExtKeyUsageServerAuth) != nil {
		t.Error("not renewed in the handshake")
	}
	now = now.Add(-365 * 24 * time.Hour) // the clock went back
	if get().SerialNumber.Cmp(second.SerialNumber) == 0 {
		t.Error("a certificate that has not begun is served")
	}
}
