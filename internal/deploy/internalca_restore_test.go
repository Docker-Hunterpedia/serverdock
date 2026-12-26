package deploy

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

// A state restore may bring back a record that is older than what a server serves, and an
// authority that was replaced since. The daily run does not sign over a good certificate the
// panel does not know of, on an enrolled server or on its own.
func TestInternalCADoesNotSignOverACertificateItDoesNotKnow(t *testing.T) {
	const host = "wiki.corp.internal"
	// served is what the server says: "" for the recorded certificate.
	var served struct {
		sha  string
		left time.Duration
	}
	status := func(recorded func() string, names []string) []agentops.HostCertStatus {
		var out []agentops.HostCertStatus
		for _, n := range names {
			sha := served.sha
			if sha == "" {
				sha = recorded()
			}
			out = append(out, agentops.HostCertStatus{Host: n, Source: "upload", Present: true, SHA256: sha, NotAfter: time.Now().Add(served.left).UTC().Format(time.RFC3339)})
		}
		return out
	}
	check := func(t *testing.T, h *Housekeeping, sha func() string) {
		t.Helper()
		var raised []string
		h.Notice = func(_, key, _, detail string) {
			raised = append(raised, key)
			if strings.HasSuffix(key, ":served/"+host) && !strings.Contains(detail, "between installing") {
				t.Error("the other cause is not named:", detail)
			}
		}
		h.Now = func() time.Time { return time.Now().Add(61 * 24 * time.Hour) }
		first := sha()
		served.sha, served.left = strings.Repeat("a", 64), 90*24*time.Hour
		if _, err := h.internalCADaily(context.Background()); err == nil || sha() != first {
			t.Fatal("signed over a certificate that is not on record:", err)
		}
		if !slices.Contains(raised, "internal_ca_confirm:served/"+host) {
			t.Fatal("nobody is told", raised)
		}
		// The served one is due: it is signed, like one that matches the record.
		served.left = 10 * 24 * time.Hour
		if _, err := h.internalCADaily(context.Background()); err != nil || sha() == first {
			t.Fatal("a certificate that ends soon was not signed again:", err)
		}
		second := sha()
		served.sha, served.left = "", 90*24*time.Hour
		if _, err := h.internalCADaily(context.Background()); err != nil || sha() == second {
			t.Fatal("the recorded certificate was not signed again:", err)
		}
	}
	t.Run("enrolled server", func(t *testing.T) {
		var sha func() string
		g, _ := caRig(t, func(ops map[string]agent.Handler) {
			ops[agent.OpCertStatus] = func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
				var a agentops.CertStatusArgs
				if err := json.Unmarshal(raw, &a); err != nil {
					return nil, err
				}
				return agentops.CertStatusResult{Hosts: status(sha, a.Hosts)}, nil
			}
		})
		sha = func() string {
			c, _, err := g.ds.GetSiteCert(context.Background(), host)
			if err != nil {
				t.Error(err)
			}
			return c.SHA256
		}
		g.must(t, "internal_ca.create", m{"name": "home", "zones": []string{"corp.internal"}})
		g.must(t, "domains.add", m{"service": "shop/api", "name": host})
		g.must(t, "domains.use_internal_ca", m{"name": host})
		check(t, &Housekeeping{DB: g.DB, Run: g.reg.SystemInvoker()}, sha)
	})
	t.Run("this server", func(t *testing.T) {
		sites := proxy.OpenSiteCerts(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		var sha func() string
		g := newDomRigCfg(t, func(c *DomainConfig) {
			c.Certs = siteLocalCerts{c.Certs.(*fakeAgentCerts), sites}
			c.Status = func(_ context.Context, names []string) ([]agentops.HostCertStatus, error) {
				return status(sha, names), nil
			}
		})
		sha = func() string {
			c, _, err := g.ds.GetSiteCert(context.Background(), host)
			if err != nil {
				t.Error(err)
			}
			return c.SHA256
		}
		served.sha, served.left = "", 90*24*time.Hour
		g.nowMu.Lock()
		g.now = time.Now() // the status above counts from the real time
		g.nowMu.Unlock()
		g.must(g.user(true), "internal_ca.create", m{"name": "home", "zones": []string{"corp.internal"}})
		g.add(host, func(in *DomainAddIn) { in.Source = "upload" })
		g.must(g.user(true), "domains.use_internal_ca", m{"name": host})
		check(t, &Housekeeping{DB: g.st, Run: g.inv}, sha)
	})
}

