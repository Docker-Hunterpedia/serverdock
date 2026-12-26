package domains

import (
	"strings"
	"testing"
)

// A certificate made on a server is not replaced by an upload, and the texts do not ask for one.
func TestExpiryTextsOfServerMadeCertificates(t *testing.T) {
	for _, code := range []string{"byo_expiring", "byo_expired"} {
		for site, want := range map[string]string{"own": "new signing request", "internal": "Check that the server is connected"} {
			m, ok := CopyFor(code, Args{"name": "a.example.com", "date": "2027-01-02", "n": "9", "site": site})
			if !ok || !strings.Contains(m.ToDo, want) || strings.Contains(strings.ToLower(m.ToDo), "upload") || strings.Contains(m.Happened, "<") {
				t.Errorf("%s %s: %+v", code, site, m)
			}
		}
	}
}
