package guardops

import "testing"

// Step 40-S: there is no guard, so nothing is served and guard/1 is not listed.
func TestNoGuardYet(t *testing.T) {
	if g := New(t.TempDir(), nil, nil); g != nil {
		t.Errorf("%T", g)
	}
	if h := (&server{}).Handlers(); len(h) != 0 {
		t.Errorf("%d handlers", len(h))
	}
}
