package domains

import "testing"

// The wording Pebble gave for the E4 contact (recorded in the step 11 run).
func TestContactDefaultRecognisedInPebblesWording(t *testing.T) {
	for _, d := range []string{`contact email "default" is invalid`, `Error creating new account :: invalid contact: mailto:default`} {
		if got := ClassifyProblem("urn:ietf:params:acme:error:invalidContact", d); got.Code != CodeContactDefault {
			t.Errorf("%q: %s", d, got.Code)
		}
	}
	if got := ClassifyProblem("urn:ietf:params:acme:error:invalidContact", `contact email "x@y.test" is invalid`); got.Code == CodeContactDefault {
		t.Error("another bad contact was called the default one")
	}
}
