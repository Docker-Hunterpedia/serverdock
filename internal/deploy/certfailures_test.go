package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare/cftest"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
)

// A record that cannot be made says which of the dns_* codes it is.
func TestWhyARecordWasNotMade(t *testing.T) {
	for want, fail := range map[string]int{domains.CodeDNSToken: 403, domains.CodeDNSAPIDown: 500} {
		x := wildRig(t)
		x.cf.Fail(cftest.Failure{Method: "GET", Status: fail})
		var ce *domains.CheckError
		if err := x.dns.PresentTXT(context.Background(), checkName, valueOne); !errors.As(err, &ce) || ce.Code != want {
			t.Errorf("%d: %v", fail, err)
		}
	}
	x := wildRig(t)
	var ce *domains.CheckError
	if err := x.dns.PresentTXT(context.Background(), "_acme-challenge.other.test", valueOne); !errors.As(err, &ce) || ce.Code != domains.CodeDNSRefused {
		t.Errorf("not ours: %v", err)
	}
}

// The hub's own certificates: the event's code is shown, without counting at the CA.
func TestACheckFailureReachesThePage(t *testing.T) {
	x := wildRig(t)
	for i := range domainstore.FailureLimit + 3 {
		x.event("failed", "*.example.com", time.Duration(i)*time.Second, domains.CheckProblemType(domains.CodeDNSToken), "")
	}
	out := x.must(domReadTok, "domains.list", DomainListIn{}).(DomainsOut).Domains
	if len(out) != 1 || out[0].Code != domains.CodeDNSToken || out[0].Message == nil || !strings.Contains(out[0].Message.ToDo, "Settings > DNS") {
		t.Fatalf("%+v", out)
	}
	if n := x.count(`SELECT count(*) FROM domains WHERE cert_fail_times = '[]'`); n != 1 {
		t.Error("counted as a failure at the CA")
	}
}

// remoteStatus answers cert_status on web1.
func (g *remoteDomRig) remoteStatus(t *testing.T, st agentops.HostCertStatus, fail *bool) {
	t.Helper()
	g.box.extra = map[string]agent.Handler{agent.OpCertStatus: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
		var a agentops.CertStatusArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		if fail != nil && *fail {
			return nil, errors.New("no")
		}
		res := agentops.CertStatusResult{Hosts: []agentops.HostCertStatus{}}
		for _, h := range a.Hosts {
			s := st
			s.Host = h
			if !a.Failures {
				s.FailCode, s.FailedAt = "", ""
			}
			res.Hosts = append(res.Hosts, s)
		}
		return res, nil
	}}
}

// Another server's failure comes with its cert_status, from an agent that knows the field;
// a word the hub does not know is never shown.
func TestAnotherServersFailureReachesThePage(t *testing.T) {
	for _, c := range []struct {
		why  string
		cap  bool
		code string
		want string
	}{
		{"new agent", true, domains.CodeDNSHubAway, domains.CodeDNSHubAway},
		{"HTTP-01 name", true, domains.CodeConnection, domains.CodeConnection},
		{"older agent", false, domains.CodeDNSHubAway, ""},
		{"made up", true, "see http://evil.example", ""},
	} {
		g := newRemoteDomRig(t)
		if c.cap {
			g.box.caps = []string{agent.CapDeploy, agent.CapProxy, agent.CapDNS01}
		}
		g.remoteStatus(t, agentops.HostCertStatus{Source: "none", FailCode: c.code, FailedAt: time.Now().UTC().Format(time.RFC3339)}, nil)
		g.start(t, "web1")
		if _, err := g.call("domains.add", m{"service": "shop/api", "name": "app.example.org"}); err != nil {
			t.Fatal(err)
		}
		out, err := g.call("domains.list", m{})
		if err != nil {
			t.Fatal(err)
		}
		d := out.(DomainsOut).Domains[0]
		if c.want == "" {
			if d.State != domains.StateSettingUp || d.Code != "" {
				t.Errorf("%s: %s %q", c.why, d.State, d.Code)
			}
		} else if d.State != domains.StateNeedsAction || d.Code != c.want || d.Message == nil {
			t.Errorf("%s: %s %q %+v", c.why, d.State, d.Code, d.Message)
		}
	}
}

