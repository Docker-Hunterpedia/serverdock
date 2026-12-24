package proxy

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"slices"
	"sort"
	"strings"
)

// CertStatus reads present and trusted per host (D6) and describes the certificate
// that answers: the upload if there is one, else the managed certificate in date
// that lasts longest.
func CertStatus(hostNames []string) []HostStatus {
	out := make([]HostStatus, 0, len(hostNames))
	for _, h := range hostNames {
		st := HostStatus{Host: h, Source: SourceNone}
		var leaf *x509.Certificate
		if c := uploadedCert(h); c != nil {
			st.Source, leaf = SourceUpload, c.Leaf
			st.Present = true
		} else if cs, covered := ownCerts(h); len(cs) == 0 {
			st.CoveredBy = covered
		} else if !isUploadName(h) {
			sort.Slice(cs, func(i, j int) bool { return cs[i].NotAfter.After(cs[j].NotAfter) })
			st.Source, leaf, st.Present = SourceManaged, cs[0], true
			st.Trusted = trusted(h)
		}
		st.FailCode, st.FailedAt = lastFailure(h)
		if leaf != nil {
			sum := sha256.Sum256(leaf.Raw)
			st.NotBefore, st.NotAfter = leaf.NotBefore.UTC(), leaf.NotAfter.UTC()
			st.Issuer = safeIssuer(leaf.Issuer.CommonName, 128)
			st.SHA256 = hex.EncodeToString(sum[:])
		}
		out = append(out, st)
	}
	return out
}

// ownCerts are the managed certificates that name h itself. A wildcard's certificate also
// serves h, but a name that waits for its own would then look healthy (plan 0041): it is named
// instead, when h has none.
func ownCerts(h string) (own []*x509.Certificate, coveredBy string) {
	for _, c := range managedCerts(h) {
		if slices.ContainsFunc(c.DNSNames, func(n string) bool { return strings.EqualFold(n, h) }) {
			own = append(own, c)
		} else if w := wildcardOf(h); w != "" && slices.Contains(c.DNSNames, w) {
			coveredBy = w
		}
	}
	if len(own) > 0 {
		coveredBy = ""
	}
	return own, coveredBy
}

// safeIssuer keeps an issuer name to letters, digits, space and a few marks, at most
// max bytes: the text is a certificate's (untrusted), and a restricted set means JSON
// escaping can never make the reply longer than the result cap (200 entries of the
// worst case fit, TestWorstCaseCertStatusAndListFitTheirCaps).
func safeIssuer(s string, max int) string {
	out := make([]byte, 0, len(s))
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == ' ', r == '.', r == ',', r == '-', r == '_', r == '(', r == ')', r == '\'', r == '/':
			if len(out) < max {
				out = append(out, byte(r))
			}
		}
	}
	return string(out)
}
