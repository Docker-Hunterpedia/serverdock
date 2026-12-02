package domains

import (
	"testing"
	"time"
)

// An expired or soon-expiring intermediate is a warning, never a refusal (plan 0006
// Revision 6 review S1, step 7).
func TestIntermediateExpiryIsAWarningNotARefusal(t *testing.T) {
	mk := func(left time.Duration) *Validated {
		root := makeCert(t, certOpt{cn: "Test Root", isCA: true, keyKind: "ec384", org: "Test Org"})
		// An intermediate that began before now and ends at now+left; the leaf outlives it.
		inter := makeCert(t, certOpt{cn: "Test Intermediate", isCA: true, keyKind: "ec256#inter", parent: &root, org: "Test Org",
			notBefore: testNowRef.Add(-48 * time.Hour), notAfter: testNowRef.Add(left)})
		leaf := makeCert(t, certOpt{cn: "www.example.com", dns: []string{"www.example.com"}, parent: &inter, keyKind: "ec256#leaf"})
		return mustAccept(t, validParams(t, hier{root: root, inter: inter, leaf: leaf}, "www.example.com"))
	}
	has := func(v *Validated, code string) bool {
		for _, w := range v.Warnings {
			if w.Code == code {
				return true
			}
		}
		return false
	}
	if v := mk(-time.Hour); !has(v, WarnIntermediateExpired) {
		t.Errorf("no warning for an expired intermediate: %+v", v.Warnings)
	}
	if v := mk(5 * 24 * time.Hour); !has(v, WarnIntermediateExpiring) || has(v, WarnIntermediateExpired) {
		t.Errorf("%+v", v.Warnings)
	}
	if v := mk(100 * 24 * time.Hour); has(v, WarnIntermediateExpiring) || has(v, WarnIntermediateExpired) {
		t.Errorf("a healthy intermediate warned: %+v", v.Warnings)
	}
}