// After a state restore nothing is signed until an admin says that the authority of the
// restored state is still the one the devices trust.
func TestInternalCAWaitsForAnAdminAfterARestore(t *testing.T) {
	g, sites := caRig(t)
	ctx := context.Background()
	const host = "wiki.corp.internal"
	ca := g.must(t, "internal_ca.create", m{"name": "home", "zones": []string{"corp.internal"}}).(InternalCAOut)
	g.must(t, "domains.add", m{"service": "shop/api", "name": host})
	// The authority the caller was shown is the one that signs, or nothing is signed.
	g.refused(t, "domains.use_internal_ca", m{"name": host, "fingerprint": strings.Repeat("0", 64)}, "another internal CA signs now")
	g.must(t, "domains.use_internal_ca", m{"name": host, "fingerprint": strings.ToUpper(ca.Fingerprint)})
	confirm := m{"name": "home", "fingerprint": ca.Fingerprint}
	g.refused(t, "internal_ca.confirm", confirm, "does not wait")

	mustExec(t, g.DB, `INSERT INTO meta(key, value) VALUES (?, 'x')`, statebackup.RestoredAtKey)
	if _, err := HoldRestored(ctx, g.DB, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := g.ds.LoseSiteCert(ctx, "web1", host); err != nil {
		t.Fatal(err)
	}
	var raised []string
	h := &Housekeeping{DB: g.DB, Run: g.reg.SystemInvoker(), Notice: func(_, _, _, detail string) { raised = append(raised, detail) }}
	if n, err := h.internalCADaily(ctx); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if !slices.ContainsFunc(raised, func(d string) bool {
		return strings.Contains(d, "devices trust") && strings.Contains(d, ca.Fingerprint)
	}) {
		t.Fatal("nobody is asked", raised)
	}
	g.refused(t, "domains.use_internal_ca", m{"name": host}, "restored from a backup")
	if got := g.must(t, "internal_ca.get", m{}).(InternalCAsOut); !got.CAs[0].Unconfirmed {
		t.Fatalf("%+v", got.CAs)
	}
	g.refused(t, "internal_ca.confirm", m{"name": "home", "fingerprint": strings.Repeat("0", 64)}, "no active internal CA")
	// The authority's confirmation releases no server: each one is asked about on its own.
	out := g.must(t, "internal_ca.confirm", confirm).(InternalCAServerOut)
	if len(out.Signed) != 0 || len(out.Failed) != 0 || !strings.Contains(out.Note, "next daily run") {
		t.Fatalf("%+v", out)
	}
	g.refused(t, "domains.use_internal_ca", m{"name": host}, "Confirm web1. It was enrolled on ")
	out = confirmWeb1(t, g)
	if !slices.Equal(out.Signed, []string{host}) || len(out.Failed) != 0 || !sites.Has(host) {
		t.Fatalf("%+v", out)
	}
	if got := g.must(t, "internal_ca.get", m{}).(InternalCAsOut); got.CAs[0].Unconfirmed {
		t.Fatal("still waiting")
	}

	// Replacing the authority instead needs no confirmation: the new one is the admin's own.
	mustExec(t, g.DB, `INSERT INTO meta(key, value) VALUES (?, 'x')`, statebackup.RestoredAtKey)
	if _, err := HoldRestored(ctx, g.DB, time.Now()); err != nil {
		t.Fatal(err)
	}
	g.must(t, "internal_ca.replace", m{"name": "next", "zones": []string{"corp.internal"}})
	confirmWeb1(t, g)
	g.must(t, "domains.use_internal_ca", m{"name": host})
}

func confirmWeb1(t *testing.T, g *remoteDomRig) InternalCAServerOut {
	t.Helper()
	held := g.must(t, "internal_ca.get", m{}).(InternalCAsOut).Unconfirmed
	if len(held) != 1 || held[0].Server != "web1" {
		t.Fatalf("%+v", held)
	}
	return g.must(t, "internal_ca.confirm_server", m{"server": "web1", "enrolled_at": held[0].EnrolledAt}).(InternalCAServerOut)
}

// A server that takes long gets a minute of the daily run; what is left over is the first the
// next day, because it is what ends first.
func TestInternalCASpendsOnlySoLongOnOneServer(t *testing.T) {
	g, _ := caRig(t)
	ctx := context.Background()
	const first, second = "b.corp.internal", "a.corp.internal"
	g.must(t, "internal_ca.create", m{"name": "home", "zones": []string{"corp.internal"}})
	for _, host := range []string{first, second} {
		g.must(t, "domains.add", m{"service": "shop/api", "name": host})
		g.must(t, "domains.use_internal_ca", m{"name": host})
	}
	mustExec(t, g.DB, `UPDATE site_certificates SET not_after = '2027-01-01T00:00:00.000Z' WHERE domain_id = (SELECT id FROM domains WHERE name = ?)`, first)
	serial := func(host string) string {
		c, _, err := g.ds.GetSiteCert(ctx, host)
		if err != nil {
			t.Fatal(err)
		}
		return c.SHA256
	}
	a, b := serial(first), serial(second)
	h := &Housekeeping{DB: g.DB, Run: g.reg.SystemInvoker(), SignBudget: time.Nanosecond,
		Now: func() time.Time { return time.Now().Add(61 * 24 * time.Hour) }}
	n, err := h.internalCADaily(ctx)
	if n != 1 || err == nil || !strings.Contains(err.Error(), "1 certificate") || serial(first) == a || serial(second) != b {
		t.Fatal("not one, the first to end:", n, err)
	}
	// Now the other one ends first.
	if n, err = h.internalCADaily(ctx); n != 1 || serial(second) == b {
		t.Fatal("the one left over was not first:", n, err)
	}
}

// A request the admin made after the daily list was read keeps its key, and a certificate
// that already ends with its authority is not signed again every day.
func TestInternalCALeavesAWaitingRequestAndAnEndingAuthority(t *testing.T) {
	g, _ := caRig(t)
	ctx := context.Background()
	const host = "wiki.corp.internal"
	g.must(t, "internal_ca.create", m{"name": "home", "zones": []string{"corp.internal"}})
	g.must(t, "domains.add", m{"service": "shop/api", "name": host})
	g.must(t, "domains.use_internal_ca", m{"name": host})
	later := time.Now().Add(61 * 24 * time.Hour)
	g.ds.Now = func() time.Time { return later }
	rows, err := g.ds.InternalRows(ctx, later.Add(30*24*time.Hour))
	if err != nil || len(rows) != 1 || !rows[0].Due {
		t.Fatalf("%+v %v", rows, err)
	}
	mustExec(t, g.DB, `UPDATE internal_ca SET not_after = (SELECT strftime('%Y-%m-%dT%H:%M:%SZ', not_after) FROM site_certificates)`)
	if rows, err = g.ds.InternalRows(ctx, later.Add(30*24*time.Hour)); err != nil || len(rows) != 1 || rows[0].Due {
		t.Fatalf("due although no later end is possible: %+v %v", rows, err)
	}
	g.must(t, "certificates.site_request", m{"name": host})
	_, err = g.reg.SystemInvoker().Invoke(ctx, "certificates.renew_internal", json.RawMessage(`{"name":"`+host+`"}`), actions.Options{})
	if err == nil || !strings.Contains(err.Error(), "waiting for its certificate") {
		t.Fatal("the request lost its key:", err)
	}
}
