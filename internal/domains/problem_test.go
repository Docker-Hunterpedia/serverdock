package domains

import (
	"strings"
	"testing"
)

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

// Plan 0041: each way a DNS check fails has its own sentence and something to do.
func TestEveryCheckCodeHasItsText(t *testing.T) {
	for _, code := range []string{CodeDNSToken, CodeDNSAPIDown, CodeDNSHubAway, CodeDNSHold, CodeDNSRefused, CodeDNSPort53, CodeDNSNotSeen, CodeDNSCNAME, CodeDNSLimit} {
		m, ok := CopyFor(code, Args{"name": "a.example.com"})
		if !ok || m.Heading == "" || m.Happened == "" || m.ToDo == "" || strings.Contains(m.Happened+m.ToDo, "<") {
			t.Errorf("%s: %+v", code, m)
		}
		if p := ClassifyProblem(CheckProblemType(code), "from a server"); p.Code != code || p.Detail != "" || !KnownFailCode(code) {
			t.Errorf("%s: %+v", code, p)
		}
	}
	if m, _ := CopyFor(CodeDNSPort53, nil); m.ToDo != "Check outgoing ports 53 and 443." {
		t.Errorf("%+v", m)
	}
	if p := ClassifyProblem(CheckProblemType("acme_dns"), ""); p.Code != CodeOther || KnownFailCode("anything") {
		t.Errorf("%+v", p)
	}
}
