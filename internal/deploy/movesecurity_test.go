package deploy

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// missing is an agent without one ability.
type missing string

func (c missing) Check(_ context.Context, _ Server, caps ...string) error {
	if slices.Contains(caps, string(c)) {
		return ErrAgentTooOld
	}
	return nil
}

// The server an app goes to is asked for what each of its names needs: moving and going back
// judge with the same rule.
func TestMoveAsksTheAgentForWhatEachNameNeeds(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	m.zone(t)
	for _, c := range []struct{ set, cap string }{
		{"", agent.CapProxy}, {"zone_id = 1, challenge = 'dns'", agent.CapDNS01}, {"proxied = 1", agent.CapDNS01}, {"via = 'tunnel'", agent.CapTunnel},
	} {
		mustExec(t, m.st, `DELETE FROM domains`)
		m.domain(t, "shop.example.com", m.old, c.set)
		d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st, Gate: missing(c.cap)}}
		names, _, err := d.judgeDomains(ctx, m.st.R, m.old, "", "web2", false)
		if err != nil {
			t.Fatal(err)
		}
		if why := d.siteGate(ctx, "web2", names); !strings.Contains(why, "shop.example.com") || !strings.Contains(why, c.cap) {
			t.Fatal(c.set, c.cap, why)
		}
		d.Gate = missing("something/9")
		if why := d.siteGate(ctx, "web2", names); why != "" {
			t.Fatal(c.set, why)
		}
	}
}

// A list that the proxy refused is not applied: no record may point there.
func TestMoveTakesARefusedRouteListForAFailure(t *testing.T) {
	g := newDomRig(t)
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: g.st, Routes: g.routes}}
	if err := d.moveDNS().serve(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	g.px.configErr = func(agentops.ApplyArgs) string { return "Caddy refused the configuration" }
	g.routes.lastHash = "" // send it again
	if err := d.moveDNS().serve(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "did not take the new list") {
		t.Fatal(err)
	}
}

// Going back while a look still waits for the new server: the look finds the app gone and
// leaves the list that going back wrote.
func TestMoveALateLookLeavesTheWayBackAlone(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	m.domain(t, "shop.example.com", m.old, "")
	m.switched(t)
	mustExec(t, m.st, `UPDATE app_moves SET finished_at = ?, choices_json = json_set(choices_json, '$.unpointed', json('["shop.example.com"]'))`,
		jobs.FormatTime(time.Now()))
	turn := func() { mustExec(t, m.st, `UPDATE app_moves SET state = 'returning'`) }
	for _, during := range []string{"the wait for the server", "the change of the record"} {
		mustExec(t, m.st, `UPDATE app_moves SET state = 'switched'`)
		pointed := 0
		x := moveDNS{
			serve: func(context.Context, string) error {
				if during == "the wait for the server" {
					turn()
				}
				return nil
			},
			point: func(context.Context, string, string) (bool, error) {
				pointed++
				turn()
				return true, nil
			},
			managed: func(context.Context, string) bool { return true },
		}
		if err := pointMoved(ctx, m.st, x); err != nil {
			t.Fatal(err)
		}
		if during == "the wait for the server" && pointed != 0 {
			t.Fatal("a record was changed for a move that turned round")
		}
		var list string
		if err := m.st.R.QueryRow(`SELECT json_extract(choices_json, '$.unpointed') FROM app_moves`).Scan(&list); err != nil || list != `["shop.example.com"]` {
			t.Fatal(during, list, err)
		}
	}
}

