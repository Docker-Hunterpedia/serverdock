package domains

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLeafNamesShowsEveryNameAndNoMoreThanAPageCan(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := func(tmpl x509.Certificate) []byte {
		tmpl.SerialNumber, tmpl.NotBefore, tmpl.NotAfter = big.NewInt(1), time.Unix(0, 0), time.Unix(1<<31, 0)
		der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	}
	leaf := cert(x509.Certificate{DNSNames: []string{"a.example.org", "b.example.org"}, IPAddresses: []net.IP{net.IPv4(10, 0, 0, 7)}, EmailAddresses: []string{"a@b.test"}})
	want := []string{"a.example.org", "b.example.org", "the IP address 10.0.0.7", "the e-mail address a@b.test"}
	if got := LeafNames(append(leaf, cert(x509.Certificate{DNSNames: []string{"ca.example.org"}})...)); !slices.Equal(got, want) {
		t.Error(got)
	}
	var many []string
	for i := range 300 {
		many = append(many, fmt.Sprintf("n%d.%s.org", i, strings.Repeat("x", 300)))
	}
	if got := LeafNames(cert(x509.Certificate{DNSNames: many})); len(got) != maxShownNames+1 || got[maxShownNames] != "and 200 more" || len(got[0]) != maxShownName {
		t.Error(len(got), len(got[0]))
	}
	if LeafNames(nil) != nil || LeafNames([]byte("hello")) != nil {
		t.Error("names from nothing")
	}
}
