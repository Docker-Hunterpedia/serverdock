package domains

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"strings"
)

// SiteCSRTemplate is the signing request a server makes for host (plan 0046 D). The server
// makes it from this, and the panel accepts no other.
func SiteCSRTemplate(host string) *x509.CertificateRequest {
	req := &x509.CertificateRequest{DNSNames: []string{host}, SignatureAlgorithm: x509.ECDSAWithSHA256}
	if len(host) <= 64 { // the limit of a common name
		req.Subject = pkix.Name{CommonName: host}
	}
	return req
}

// CheckSiteCSR accepts a server's signing request only when it is, byte for byte, the one
// SiteCSRTemplate makes with that server's P-256 key: a parser leaves out what it does not
// know, and an authority may copy it into the certificate. The answer is written again
// here, from the checked parts alone.
func CheckSiteCSR(csr, host string) (string, error) {
	b, rest := pem.Decode([]byte(csr))
	if b == nil || b.Type != "CERTIFICATE REQUEST" || len(b.Headers) != 0 || strings.TrimSpace(string(rest)) != "" {
		return "", errors.New("it is not one signing request")
	}
	r, err := x509.ParseCertificateRequest(b.Bytes)
	if err != nil || r.SignatureAlgorithm != x509.ECDSAWithSHA256 || r.CheckSignature() != nil {
		return "", errors.New("it cannot be read or its signature is wrong")
	}
	if k, ok := r.PublicKey.(*ecdsa.PublicKey); !ok || k.Curve != elliptic.P256() {
		return "", errors.New("its key is not the expected kind")
	}
	// The expected request, made with a key that is thrown away, then with the server's
	// public key in its place.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", err
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, SiteCSRTemplate(host), key)
	if err != nil {
		return "", err
	}
	want, err := x509.ParseCertificateRequest(der)
	if err != nil {
		return "", err
	}
	if !bytes.Equal(bytes.Replace(want.RawTBSCertificateRequest, want.RawSubjectPublicKeyInfo, r.RawSubjectPublicKeyInfo, 1), r.RawTBSCertificateRequest) {
		return "", errors.New("it holds something a server does not ask for, or another name")
	}
	out, err := asn1.Marshal(struct {
		Info      asn1.RawValue
		Algorithm pkix.AlgorithmIdentifier
		Signature asn1.BitString
	}{asn1.RawValue{FullBytes: r.RawTBSCertificateRequest}, pkix.AlgorithmIdentifier{Algorithm: asn1.ObjectIdentifier{1, 2, 840, 10045, 4, 3, 2}},
		asn1.BitString{Bytes: r.Signature, BitLength: 8 * len(r.Signature)}})
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: out})), nil
}
