package domains

import (
	"os"
	"strings"
	"testing"
	"time"
)

var stNow = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

func facts(f Facts) Facts { f.Now, f.AgentKnown = stNow, true; return f }

func TestOldErrorHiddenByANewerCertificate(t *testing.T) {
	cert := facts(Facts{Present: true, Trusted: true, NotBefore: stNow.Add(-time.Hour), NotAfter: stNow.Add(10 * 24 * time.Hour), ErrCode: CodeConnection, ErrAt: stNow.Add(-48 * time.Hour)})
	cert.NotAfter = stNow.Add(5 * 24 * time.Hour) // less than a sixth of 90 days left, so an unhidden error would show
	cert.NotBefore = stNow.Add(-85 * 24 * time.Hour)
	// The error is older than the certificate being served: hidden.
	cert.ErrAt = stNow.Add(-86 * 24 * time.Hour)
	if s := Derive(cert); s.Kind != StateSecure {
		t.Errorf("%+v", s)
	}
	// A newer error with little lifetime left shows.
	cert.ErrAt = stNow.Add(-time.Hour)
	if s := Derive(cert); s.Kind != StateNeedsAction || s.Code != CodeConnection {
		t.Errorf("%+v", s)
	}
}

func TestSettingUpBecomesNoResultAfter15MinutesFromAcmeStartedAt(t *testing.T) {
	f := facts(Facts{StartedAt: stNow.Add(-14*time.Minute - 59*time.Second)})
	if s := Derive(f); s.Kind != StateSettingUp {
		t.Errorf("%+v", s)
	}
	f.StartedAt = stNow.Add(-15 * time.Minute)
	if s := Derive(f); s.Kind != StateNeedsAction || s.Code != CodeNoResult {
		t.Errorf("%+v", s)
	}
	// The clock restarts at acme_started_at (a resume), not at creation.
	f.StartedAt = stNow.Add(-time.Minute)
	if s := Derive(f); s.Kind != StateSettingUp {
		t.Errorf("%+v", s)
	}
}

func TestNotPubliclyTrustedState(t *testing.T) {
	f := facts(Facts{Present: true, Trusted: false, NotBefore: stNow.Add(-time.Hour), NotAfter: stNow.Add(time.Hour * 24)})
	if s := Derive(f); s.Kind != StateNotPublic || s.Code != CodeNotPublic {
		t.Errorf("%+v", s)
	}
	f.Test = true
	if s := Derive(f); s.Kind != StateTest || s.Code != CodeTestCert {
		t.Errorf("a test domain: %+v", s)
	}
}

func TestNoRootsWarning(t *testing.T) {
	f := facts(Facts{Present: true, Trusted: false, NoRoots: true})
	if s := Derive(f); s.Kind != StateUnknown || s.Code != CodeNoRoots {
		t.Errorf("%+v", s)
	}
}

func TestPausedShownOnlyOutOfTheAppliedConfig(t *testing.T) {
	f := facts(Facts{Paused: true, AppliedPaused: false})
	if s := Derive(f); s.Kind == StatePaused {
		t.Errorf("a pause that was not applied: %+v", s)
	}
	f.AppliedPaused = true
	if s := Derive(f); s.Kind != StatePaused || s.Code != CodePaused {
		t.Errorf("%+v", s)
	}
	f.ErrCode, f.RetryAfter = CodeRateLimited, stNow.Add(time.Hour)
	if s := Derive(f); s.Code != CodeRateLimited {
		t.Errorf("%+v", s)
	}
}

