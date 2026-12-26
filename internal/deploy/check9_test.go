package deploy

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/domaincheck"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// Plan 0006 step 9: domains.check as an action. The lookups themselves are tested in
// internal/domaincheck.

func okResult(name string) domaincheck.Result {
	m, _ := domains.CopyFor("dns_ok", domains.Args{"name": name, "addr": "203.0.113.9"})
	return domaincheck.Result{Name: name, CheckedAt: "2026-12-02T12:00:00Z", Code: "dns_ok", Message: m, Findings: []domains.Message{m},
		Addrs: []domaincheck.AddrResult{{Addr: "203.0.113.9", Family: "ipv4", Verdict: domaincheck.VerdictThisServer}}}
}

func (g *domRig) countingCheck() *atomic.Int64 {
	var n atomic.Int64
	g.chk.set(func(_ context.Context, in domaincheck.Input) (domaincheck.Result, error) {
		n.Add(1)
		return okResult(in.Name), nil
	})
	return &n
}

func TestCheckIsAdminAndRateLimitedPerCredentialAndInstall(t *testing.T) {
	g := newDomRig(t)
	calls := g.countingCheck()
	in := DomainCheckIn{Name: "app.example.com"}
	// Admin only: read and write tokens, MCP and a write-scope user are refused before anything runs.
	for name, a := range map[string]actions.Actor{"read token": domReadTok, "write token": domWrite, "mcp": domMCP,
		"write user": actions.UserSessionActor("2", "s2", actions.RoleAdmin, actions.ScopeWrite, g.clock().Add(time.Hour)), "webhook": actions.WebhookActor("w", "app.example.com")} {
		if _, err := g.invoke(a, "domains.check", in); err == nil {
			t.Errorf("%s ran domains.check", name)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("%d checks ran for a denied caller", calls.Load())
	}
	// 6 a minute per credential.
	for i := 0; i < 6; i++ {
		if _, err := g.invoke(domAdmin, "domains.check", in); err != nil {
			t.Fatalf("check %d: %v", i+1, err)
		}
	}
	if _, err := g.invoke(domAdmin, "domains.check", in); !errors.Is(err, actions.ErrRateLimited) {
		t.Fatalf("the 7th check in a minute: %v", err)
	}
	if calls.Load() != 6 {
		t.Errorf("%d checks ran", calls.Load())
	}
	// Another credential has its own bucket.
	if _, err := g.invoke(g.user(false), "domains.check", in); err != nil {
		t.Errorf("a second credential: %v", err)
	}
	// A refused name costs nothing.
	for i := 0; i < 10; i++ {
		if _, err := g.invoke(actions.TokenActor("77", actions.RoleAdmin, actions.ScopeAdmin), "domains.check", DomainCheckIn{Name: "10.0.0.1"}); !errors.Is(err, actions.ErrInvalidInput) {
			t.Fatalf("%v", err)
		}
	}
	for i := 0; i < 6; i++ {
		if _, err := g.invoke(actions.TokenActor("77", actions.RoleAdmin, actions.ScopeAdmin), "domains.check", in); err != nil {
			t.Fatalf("after refused names, check %d: %v", i+1, err)
		}
	}
	// The minute passes: the first credential may check again.
	g.advance(61 * time.Second)
	if _, err := g.invoke(domAdmin, "domains.check", in); err != nil {
		t.Errorf("after a minute: %v", err)
	}
	// 20 a minute for the whole install, whoever asks. Used so far in this minute: 1.
	used := 1
	var refused error
	for i := 0; i < 30 && refused == nil; i++ {
		_, err := g.invoke(actions.TokenActor(strings.Repeat("9", 1)+string(rune('a'+i)), actions.RoleAdmin, actions.ScopeAdmin), "domains.check", in)
		if err != nil {
			refused = err
			break
		}
		used++
	}
	if !errors.Is(refused, actions.ErrRateLimited) || used != 20 {
		t.Errorf("the install limit stopped at %d checks: %v", used, refused)
	}
	g.advance(61 * time.Second)
	if _, err := g.invoke(domAdmin, "domains.check", in); err != nil {
		t.Errorf("the install bucket did not refill: %v", err)
	}
}

func TestCheckValidatesTheNameBeforeAnyLookupAndLimit(t *testing.T) {
	g := newDomRig(t)
	calls := g.countingCheck()
	for _, bad := range []string{"", "localhost", "10.0.0.1", "a b.example.com", "a.*.example.com", "*.com", "exa{mple}.com", strings.Repeat("a", 300) + ".com"} {
		if _, err := g.invoke(domAdmin, "domains.check", DomainCheckIn{Name: bad}); !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if calls.Load() != 0 {
		t.Errorf("%d checks ran for refused names", calls.Load())
	}
}

func TestCheckInFlightIsBounded(t *testing.T) {
	g := newDomRig(t)
	release := make(chan struct{})
	var running atomic.Int64
	g.chk.set(func(ctx context.Context, in domaincheck.Input) (domaincheck.Result, error) {
		running.Add(1)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return okResult(in.Name), nil
	})
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := g.invoke(actions.TokenActor(string(rune('a'+i)), actions.RoleAdmin, actions.ScopeAdmin), "domains.check", DomainCheckIn{Name: "app.example.com"})
			errs <- err
		}(i)
	}
	for running.Load() < 4 {
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := g.invoke(actions.TokenActor("z", actions.RoleAdmin, actions.ScopeAdmin), "domains.check", DomainCheckIn{Name: "app.example.com"}); !errors.Is(err, actions.ErrRateLimited) {
		t.Errorf("a fifth concurrent check: %v", err)
	}
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("%v", err)
		}
	}
	// A slot is free again.
	if _, err := g.invoke(actions.TokenActor("y", actions.RoleAdmin, actions.ScopeAdmin), "domains.check", DomainCheckIn{Name: "app.example.com"}); err != nil {
		t.Errorf("%v", err)
	}
}

