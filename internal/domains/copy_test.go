package domains

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// fullArgs fills every place the table uses.
func fullArgs() Args {
	return Args{"name": "app.example.com", "addr": "203.0.113.9", "addr6": "2001:db8::9", "ipv4": "198.51.100.7", "ipv6": "2001:db8::7", "zone": "example.com",
		"cas": "ca.example", "time": "2026-12-03 14:20 UTC", "limit": "5 certificates a week", "n": "3", "detail": "a cleaned detail", "portal": "https://acme-v02.api.letsencrypt.org/sfe/v1/unpause",
		"issuer": "Test CA", "date": "2027-01-02 UTC", "sans": "other.example.com", "reason": "a reason", "check": "a check", "cause": "timeout", "available": "2026-12-03 13:00 UTC"}
}

func TestEveryCopyRowIsComplete(t *testing.T) {
	symbols := []string{"●", "…", "◇", "◌", "⏸", "▲", "✕"}
	codes := CopyCodes()
	sort.Strings(codes)
	if len(codes) < 30 {
		t.Fatalf("only %d rows", len(codes))
	}
	for _, c := range codes {
		for _, variant := range []Args{{}, {"private": "1", "trusted": "1", "urgent": "1", "streak": "1"}} {
			a := fullArgs()
			for k, v := range variant {
				a[k] = v
			}
			m, ok := CopyFor(c, a)
			if !ok || m.Code != c {
				t.Fatalf("%s: %+v %v", c, m, ok)
			}
			hasSymbol := false
			for _, s := range symbols {
				hasSymbol = hasSymbol || strings.HasPrefix(m.Heading, s)
			}
			if !hasSymbol || m.Happened == "" || m.ToDo == "" {
				t.Errorf("%s: %+v", c, m)
			}
			if all := m.Heading + m.Happened + m.ToDo; strings.Contains(all, "(unknown)") || strings.Contains(all, "<") {
				t.Errorf("%s: an unfilled place: %+v", c, m)
			}
		}
	}
	// Every code the read rules and the classifier produce has a row (status_unavailable
	// is the one state that says nothing on purpose).
	for _, c := range []string{CodeConnection, CodeUnauthorized, CodeDNS, CodeRateLimited, CodeRejected, CodeContactDefault, CodeIdentifierPause, CodeOther,
		CodeTestCert, CodeNotPublic, CodeNoRoots, CodePaused, CodePausedUntried, CodeNoResult, CodeConfigFailed, CodeBYOWaiting, CodeBYOExpiring, CodeBYOExpired, CodeKeyLost, CodePutRefused,
		"dns_ok", "dns_private", "dns_reaches", "dns_none", "dns_nxdomain", "dns_elsewhere", "dns_aaaa_elsewhere", "dns_cloudflare", "dns_unknown", "reach_unknown", "caa_blocks",
		"byo_origin_not_proxied", "served_mismatch"} {
		if _, ok := CopyFor(c, nil); !ok {
			t.Errorf("no copy for %s", c)
		}
	}
	if _, ok := CopyFor("no_such_code", nil); ok {
		t.Error("a row for an unknown code")
	}
}

func TestCopyVariants(t *testing.T) {
	m, _ := CopyFor("reach_unknown", Args{"name": "a.example.com", "addr": "10.0.0.1", "private": "1"})
	if !strings.Contains(m.Happened, "private or special address") || strings.Contains(m.Happened, "routers") {
		t.Errorf("%+v", m)
	}
	m, _ = CopyFor("reach_unknown", Args{"name": "a.example.com", "addr": "93.184.216.34"})
	if !strings.Contains(m.Happened, "Some routers don't let a server reach its own public address.") {
		t.Errorf("%+v", m)
	}
	if m, _ = CopyFor("acme_rate_limited", Args{"trusted": "1"}); !strings.HasPrefix(m.Heading, "▲") {
		t.Errorf("%+v", m)
	}
	if m, _ = CopyFor("acme_rate_limited", nil); !strings.HasPrefix(m.Heading, "⏸") {
		t.Errorf("%+v", m)
	}
	if m, _ = CopyFor("acme_paused", Args{"streak": "1", "n": "2", "time": "14:20 UTC"}); !strings.Contains(m.Happened, "paused this name 2 times in a row") {
		t.Errorf("%+v", m)
	}
	// An unfilled place never shows as markup.
	if m, _ = CopyFor("dns_ok", nil); strings.Contains(m.Happened, "<") || !strings.Contains(m.Happened, "(unknown)") {
		t.Errorf("%+v", m)
	}
}

// A value is text: placeholders inside it are not filled in a second time, and it is
// never re-read as a place.
func TestCopyValuesAreNotReinterpreted(t *testing.T) {
	m, _ := CopyFor("dns_ok", Args{"name": "<addr>", "addr": "203.0.113.9"})
	if strings.Contains(m.Happened, "203.0.113.9 points") {
		t.Errorf("%q", m.Happened)
	}
}