// What a server says it does not hold is forgotten also while its name is only arriving, and
// nothing is handed to a server that holds none.
func TestMoveNeedsTheCertificateStillHeld(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	const host = "wiki.corp.internal"
	m.domain(t, host, m.old, "cert_source = 'upload'")
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(d).Format(domainstore.TimeLayout) }
	mustExec(t, m.st, `UPDATE servers SET enrolled_at = ?`, at(-2*time.Hour))
	mustExec(t, m.st, `INSERT INTO site_certificates(domain_id, server_name, source, state, chain_pem, sha256, not_after, requested_at, installed_at)
		SELECT id, 'web2', 'own', 'installed', 'c', 's', ?, 'x', ? FROM domains`, at(time.Hour), at(-time.Hour))
	open := m.opened(t)
	if err := (&domainstore.Store{DB: m.st, Now: time.Now}).LoseSiteCert(ctx, "web2", host); err != nil {
		t.Fatal(err)
	}
	if err := certsHeld(ctx, m.st.R, open.from, "web2"); err == nil || !strings.Contains(err.Error(), "does not hold the certificate of "+host) {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE app_moves SET state = 'running'`)
	err := m.st.WriteTx(ctx, func(tx *sql.Tx) error {
		return m.runner.moveCommit(ctx, tx, DataDeploy{Job: m.jobOf(t), Service: open.to, Snapshot: Snapshot{Move: open.id}})
	})
	if err == nil || !strings.Contains(err.Error(), "does not hold the certificate") {
		t.Fatal("handed over:", err)
	}
}

// While a move is open the target may prove an arriving name too, so a name added under it is
// asked about for that server.
func TestMoveNamesAreTrustedForTheTarget(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	m.zone(t)
	m.domain(t, "shop.example.com", m.old, "zone_id = 1, challenge = 'dns'")
	m.opened(t)
	on := func(list []domainstore.NameOn) (servers []string) {
		for _, n := range list {
			servers = append(servers, n.Server+":"+n.Name+":"+strconv.FormatBool(n.DNS))
		}
		slices.Sort(servers)
		return servers
	}
	trust, err := domainstore.TrustByServer(ctx, m.st.R)
	if err != nil || !slices.Equal(on(trust), []string{":shop.example.com:true", "web2:shop.example.com:true"}) {
		t.Fatal(on(trust), err)
	}
	plain, err := domainstore.NamesByServer(ctx, m.st.R)
	if err != nil || !slices.Equal(on(plain), []string{":shop.example.com:true"}) {
		t.Fatal(on(plain), err)
	}
	err = m.st.WriteTx(ctx, func(tx *sql.Tx) error { return checkTrustTx(ctx, tx, "pay.shop.example.com", "", false, nil, nil) })
	var ue *actions.UserError
	if !errors.As(err, &ue) || ue.Code != "names_covered" {
		t.Fatal(err)
	}
}

// The smaller ones: no record of ServerDock's is nothing to change, a name whose record still
// has to follow is not given to another app, and the list of accepted names has a limit.
func TestMoveNamesSmallRules(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	m.domain(t, "shop.example.com", m.old, "")
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st, DNS: &DNS{DB: m.st}}}
	if managed, err := d.moveDNS().point(ctx, "shop.example.com", "web2"); managed || err != nil {
		t.Fatal(managed, err)
	}
	m.switched(t)
	if err := movedUnpointed(ctx, m.st.R, "shop.example.com"); err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE app_moves SET choices_json = json_set(choices_json, '$.unpointed', json('["shop.example.com"]'))`)
	if err := movedUnpointed(ctx, m.st.R, "shop.example.com"); err == nil {
		t.Fatal("may be given away")
	}
	many := make([]string, domains.MaxTotal+1)
	for _, v := range []actions.Validator{MoveIn{Service: "p/web", Server: "web2", AcceptNames: many}, GoBackIn{Service: "p/web", AcceptNames: many}} {
		if err := v.Validate(); err == nil || !strings.Contains(err.Error(), "accept_names") {
			t.Fatal(err)
		}
	}
}

// While an app goes back, the server that only showed its page goes on doing so with its
// certificate: the name is leaving, not arriving.
func TestMoveWayBackKeepsAServedNameServed(t *testing.T) {
	m := newMoveRig(t)
	m.domain(t, "shop.example.com", m.old, "")
	m.switched(t)
	mustExec(t, m.st, `UPDATE app_moves SET finished_at = ?`, jobs.FormatTime(time.Now()))
	mustExec(t, m.st, `UPDATE app_moves SET state = 'returning'`)
	m.want(t, "returning, DNS not changed yet", "web2:app shop.example.com, local:page shop.example.com+order")
	mustExec(t, m.st, `UPDATE app_moves SET choices_json = json_set(choices_json, '$.left', json('["shop.example.com"]'))`)
	m.want(t, "returning, DNS had changed", "web2:app shop.example.com, local:page shop.example.com")
}

// A name seen at its new address has the pause of its certificate orders ended, and its
// server is told again. With nothing open, a sync asks for nothing.
func TestMovedNameSeenEndsItsPause(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	m.domain(t, "shop.example.com", m.old, "")
	m.switched(t)
	mustExec(t, m.st, `UPDATE app_moves SET finished_at = ?`, jobs.FormatTime(time.Now().Add(-time.Hour)))
	var served, retried []string
	x := moveDNS{
		serve:   func(_ context.Context, s string) error { served = append(served, s); return nil },
		managed: func(context.Context, string) bool { return false },
		seen:    func(context.Context, string, string) bool { return true },
		retry:   func(_ context.Context, name string) bool { retried = append(retried, name); return true },
	}
	if err := pointMoved(ctx, m.st, x); err != nil {
		t.Fatal(err)
	}
	slices.Sort(served)
	if !slices.Equal(retried, []string{"shop.example.com"}) || !slices.Equal(served, []string{"", "web2", "web2"}) {
		t.Fatal(retried, served)
	}
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st}}
	d.afterMoveSync(ctx) // no routes and no DNS: it must not get that far
}