func TestCheckStoresItsResultOnAnExistingDomainOnly(t *testing.T) {
	g := newDomRig(t)
	g.countingCheck()
	out := g.must(domAdmin, "domains.check", DomainCheckIn{Name: "new.example.com"}).(DomainCheckOut)
	if out.Stored || out.Code != "dns_ok" || out.Name != "new.example.com" {
		t.Errorf("%+v", out)
	}
	g.add("app.example.com")
	if l := g.must(domAdmin, "domains.list", DomainListIn{}).(DomainsOut); l.Domains[0].DNS != nil {
		t.Errorf("a result before any check: %+v", l.Domains[0].DNS)
	}
	out = g.must(domAdmin, "domains.check", DomainCheckIn{Name: "App.Example.COM"}).(DomainCheckOut)
	if !out.Stored {
		t.Errorf("%+v", out)
	}
	d := g.domain("app.example.com")
	if d.DNSCheckJSON == "" || d.DNSCheckedAt == "" || strings.Contains(d.DNSCheckJSON, "\n") {
		t.Errorf("%+v", d)
	}
	// domains.list shows the stored result and runs no check of its own.
	calls := g.countingCheck()
	l := g.must(domAdmin, "domains.list", DomainListIn{}).(DomainsOut)
	if calls.Load() != 0 || l.Domains[0].DNS == nil || l.Domains[0].DNS.Code != "dns_ok" || l.Domains[0].DNS.CheckedAt == "" || l.Domains[0].DNS.Message.Heading == "" {
		t.Errorf("%d checks, %+v", calls.Load(), l.Domains[0])
	}
	// A damaged stored result is ignored, not an error.
	mustExec(t, g.st, `UPDATE domains SET dns_check_json = '{not json' WHERE name = 'app.example.com'`)
	if l = g.must(domAdmin, "domains.list", DomainListIn{}).(DomainsOut); l.Domains[0].DNS != nil {
		t.Errorf("%+v", l.Domains[0].DNS)
	}
}

func TestCheckPassesTheUploadFactsOfTheDomain(t *testing.T) {
	g := newDomRig(t)
	var seen []*domaincheck.UploadInfo
	g.chk.set(func(_ context.Context, in domaincheck.Input) (domaincheck.Result, error) {
		seen = append(seen, in.Upload)
		return okResult(in.Name), nil
	})
	g.add("auto.example.com")
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	if _, err := g.upload(g.user(true), "up.example.com", 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"auto.example.com", "up.example.com", "unknown.example.com"} {
		g.must(actions.TokenActor(n, actions.RoleAdmin, actions.ScopeAdmin), "domains.check", DomainCheckIn{Name: n})
	}
	if len(seen) != 3 || seen[0] != nil || seen[2] != nil || seen[1] == nil || !seen[1].HasCert || seen[1].CloudflareOrigin {
		t.Errorf("%+v", seen)
	}
}