type problemFixture struct {
	Source          string `json:"source"`
	Type            string `json:"type"`
	Detail          string `json:"detail"`
	ExpectCode      string `json:"expect_code"`
	ExpectRetryAfer string `json:"expect_retry_after"`
}

// Recorded or published problem documents (testdata/problems, each file says where its
// shape and words come from) map to the right row of the copy table, and the text that
// would be stored is cleaned.
func TestACMEProblemMapping(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "problems", "*.json"))
	if err != nil || len(files) < 10 {
		t.Fatalf("%d fixtures, %v", len(files), err)
	}
	seen := map[string]bool{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var fx problemFixture
		if err := json.Unmarshal(b, &fx); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if fx.Source == "" {
			t.Errorf("%s: no source", f)
		}
		p := ClassifyProblem(fx.Type, fx.Detail)
		if p.Code != fx.ExpectCode {
			t.Errorf("%s: code %q, want %q", f, p.Code, fx.ExpectCode)
		}
		seen[p.Code] = true
		if fx.ExpectRetryAfer != "" {
			if want, _ := time.Parse(time.RFC3339, fx.ExpectRetryAfer); !p.RetryAfter.Equal(want) {
				t.Errorf("%s: retry after %v, want %v", f, p.RetryAfter, want)
			}
		}
		m, ok := CopyFor(p.Code, Args{"name": "app.example.com", "addr": "203.0.113.9", "detail": p.Detail, "time": "2026-12-03 14:20 UTC", "limit": "rate limit", "n": "1"})
		if !ok || m.Heading == "" || m.Happened == "" || m.ToDo == "" {
			t.Errorf("%s: no copy for %s", f, p.Code)
		}
		if strings.Contains(p.Detail, "jwt=eyJ") {
			t.Errorf("%s: a token survived in %q", f, p.Detail)
		}
	}
	for _, c := range []string{CodeConnection, CodeUnauthorized, CodeDNS, CodeRateLimited, CodeRejected, CodeContactDefault, CodeOther} {
		if !seen[c] {
			t.Errorf("no fixture produces %s", c)
		}
	}
}

// The text in the copy is what a person reads; the copy table never carries a markup
// character of its own (the UI renders it as text, so a CA's "<script>" stays text too).
func TestCopyTableHasNoMarkup(t *testing.T) {
	bad := regexp.MustCompile(`</?[a-zA-Z]`)
	for _, c := range CopyCodes() {
		m, _ := CopyFor(c, fullArgs())
		if bad.MatchString(m.Heading + m.Happened + m.ToDo) {
			t.Errorf("%s: %+v", c, m)
		}
	}
}

// A CA's HTML error page (Boulder answers some failures with one) is a value like any
// other: its angle brackets stay, nothing in it becomes "(unknown)", and it is not
// scanned for places again.
func TestCopyKeepsAngleBracketsInValues(t *testing.T) {
	page := "<html><head><title>404 Not Found</title></head><body><center><h1>404 Not Found</h1></center><hr><center>nginx</center></body></html> <name> <addr>"
	m, ok := CopyFor("acme_other", Args{"detail": page, "name": "app.example.com"})
	if !ok || m.Happened != page {
		t.Errorf("%q", m.Happened)
	}
	if strings.Contains(m.Happened, "(unknown)") {
		t.Error("a value was rewritten")
	}
	m, _ = CopyFor("acme_rejected", Args{"detail": page})
	if m.Happened != page {
		t.Errorf("%q", m.Happened)
	}
	// A place with no value is still "(unknown)", and the one next to a value is not
	// confused by it.
	m, _ = CopyFor("dns_ok", Args{"name": "<addr>"})
	if m.Happened != "<addr> points to (unknown), which is this server." {
		t.Errorf("%q", m.Happened)
	}
}

func TestStripTokensMasksTheContactAndKeepsTheDefaultMarker(t *testing.T) {
	in := "invalid contact mailto:private.person@example.org (private.person@example.org) jwt=eyJabc.def and mailto:default plus @default"
	out := StripTokens(in)
	for _, bad := range []string{"private.person", "example.org", "eyJabc"} {
		if strings.Contains(out, bad) {
			t.Errorf("%q still in %q", bad, out)
		}
	}
	if !strings.Contains(out, "mailto:default") || !strings.Contains(out, "@default") {
		t.Errorf("the default-contact marker was lost: %q", out)
	}
	if p := ClassifyProblem("urn:ietf:params:acme:error:invalidContact", StripTokens("Error creating new account :: invalid contact domain. Contact emails @default are forbidden")); p.Code != CodeContactDefault {
		t.Errorf("%s", p.Code)
	}
	// The bare word is not enough.
	if p := ClassifyProblem("urn:ietf:params:acme:error:invalidContact", "the default policy forbids contact emails at example.org"); p.Code == CodeContactDefault {
		t.Error("the word default alone was taken for the default contact")
	}
}
