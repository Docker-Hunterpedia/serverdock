package proxy

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

func resetFailures(t *testing.T) {
	clear := func() {
		failures.mu.Lock()
		failures.names, failures.checks = nil, nil
		failures.mu.Unlock()
	}
	clear()
	t.Cleanup(clear)
}

// An order that failed with no answer from Let's Encrypt is explained by what its DNS check
// did; an answer of Let's Encrypt wins; an HTTP-01 name keeps what the event says.
func TestWhyAnOrderFailed(t *testing.T) {
	const name, record = "a.example.com", "_acme-challenge.a.example.com"
	check := func(code string) error { return &domains.CheckError{Code: code, Err: errors.New("x")} }
	for _, c := range []struct {
		why     string
		byDNS   bool
		present []error // the records asked for during the order
		problem string
		want    string
	}{
		{"token", true, []error{check(domains.CodeDNSToken)}, "", domains.CodeDNSToken},
		{"Cloudflare down", true, []error{check(domains.CodeDNSAPIDown)}, "", domains.CodeDNSAPIDown},
		{"hub away", true, []error{check(domains.CodeDNSHubAway)}, "", domains.CodeDNSHubAway},
		{"hold", true, []error{check(domains.CodeDNSHold)}, "", domains.CodeDNSHold},
		{"refused", true, []error{check(domains.CodeDNSRefused)}, "", domains.CodeDNSRefused},
		{"unknown error", true, []error{errors.New("boom")}, "", domains.CodeDNSAPIDown},
		{"made up code", true, []error{check("rm -rf")}, "", domains.CodeDNSAPIDown},
		{"never asked", true, nil, "", domains.CodeDNSPort53},
		{"made, not seen", true, []error{nil}, "", domains.CodeDNSNotSeen},
		{"Let's Encrypt answered", true, []error{nil}, "urn:ietf:params:acme:error:unauthorized", domains.CodeUnauthorized},
		{"HTTP-01", false, nil, "", domains.CodeOther},
	} {
		resetFailures(t)
		for _, err := range c.present {
			notePresent(record, err)
		}
		e := CertEvent{Kind: EventFailed, Identifier: name, ProblemType: c.problem, At: time.Now()}
		noteOrder(&e, c.byDNS)
		if got, at := lastFailure(name); got != c.want || at.IsZero() {
			t.Errorf("%s: %q, want %q", c.why, got, c.want)
		}
		if got := domains.ClassifyProblem(e.ProblemType, e.Detail).Code; got != c.want {
			t.Errorf("%s: the event says %q", c.why, got)
		}
		if st := CertStatus([]string{name}); st[0].FailCode != c.want {
			t.Errorf("%s: cert_status says %q", c.why, st[0].FailCode)
		}
		noteOrder(&CertEvent{Kind: EventObtained, Identifier: name}, c.byDNS)
		if got, _ := lastFailure(name); got != "" {
			t.Errorf("%s: a certificate did not clear %q", c.why, got)
		}
	}
}

// The record of one order does not explain the next; a wildcard asks for its base's record;
// the memory is bounded.
func TestOrderRecords(t *testing.T) {
	resetFailures(t)
	notePresent("_acme-challenge.example.com", nil)
	e := CertEvent{Kind: EventFailed, Identifier: "*.example.com", At: time.Now()}
	noteOrder(&e, true)
	if got, _ := lastFailure("*.example.com"); got != domains.CodeDNSNotSeen {
		t.Errorf("wildcard: %q", got)
	}
	e = CertEvent{Kind: EventFailed, Identifier: "*.example.com", At: time.Now()}
	noteOrder(&e, true)
	if got, _ := lastFailure("*.example.com"); got != domains.CodeDNSPort53 {
		t.Errorf("the next order: %q", got)
	}
	for i := range maxFailures + 20 {
		notePresent(fmt.Sprintf("_acme-challenge.n%d.example.com", i), nil)
		noteOrder(&CertEvent{Kind: EventFailed, Identifier: fmt.Sprintf("m%d.example.com", i), At: time.Now().Add(time.Duration(i))}, false)
	}
	failures.mu.Lock()
	defer failures.mu.Unlock()
	if len(failures.names) != maxFailures || len(failures.checks) != maxFailures {
		t.Errorf("%d names, %d records", len(failures.names), len(failures.checks))
	}
}

// Every server with certificates keeps why they failed: an enrolled one too, and it is told
// which names are proved by DNS-01.
func TestEventsOnEveryServer(t *testing.T) {
	part := TLSPart{Domains: []Domain{{Host: "a.example.com"}, {Host: "b.example.com", Challenge: "dns"}, {Host: "*.example.org"}}}
	for name, c := range map[string]Config{"hub": {Panel: &Panel{}, TLS: part}, "enrolled": {Edge: &Edge{}, TLS: part}} {
		d := c.denyModule()
		if d["events"] != true || fmt.Sprint(d["dns_names"]) != "[b.example.com *.example.org]" {
			t.Errorf("%s: %v", name, d)
		}
	}
}

// "x" and "*.x" are proved by one record: when their orders fail together, both are told
// what it did.
func TestOneRecordExplainsBothNames(t *testing.T) {
	resetFailures(t)
	notePresent("_acme-challenge.example.com", &domains.CheckError{Code: domains.CodeDNSToken, Err: errors.New("x")})
	for _, name := range []string{"*.example.com", "example.com"} {
		noteOrder(&CertEvent{Kind: EventFailed, Identifier: name, At: time.Now()}, true)
		if got, _ := lastFailure(name); got != domains.CodeDNSToken {
			t.Errorf("%s: %q", name, got)
		}
	}
}