func TestCheckUnavailableWithoutAChecker(t *testing.T) {
	g := newDomRig(t) // the rig's switchable checker answers "unavailable" until a test sets one
	if _, err := g.invoke(domAdmin, "domains.check", DomainCheckIn{Name: "app.example.com"}); !errors.Is(err, actions.ErrUnavailable) {
		t.Errorf("%v", err)
	}
}

// The list, the details and every other domain action stay offline: the one place that
// reaches the network is the checker behind domains.check.
func TestDomainsListNeverResolvesOrProbesAfterStep9(t *testing.T) {
	for _, f := range []string{"domainactions.go", "domainroutes.go", "acmeactions.go"} {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{`"net"`, "net.Lookup", "net/http", "Dialer", ".Check(ctx", "domaincheck.Checker"} {
			if strings.Contains(string(src), bad) {
				t.Errorf("%s uses %s", f, bad)
			}
		}
	}
	g := newDomRig(t)
	calls := g.countingCheck()
	g.add("app.example.com")
	g.must(domAdmin, "domains.list", DomainListIn{})
	g.must(domAdmin, "domains.list", DomainListIn{Service: "p/web"})
	g.must(domAdmin, "services.list", actions.None{})
	g.must(domAdmin, "services.get", ServiceRefIn{Service: "p/web"})
	if calls.Load() != 0 {
		t.Errorf("%d checks ran from reads", calls.Load())
	}
}

func TestDomainMessageCarriesTheCopyOfTheCode(t *testing.T) {
	g := newDomRig(t)
	g.add("app.example.com")
	mustExec(t, g.st, `UPDATE domains SET cert_error_code = 'acme_connection', cert_error_detail = 'timeout during connect', cert_error_at = ? WHERE name = 'app.example.com'`, g.clock().Add(-time.Minute).UTC().Format("2006-01-02T15:04:05Z"))
	l := g.must(domAdmin, "domains.list", DomainListIn{}).(DomainsOut)
	m := l.Domains[0].Message
	if l.Domains[0].Code != "acme_connection" || m == nil || m.Heading != "▲ Let's Encrypt couldn't connect" || !strings.Contains(m.Happened, "app.example.com") || strings.Contains(m.Happened+m.ToDo, "<") {
		t.Errorf("%+v %+v", l.Domains[0], m)
	}
}

// "ServerDock tries again at <time>" is paused_until (here the 4 h back-off), never the
// CA's one-hour Retry-After; the rate-limit row is the one that shows the CA's time.
func TestPausedMessageUsesPausedUntilNotRetryAfter(t *testing.T) {
	g := newDomRig(t)
	g.add("app.example.com")
	d := g.domain("app.example.com")
	now := g.clock()
	d.PausedUntil = now.Add(4 * time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	d.CertRetryAfter = now.Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	d.AcmePauseStreak = 2
	o := DomainOut{Name: d.Name, Code: domains.CodePaused}
	m := domainMessage(o, d, domains.State{Kind: domains.StatePaused, Code: domains.CodePaused}, "")
	want4h := now.Add(4 * time.Hour).UTC().Format(copyTime)
	if m == nil || !strings.Contains(m.ToDo, "tries again at "+want4h) || strings.Contains(m.ToDo, now.Add(time.Hour).UTC().Format(copyTime)) {
		t.Errorf("%+v (want %s)", m, want4h)
	}
	if !strings.Contains(m.Happened, "paused this name 2 times in a row") {
		t.Errorf("%+v", m)
	}
	o.Code = domains.CodeRateLimited
	m = domainMessage(o, d, domains.State{Kind: domains.StatePaused, Code: domains.CodeRateLimited}, "")
	if m == nil || !strings.Contains(m.Happened, now.Add(time.Hour).UTC().Format(copyTime)) {
		t.Errorf("the rate-limit row does not show the CA's time: %+v", m)
	}
}

func TestHadFailuresReadsTheFailTimesArray(t *testing.T) {
	for js, want := range map[string]bool{"[]": false, `["2026-12-02T12:00:00.000Z"]`: true, "": true, "garbage": true} {
		if got := hadFailures(js); got != want {
			t.Errorf("%q: %v", js, got)
		}
	}
}
