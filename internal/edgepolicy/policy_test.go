package edgepolicy

import "testing"

// Step 40-S: the stub fails closed.
func TestStubRefusesAndStaysClosed(t *testing.T) {
	if (&Policy{Version: 1}).Validate() == nil {
		t.Error("a policy was accepted before the checks exist")
	}
	var none *Policy
	if none.Restricts() || !(&Policy{}).Restricts() {
		t.Error("Restricts")
	}
}