func TestUploadStates(t *testing.T) {
	up := func(f Facts) State { f.Upload = true; return Derive(facts(f)) }
	if s := up(Facts{}); s.Code != CodeBYOWaiting {
		t.Errorf("%+v", s)
	}
	if s := up(Facts{HasUploadedCert: true, UploadNotAfter: stNow.Add(20 * 24 * time.Hour)}); s.Kind != StateSecure || s.Code != CodeBYOExpiring || s.DaysLeft != 20 {
		t.Errorf("%+v", s)
	}
	if s := up(Facts{HasUploadedCert: true, UploadNotAfter: stNow.Add(13 * 24 * time.Hour)}); s.Kind != StateNeedsAction {
		t.Errorf("%+v", s)
	}
	if s := up(Facts{HasUploadedCert: true, UploadNotAfter: stNow.Add(-time.Second)}); s.Kind != StateExpired {
		t.Errorf("%+v", s)
	}
}

func TestACMEProblemClassification(t *testing.T) {
	cases := map[string]string{
		"urn:ietf:params:acme:error:connection":         CodeConnection,
		"urn:ietf:params:acme:error:unauthorized":       CodeUnauthorized,
		"urn:ietf:params:acme:error:dns":                CodeDNS,
		"urn:ietf:params:acme:error:rejectedIdentifier": CodeRejected,
		"urn:ietf:params:acme:error:caa":                CodeRejected,
		"urn:ietf:params:acme:error:rateLimited":        CodeRateLimited,
		"urn:ietf:params:acme:error:serverInternal":     CodeOther,
		"": CodeOther,
	}
	for in, want := range cases {
		if got := ClassifyProblem(in, "x").Code; got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	p := ClassifyProblem("urn:ietf:params:acme:error:rateLimited", "too many certificates (5) already issued, retry after 2026-12-03 10:00:00 UTC")
	if !p.RetryAfter.Equal(time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("%v", p.RetryAfter)
	}
}

// The paused-identifier fixture (testdata/paused_identifier.txt) is SYNTHETIC: see its
// header. It pins the classifier to Boulder's message shape and to an exact host match.
func TestLetsEncryptPausedIdentifierFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/paused_identifier.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "SYNTHETIC FIXTURE") {
		t.Error("the fixture must say it is synthetic until step 14 records a real one")
	}
	var typ, detail string
	for _, l := range strings.Split(string(raw), "\n") {
		if v, ok := strings.CutPrefix(l, "type: "); ok {
			typ = v
		}
		if v, ok := strings.CutPrefix(l, "detail: "); ok {
			detail = v
		}
	}
	p := ClassifyProblem(typ, detail)
	if !p.LEPaused || p.Code != CodeIdentifierPause || p.Portal != "https://acme-v02.api.letsencrypt.org/sfe/v1/unpause" {
		t.Fatalf("%+v", p)
	}
	if strings.Contains(p.Detail, "eyJ") {
		t.Errorf("the token survived: %q", p.Detail)
	}
	// Exact host only: a look-alike host, another scheme, port, user info or path is an ordinary rate limit.
	for _, bad := range []string{
		"https://acme-v02.api.letsencrypt.org.evil.example/sfe/v1/unpause?jwt=a",
		"https://evil.example/acme-v02.api.letsencrypt.org/sfe/v1/unpause?jwt=a",
		"https://acme-v02.api.letsencrypt.org@evil.example/sfe/v1/unpause?jwt=a",
		"http://acme-v02.api.letsencrypt.org/sfe/v1/unpause?jwt=a",
		"https://acme-v02.api.letsencrypt.org:444/sfe/v1/unpause?jwt=a",
		"https://acme-v02.api.letsencrypt.org/other?jwt=a",
		"https://ACME-V02.api.letsencrypt.org/sfe/v1/unpause?jwt=a",
	} {
		d := "Your account is temporarily prevented from requesting certificates for app.example.com and possibly others. Please visit: " + bad
		if q := ClassifyProblem(typ, d); q.LEPaused || q.Code != CodeRateLimited {
			t.Errorf("%s was accepted: %+v", bad, q)
		}
	}
	// The same text under another problem type is not the pause.
	if q := ClassifyProblem("urn:ietf:params:acme:error:connection", detail); q.LEPaused {
		t.Error("the type must match too")
	}
}
