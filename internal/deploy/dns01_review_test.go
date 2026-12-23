package deploy

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domaincheck"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
)

// The same value again is in use again: its row is new, so no sweep takes it.
func TestACheckMadeAgainIsNotSwept(t *testing.T) {
	x := wildRig(t)
	ctx := context.Background()
	if err := x.dns.PresentTXT(ctx, checkName, valueOne); err != nil {
		t.Fatal(err)
	}
	later := x.clock().Add(14 * time.Minute)
	x.dns.Now = func() time.Time { return later }
	if err := x.dns.PresentTXT(ctx, checkName, valueOne); err != nil {
		t.Fatal(err)
	}
	later = later.Add(2 * time.Minute)
	x.dns.SweepChallenges(ctx)
	if len(x.txt()) != 1 {
		t.Fatal("a record in use was swept")
	}
}

// The rows of a zone with a dead token do not stand in the way of the others.
func TestADeadZoneDoesNotBlockTheSweep(t *testing.T) {
	x := wildRig(t)
	ctx := context.Background()
	mustExec(t, x.st, `INSERT INTO dns_zones(name, cf_zone_id, cf_account_id, token, state, created_at, updated_at)
		VALUES ('dead.example', 'zdead', 'a', x'00', 'refused', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	mustExec(t, x.st, `INSERT INTO dns_records(zone_id, kind, type, name, content, state, created_at, updated_at)
		SELECT z.id, 'challenge', 'TXT', '_acme-challenge.dead.example', 'v' || n.value, 'creating', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z'
		FROM dns_zones z, json_each('[1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17,18,19,20,21,22]') n WHERE z.name = 'dead.example'`)
	if err := x.dns.PresentTXT(ctx, checkName, valueOne); err != nil {
		t.Fatal(err)
	}
	later := x.clock().Add(20 * time.Minute)
	x.dns.Now = func() time.Time { return later }
	x.dns.SweepChallenges(ctx)
	if len(x.txt()) != 0 {
		t.Fatalf("the record of the good zone stayed: %v", x.txt())
	}
}

// Moving a wildcard is as adding one: a person with a fresh second factor.
func TestMovingAWildcardIsGated(t *testing.T) {
	x := wildRig(t)
	mustExec(t, x.st, `UPDATE services SET container_port = 80`)
	in := DomainMoveIn{Name: "*.example.com", Service: "p/api"}
	if _, err := x.invoke(domAdmin, "domains.move", in); err == nil {
		t.Error("an API token moved a wildcard")
	}
	if _, err := x.invoke(x.user(false), "domains.move", in); err == nil {
		t.Error("moved without a fresh second factor")
	}
	x.must(x.user(true), "domains.move", in)
}

// A DNS check that failed before Let's Encrypt said anything neither counts towards a pause
// nor asks for one; an answer of Let's Encrypt still does.
func TestDNSFailuresDoNotCountTowardsThePause(t *testing.T) {
	x := wildRig(t)
	for i := range domainstore.FailureLimit + 3 {
		x.event("failed", "*.example.com", time.Duration(i)*time.Second, "", "")
	}
	if n := x.count(`SELECT count(*) FROM domains WHERE name = '*.example.com' AND cert_fail_times = '[]' AND cert_error_code = 'dns_failed'`); n != 1 {
		t.Error("a DNS failure was counted")
	}
	if n := x.count(`SELECT count(*) FROM jobs WHERE kind = ?`, domainstore.JobPause); n != 0 {
		t.Errorf("a pause was asked for: %d", n)
	}
	x.event("failed", "*.example.com", time.Minute, pConn, "x")
	if n := x.count(`SELECT count(*) FROM domains WHERE name = '*.example.com' AND cert_fail_times <> '[]'`); n != 1 {
		t.Error("an answer of Let's Encrypt was not counted")
	}
}

// An order makes its own record and nothing else: left-overs are the daily sweep's.
func TestACheckDoesNotSweepFirst(t *testing.T) {
	x := wildRig(t)
	ctx := context.Background()
	if err := x.dns.PresentTXT(ctx, checkName, valueOne); err != nil {
		t.Fatal(err)
	}
	later := x.clock().Add(20 * time.Minute)
	x.dns.Now = func() time.Time { return later }
	if err := x.dns.PresentTXT(ctx, checkName, valueTwo); err != nil {
		t.Fatal(err)
	}
	if len(x.txt()) != 2 {
		t.Fatalf("the order removed a left-over record first: %v", x.txt())
	}
}

// A wildcard does not turn automatic on a zone whose token is refused.
func TestNoAutomaticWildcardOnARefusedZone(t *testing.T) {
	x := wildRig(t)
	mustExec(t, x.st, `UPDATE domains SET cert_source = 'upload' WHERE name = '*.example.com'`)
	mustExec(t, x.st, `UPDATE dns_zones SET state = 'refused'`)
	err := x.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
		return x.ds.SwitchToAutomaticTx(context.Background(), tx, "*.example.com", true)
	})
	if !errors.Is(err, domainstore.ErrNoZone) {
		t.Fatalf("%v", err)
	}
}

// Plan 0041: domains.dns_set gets a certificate by DNS check for an exact name of an app on
// this server; for another server it is refused until the hub can make its records.
func TestDNSCheckIsOpenForThisServerOnly(t *testing.T) {
	if !dns01Allowed("") || dns01Allowed("web1") {
		t.Fatal("this server only")
	}
	x := wildRig(t)
	x.add("shop.example.com")
	mustExec(t, x.st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('web1', 'pending', 'x', 'x')`)
	x.chk.set(func(_ context.Context, in domaincheck.Input) (domaincheck.Result, error) {
		return domaincheck.Result{Name: in.Name, Addrs: []domaincheck.AddrResult{{Verdict: domaincheck.VerdictCloudflare}}}, nil
	})
	out := x.must(x.user(true), "domains.dns_set", DNSSetIn{Name: "shop.example.com", Proxied: true}).(DomainChangeOut)
	d, err := x.ds.Get(context.Background(), "shop.example.com")
	if err != nil || d.Challenge != "dns" || !out.Applied {
		t.Fatalf("%+v %v %+v", d, err, out)
	}
	mustExec(t, x.st, `INSERT INTO projects(id, name, server_name, created_at) VALUES (9, 'far', 'web1', 'x')`)
	addServiceTo(t, x.st, 9, "app")
	mustExec(t, x.st, `INSERT INTO domains(name, kind, service_id, cert_source, created_at) SELECT 'far.example.com', 'app', id, 'acme', 'x' FROM services WHERE project_id = 9`)
	if _, err := x.invoke(x.user(true), "domains.dns_set", DNSSetIn{Name: "far.example.com", Proxied: true, DNS01: true}); err == nil || !strings.Contains(err.Error(), "not available yet") {
		t.Fatal(err)
	}
}
