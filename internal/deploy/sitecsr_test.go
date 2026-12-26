package deploy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

type rawCSRInfo struct {
	Version    int
	Subject    asn1.RawValue
	PublicKey  asn1.RawValue
	Attributes []asn1.RawValue `asn1:"tag:0"`
}

// forgeCSR takes the request a server would make, changes what it asks for and signs it
// again with the same key.
func forgeCSR(t *testing.T, host string, edit func(tpl *x509.CertificateRequest), attrs func([]asn1.RawValue) []asn1.RawValue) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := domains.SiteCSRTemplate(host)
	if edit != nil {
		edit(tpl)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, tpl, key)
	if err != nil {
		t.Fatal(err)
	}
	if attrs != nil {
		r, err := x509.ParseCertificateRequest(der)
		if err != nil {
			t.Fatal(err)
		}
		var info rawCSRInfo
		if _, err := asn1.Unmarshal(r.RawTBSCertificateRequest, &info); err != nil {
			t.Fatal(err)
		}
		info.Attributes = attrs(info.Attributes)
		tbs, err := asn1.Marshal(info)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(tbs)
		sig, err := ecdsa.SignASN1(rand.Reader, key, sum[:])
		if err != nil {
			t.Fatal(err)
		}
		if der, err = asn1.Marshal(struct {
			Info      asn1.RawValue
			Algorithm pkix.AlgorithmIdentifier
			Signature asn1.BitString
		}{asn1.RawValue{FullBytes: tbs}, pkix.AlgorithmIdentifier{Algorithm: asn1.ObjectIdentifier{1, 2, 840, 10045, 4, 3, 2}}, asn1.BitString{Bytes: sig, BitLength: 8 * len(sig)}}); err != nil {
			t.Fatal(err)
		}
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))
}

func derOf(t *testing.T) func([]byte, error) asn1.RawValue {
	return func(b []byte, err error) asn1.RawValue {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return asn1.RawValue{FullBytes: b}
	}
}

// Go's parser leaves out what it does not know. A signing request that holds anything a
// server would not put there is refused, or an authority might copy it into the
// certificate.
func TestSiteRequestHidesNothing(t *testing.T) {
	const host = "app.example.org"
	der := derOf(t)
	// The names list with a Windows logon name beside the DNS name.
	upn := der(asn1.Marshal(struct {
		ID    asn1.ObjectIdentifier
		Value string `asn1:"tag:0,explicit,utf8"`
	}{asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 311, 20, 2, 3}, "administrator@corp.example"}))
	otherName := asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 0, IsCompound: true}
	var seq asn1.RawValue
	if _, err := asn1.Unmarshal(upn.FullBytes, &seq); err != nil {
		t.Fatal(err)
	}
	otherName.Bytes = seq.Bytes
	dnsName := asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 2, Bytes: []byte(host)}
	sanOID := asn1.ObjectIdentifier{2, 5, 29, 17}
	sans := func(names ...asn1.RawValue) pkix.Extension {
		return pkix.Extension{Id: sanOID, Value: der(asn1.Marshal(names)).FullBytes}
	}
	extensions := []pkix.Extension{sans(otherName, dnsName)}
	// An attribute is {type, SET of values}.
	attr := func(oid asn1.ObjectIdentifier, values ...asn1.RawValue) asn1.RawValue {
		return der(asn1.Marshal(struct {
			ID     asn1.ObjectIdentifier
			Values []asn1.RawValue `asn1:"set"`
		}{oid, values}))
	}
	hidden := der(asn1.Marshal(extensions))
	cases := map[string]string{
		"a request for another name":     forgeCSR(t, "other.example.org", nil, nil),
		"a logon name in the names list": forgeCSR(t, host, func(tpl *x509.CertificateRequest) { tpl.ExtraExtensions = extensions }, nil),
		"a second names list under Microsoft's attribute": forgeCSR(t, host, nil, func(a []asn1.RawValue) []asn1.RawValue {
			return append(a, attr(asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 311, 2, 1, 14}, hidden))
		}),
		"a second value in the extension request": forgeCSR(t, host, nil, func(a []asn1.RawValue) []asn1.RawValue {
			var first struct {
				ID     asn1.ObjectIdentifier
				Values []asn1.RawValue `asn1:"set"`
			}
			if _, err := asn1.Unmarshal(a[0].FullBytes, &first); err != nil {
				t.Fatal(err)
			}
			return []asn1.RawValue{attr(first.ID, first.Values[0], hidden)}
		}),
	}
	for name, csr := range cases {
		if _, err := checkSiteRequest(csr, host); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, ok := range []string{host, "*." + host} {
		if _, err := checkSiteRequest(forgeCSR(t, ok, nil, nil), ok); err != nil {
			t.Errorf("%s: a server's own request was refused: %v", ok, err)
		}
	}
}
