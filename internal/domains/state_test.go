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

// readProblemFixture returns the file and its "type:" and "detail:" lines.
func readProblemFixture(t *testing.T, name string) (raw, typ, detail string) {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "type: "); ok {
			typ = v
		}
		if v, ok := strings.CutPrefix(l, "detail: "); ok {
			detail = v
		}
	}
	return string(b), typ, detail
}

// The paused-identifier fixture (testdata/paused_identifier.txt) is the real wording, with
// the names and the token replaced, confirmed against Boulder's source and real reports
// (plan 0006 step 14). It pins the classifier to that message shape and to an exact host match.
func TestLetsEncryptPausedIdentifierFixture(t *testing.T) {
	raw, typ, detail := readProblemFixture(t, "testdata/paused_identifier.txt")
	if strings.Contains(raw, "SYNTHETIC FIXTURE") || !strings.Contains(raw, "retrieved 2026-12-02") ||
		!strings.Contains(raw, "https://community.letsencrypt.org/t/") || !strings.Contains(raw, "9459cb5d6f37a296c13ccc5e778ebdcfe49699d3") {
		t.Error("the fixture must name its sources, the Boulder commit and the retrieval date")
	}
	p := ClassifyProblem(typ, detail)
	if !p.LEPaused || p.Code != CodeIdentifierPause || p.Portal != "https://portal.letsencrypt.org/sfe/v1/unpause" {
		t.Fatalf("%+v", p)
	}
	if strings.Contains(p.Detail, "eyJ") {
		t.Errorf("the token survived: %q", p.Detail)
	}
	// Exact host only: a look-alike host, another scheme, port, user info or path is an ordinary rate limit.
	for _, bad := range []string{
		"https://portal.letsencrypt.org.evil.example/sfe/v1/unpause?jwt=a",
		"https://evil.example/portal.letsencrypt.org/sfe/v1/unpause?jwt=a",
		"https://portal.letsencrypt.org@evil.example/sfe/v1/unpause?jwt=a",
		"http://portal.letsencrypt.org/sfe/v1/unpause?jwt=a",
		"https://portal.letsencrypt.org:444/sfe/v1/unpause?jwt=a",
		"https://portal.letsencrypt.org/other?jwt=a",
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
	// A real sample names several domains: "a, b and possibly others".
	if !strings.Contains(detail, "app.example.com, www.app.example.com and possibly others") {
		t.Error("the fixture should keep the multi-name form")
	}
}

// Let's Encrypt staging words the same pause with its own portal host, which is not on the
// allowlist: today that is an ordinary rate limit, and the token is still stripped. This
// pins the present behaviour; adding the staging host is the maintainer's call (plan 0006
// Revision 12).
func TestLetsEncryptStagingPauseIsAnOrdinaryRateLimitToday(t *testing.T) {
	raw, typ, detail := readProblemFixture(t, "testdata/paused_identifier_staging.txt")
	if !strings.Contains(raw, "portal-staging.letsencrypt.org") {
		t.Fatal("the staging fixture must carry the staging host")
	}
	p := ClassifyProblem(typ, detail)
	if p.LEPaused || p.Code != CodeRateLimited {
		t.Fatalf("%+v", p)
	}
	if strings.Contains(p.Detail, "eyJ") {
		t.Errorf("the token survived: %q", p.Detail)
	}
}

// A name the restart budget paused before any failure was recorded gets its own reason
// and copy (M4a Y4): nothing was tried, so "attempts failed" would be untrue.
func TestPausedUntriedHasItsOwnReasonAndCopy(t *testing.T) {
	f := facts(Facts{Paused: true, AppliedPaused: true, Untried: true})
	s := Derive(f)
	if s.Kind != StatePaused || s.Code != CodePausedUntried || CodePausedUntried != "acme_paused_untried" {
		t.Fatalf("%+v", s)
	}
	m, ok := CopyFor(s.Code, Args{"time": "14:20 UTC"})
	if !ok || m.Heading != "⏸ Paused" ||
		m.Happened+" "+m.ToDo != "Paused before a check could run: several setting changes in a short time restarted it. It retries by itself at 14:20 UTC." {
		t.Errorf("%+v", m)
	}
	if strings.Contains(m.Happened+m.ToDo, "failed") || strings.Contains(m.Happened+m.ToDo, "<") {
		t.Errorf("%+v", m)
	}
}

// A name paused after a recorded failure (or with an error on the row) keeps the old code.
func TestPausedAfterFailuresKeepsTheOldCopy(t *testing.T) {
	for _, f := range []Facts{
		{Paused: true, AppliedPaused: true, Untried: false},
		{Paused: true, AppliedPaused: true, Untried: true, ErrCode: CodeConnection},
	} {
		s := Derive(facts(f))
		if s.Kind != StatePaused || s.Code != CodePaused {
			t.Errorf("%+v: %+v", f, s)
		}
	}
	m, _ := CopyFor(CodePaused, Args{"time": "14:20 UTC"})
	if !strings.Contains(m.Happened, "Several attempts failed recently") {
		t.Errorf("%+v", m)
	}
}

// Plan 0056: a server that does not hold ports 80 and 443 has nothing to report about a
// certificate, however old the row is.
func TestDeriveWaitsForPorts(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	for _, f := range []Facts{
		{Now: now, Guest: true, StartedAt: now.Add(-time.Hour)},
		{Now: now, Guest: true, AgentKnown: true, ErrCode: "acme_connection"},
		{Now: now, Guest: true, Upload: true, HasUploadedCert: true, UploadNotAfter: now.Add(-time.Hour)},
	} {
		if s := Derive(f); s.Kind != StateSettingUp || s.Code != CodeWaitsForPorts {
			t.Errorf("%+v: %+v", f, s)
		}
	}
	if s := Derive(Facts{Now: now, Guest: true, Tunnel: true}); s.Code == CodeWaitsForPorts {
		t.Error("a tunnel name needs no port")
	}
}
