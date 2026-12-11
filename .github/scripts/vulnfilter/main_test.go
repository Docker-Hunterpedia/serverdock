package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	joseV3 = "github.com/go-jose/go-jose/v3"
	ver    = "v3.0.5"
)

var (
	ids    = []string{"GO-2026-6810", "GO-2026-6811", "GO-2026-6812", "GO-2026-6813"}
	accept = Accepted{Module: joseV3, Version: ver, Expires: "2027-03-31", IDs: ids}
	today  = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
)

const config = `{"config":{"protocol_version":"v1.0.0","scanner_name":"govulncheck","scanner_version":"v1.10.0"}}`

// osv is an OSV message; fixed adds a fixed event for go-jose v3.
func osv(id, fixed string) string {
	ev := `{"introduced":"0"}`
	if fixed != "" {
		ev += fmt.Sprintf(`,{"fixed":%q}`, fixed)
	}
	return fmt.Sprintf(`{"osv":{"id":%q,"affected":[`+
		`{"package":{"name":"github.com/go-jose/go-jose","ecosystem":"Go"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"}]}]},`+
		`{"package":{"name":%q,"ecosystem":"Go"},"ranges":[{"type":"SEMVER","events":[%s]}]},`+
		`{"package":{"name":"github.com/go-jose/go-jose/v4","ecosystem":"Go"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"4.1.6"}]}]}]}}`,
		id, joseV3, ev)
}

// called is a symbol-level finding (trace[0].function set).
func called(id, module, version string) string {
	return fmt.Sprintf(`{"finding":{"osv":%q,"trace":[{"module":%q,"version":%q,"package":%q,"function":"ParseSigned"},`+
		`{"module":"go.step.sm/crypto","version":"v0.91.0","package":"go.step.sm/crypto/jose","function":"ParseSigned"}]}}`,
		id, module, version, module)
}

// moduleOnly is a module-level finding, which govulncheck does not fail on.
func moduleOnly(id, module, version string) string {
	return fmt.Sprintf(`{"finding":{"osv":%q,"trace":[{"module":%q,"version":%q}]}}`, id, module, version)
}

// today's stream: the four accepted IDs, called, no fix, plus noise.
func base() []string {
	s := []string{config, `{"progress":{"message":"Checking the code against the vulnerabilities..."}}`}
	for _, id := range ids {
		s = append(s, osv(id, ""), moduleOnly(id, joseV3, ver), called(id, joseV3, ver), called(id, joseV3, ver))
	}
	// An advisory in another module that is imported but not called: ignored.
	s = append(s, osv("GO-2026-9999", ""), moduleOnly("GO-2026-9999", "example.com/other", "v1.0.0"))
	return s
}

func run(t *testing.T, stream []string, acc Accepted, now time.Time) (info, problems []string) {
	t.Helper()
	return Check(strings.NewReader(strings.Join(stream, "\n")), acc, now)
}

func wantProblem(t *testing.T, problems []string, substr string) {
	t.Helper()
	for _, p := range problems {
		if strings.Contains(p, substr) {
			return
		}
	}
	t.Fatalf("no problem contains %q; got %q", substr, problems)
}

func TestTodaysStreamPasses(t *testing.T) {
	info, problems := run(t, base(), accept, today)
	if len(problems) > 0 {
		t.Fatalf("today's stream must pass: %q", problems)
	}
	if !strings.Contains(strings.Join(info, "\n"), "ok, 4 called finding(s)") {
		t.Errorf("summary missing: %q", info)
	}
}

func TestLastDayPassesAndNextDayFails(t *testing.T) {
	last := time.Date(2027, 3, 31, 23, 59, 0, 0, time.UTC)
	if _, p := run(t, base(), accept, last); len(p) > 0 {
		t.Fatalf("the expiry day itself is valid: %q", p)
	}
	_, p := run(t, base(), accept, last.Add(2*time.Minute))
	wantProblem(t, p, "expired on 2027-03-31")
}

func TestNewIDFails(t *testing.T) {
	s := append(base(), osv("GO-2027-0001", ""), called("GO-2027-0001", "example.com/other", "v1.2.3"))
	_, p := run(t, s, accept, today)
	wantProblem(t, p, "GO-2027-0001: called vulnerable code in example.com/other@v1.2.3; it is not accepted")
}