// The daily check asks every server: a renewal that fails there ends in the expiry alert,
// and a server that does not answer for seven days is listed, until it answers again.
func TestDailyCheckOfEveryServer(t *testing.T) {
	g := newRemoteDomRig(t)
	end := time.Now().Add(9 * 24 * time.Hour).UTC().Format(time.RFC3339)
	silent := false
	g.remoteStatus(t, agentops.HostCertStatus{Source: "managed", Present: true, Trusted: true, NotAfter: end}, &silent)
	g.start(t, "web1")
	if _, err := g.call("domains.add", m{"service": "shop/api", "name": "app.example.org"}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	certs, err := (*Routes)(nil).CertExpiries(ctx, g.DB, g.ds, g.ss.CertStatus)
	if err != nil || len(certs) != 1 || certs[0].NotAfter.Format(time.RFC3339) != end {
		t.Fatalf("%+v %v", certs, err)
	}
	now := time.Now()
	var raised, resolved []string
	hk := &Housekeeping{DB: g.DB, Now: func() time.Time { return now }, SiteCerts: g.ss.CertStatus,
		Notice: func(_, key, _, detail string) { raised = append(raised, key+" "+detail) },
		Resolve: func(key string) {
			resolved = append(resolved, key)
		}}
	run := func() string {
		t.Helper()
		s, err := hk.SiteCertsTask(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	run()
	// The certificate check asked already: the task takes its answer, silence too, once.
	calls := 0
	hk.SiteCerts = func(ctx context.Context, server string, hosts []string) ([]agentops.HostCertStatus, error) {
		calls++
		return g.ss.CertStatus(ctx, server, hosts)
	}
	if _, err := hk.DailyCertStatus(ctx, "web1", []string{"app.example.org"}); err != nil {
		t.Fatal(err)
	}
	if run(); calls != 1 {
		t.Fatalf("asked %d times", calls)
	}
	if run(); calls != 2 {
		t.Fatalf("the next run asks again: %d", calls)
	}
	hk.SiteCerts = g.ss.CertStatus
	silent = true
	now = now.Add(6 * 24 * time.Hour)
	if s := run(); len(raised) != 0 || !strings.Contains(s, "No answer from web1") {
		t.Fatalf("after 6 days: %q %v", s, raised)
	}
	now = now.Add(2 * 24 * time.Hour)
	run()
	key := alerts.ServerCertsUnchecked("web1", 8).Key
	if len(raised) != 1 || !strings.HasPrefix(raised[0], key+" ") || !strings.Contains(raised[0], "for 8 days") {
		t.Fatalf("after 8 days: %v", raised)
	}
	mustExec(t, g.DB, `INSERT INTO alerts(key, kind, title, detail, first_at, last_at, count) VALUES (?, ?, 't', 'd', 1, 1, 1)`, key, alerts.KindServerCertsUnknown)
	silent = false
	run()
	if len(resolved) != 1 || resolved[0] != key {
		t.Fatalf("answered again: %v", resolved)
	}
	// With nothing to ask about, the task is skipped and the line and its time go.
	mustExec(t, g.DB, `DELETE FROM domains`)
	resolved = nil
	if _, err := hk.SiteCertsTask(ctx); !errors.Is(err, housekeeping.ErrSkipped) || len(resolved) != 1 {
		t.Fatalf("%v %v", err, resolved)
	}
	var n int
	if err := g.DB.R.QueryRow(`SELECT count(*) FROM meta WHERE key LIKE 'certs!_checked:%' ESCAPE '!'`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