func TestNewIDInTheSameModuleFails(t *testing.T) {
	s := append(base(), osv("GO-2027-0002", ""), called("GO-2027-0002", joseV3, ver))
	_, p := run(t, s, accept, today)
	wantProblem(t, p, "GO-2027-0002: called vulnerable code")
}

func TestStaleEntryFails(t *testing.T) {
	var s []string
	for _, line := range base() {
		if !strings.Contains(line, `"GO-2026-6813"`) || !strings.Contains(line, `"function"`) {
			s = append(s, line)
		}
	}
	_, p := run(t, s, accept, today)
	wantProblem(t, p, "GO-2026-6813: accepted but no longer reported as called; remove the stale entry")
}

func TestExpiredListFails(t *testing.T) {
	_, p := run(t, base(), accept, time.Date(2027, 4, 1, 0, 0, 0, 0, time.UTC))
	wantProblem(t, p, "the accepted list expired on 2027-03-31")
}

func TestFixedEventFails(t *testing.T) {
	s := base()
	for i, line := range s {
		if strings.HasPrefix(line, `{"osv":{"id":"GO-2026-6811"`) {
			s[i] = osv("GO-2026-6811", "3.0.6")
		}
	}
	_, p := run(t, s, accept, today)
	wantProblem(t, p, "GO-2026-6811: github.com/go-jose/go-jose/v3 now has a fixed version (3.0.6)")
}

func TestFixOnlyInV4DoesNotCount(t *testing.T) {
	// base() already carries a v4 fixed event in every OSV entry.
	if _, p := run(t, base(), accept, today); len(p) > 0 {
		t.Fatalf("a v4 fix is not a v3 fix: %q", p)
	}
}

func TestOtherModuleVersionFails(t *testing.T) {
	s := append(base(), called("GO-2026-6810", joseV3, "v3.0.6"))
	_, p := run(t, s, accept, today)
	wantProblem(t, p, "GO-2026-6810: now reported in github.com/go-jose/go-jose/v3@v3.0.6")
}

func TestEmptyStreamFails(t *testing.T) {
	for name, stream := range map[string][]string{"empty": nil, "white space": {"  \n\t"}} {
		t.Run(name, func(t *testing.T) {
			_, p := run(t, stream, accept, today)
			wantProblem(t, p, "govulncheck printed nothing")
		})
	}
}

func TestNotGovulncheckFails(t *testing.T) {
	_, p := run(t, []string{`{"progress":{"message":"x"}}`}, accept, today)
	wantProblem(t, p, "no config message")
	_, p = run(t, []string{config, `{"finding":`}, accept, today)
	wantProblem(t, p, "not valid JSON")
	_, p = run(t, []string{"No vulnerabilities found."}, accept, today)
	wantProblem(t, p, "not valid JSON")
}

func TestMissingOSVEntryFails(t *testing.T) {
	var s []string
	for _, line := range base() {
		if !strings.HasPrefix(line, `{"osv":{"id":"GO-2026-6812"`) {
			s = append(s, line)
		}
	}
	_, p := run(t, s, accept, today)
	wantProblem(t, p, "GO-2026-6812: no OSV entry")
}

func TestBadListFails(t *testing.T) {
	bad := accept
	bad.Expires = "31 March 2027"
	_, p := run(t, base(), bad, today)
	wantProblem(t, p, "is not a YYYY-MM-DD date")
	bad = accept
	bad.IDs = append([]string{"GO-2026-6810"}, ids...)
	_, p = run(t, base(), bad, today)
	wantProblem(t, p, "repeated id")
}

// The checked-in list is valid and is the narrow exception the maintainer accepted.
func TestCheckedInList(t *testing.T) {
	a, err := loadAccepted("../../vuln-accepted.json")
	if err != nil {
		t.Fatal(err)
	}
	if a.Module != joseV3 || a.Version != ver || a.Expires != "2027-03-31" || strings.Join(a.IDs, ",") != strings.Join(ids, ",") {
		t.Fatalf("the accepted list changed: %+v; a wider exception needs a maintainer decision and docs/security-evidence.md", a)
	}
}
