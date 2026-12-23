package deploy

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare/cftest"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

const (
	zoneToken  = "zone-token-bbbbbbbbbbbbbbbbbbbbbbbb9876"
	otherToken = "zone-token-cccccccccccccccccccccccc5432"
)

// dnsRig is the domain rig with the DNS side on a fake Cloudflare.
type dnsRig struct {
	*domRig
	cf   *cftest.Server
	dns  *DNS
	logs *bytes.Buffer

	mu       sync.Mutex
	raised   []alerts.Alert
	resolved []string
}

func newDNSRig(t *testing.T) *dnsRig {
	t.Helper()
	g := newDomRig(t)
	x := &dnsRig{domRig: g, cf: cftest.New(t), logs: &bytes.Buffer{}}
	x.cf.AddZone(cftest.Zone{ID: "z1", Name: "example.com"})
	x.cf.AddZone(cftest.Zone{ID: "z2", Name: "example.org"})
	x.cf.SetToken(zoneToken, cftest.Token{Zones: []string{"z1"}})
	log := slog.New(slog.NewTextHandler(x.logs, nil))
	box, err := secretbox.New(bytes.Repeat([]byte{3}, 32))
	if err != nil {
		t.Fatal(err)
	}
	x.dns = &DNS{DB: g.st, Box: box, Log: log, Now: g.clock, API: x.cf.API(), Install: "1a2b3c4d5e6f7a8b",
		Notice:  func(a alerts.Alert) { x.mu.Lock(); x.raised = append(x.raised, a); x.mu.Unlock() },
		Resolve: func(k string) { x.mu.Lock(); x.resolved = append(x.resolved, k); x.mu.Unlock() }}
	al, err := audit.New(g.st, log)
	if err != nil {
		t.Fatal(err)
	}
	g.reg = actions.New(al, log, actions.WithClock(g.clock))
	RegisterServiceActions(g.reg, ServiceDeps{DB: g.st, Routes: g.routes, DomainStore: g.ds, DNS: x.dns, Now: g.clock, Log: log, Check: g.chk})
	return x
}

func (x *dnsRig) set(zone, token string) (ZoneSetOut, error) {
	out, err := x.invoke(x.user(true), "dns.zone_set", ZoneSetIn{Zone: zone, Token: token})
	o, _ := out.(ZoneSetOut)
	return o, err
}

func (x *dnsRig) count(q string, args ...any) (n int) {
	x.t.Helper()
	if err := x.st.R.QueryRow(q, args...).Scan(&n); err != nil {
		x.t.Fatal(err)
	}
	return n
}

func (x *dnsRig) alerted(kind string) (n int) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, a := range x.raised {
		if a.Kind == kind {
			n++
		}
	}
	return n
}

// leaks fails when text shows a token or Cloudflare's words.
func leaks(t *testing.T, what, text string) {
	t.Helper()
	for _, s := range []string{zoneToken, otherToken, cftest.Message} {
		if strings.Contains(text, s) {
			t.Errorf("%s shows %q: %s", what, s, text)
		}
	}
}

func TestZoneSetStoresASealedToken(t *testing.T) {
	x := newDNSRig(t)
	x.cf.SetToken(zoneToken, cftest.Token{Zones: []string{"z1"}, ExpiresOn: "2027-06-01T00:00:00Z"})
	out, err := x.set("Example.COM.", zoneToken)
	if err != nil {
		t.Fatal(err)
	}
	z := out.Zone
	if z.Zone != "example.com" || z.State != "ok" || !z.TokenSet || z.TokenHint != "9876" || z.SSLMode != "strict" || z.TokenExpiresAt != "2027-06-01T00:00:00Z" || len(out.Warnings) != 0 {
		t.Fatalf("%+v %v", z, out.Warnings)
	}
	if n := len(x.cf.Records("z1")); n != 0 {
		t.Errorf("%d records left by the check", n)
	}
	var ct []byte
	if err := x.st.R.QueryRow(`SELECT token FROM dns_zones`).Scan(&ct); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ct, []byte(zoneToken)) {
		t.Error("the token is stored as it is")
	}
	list := x.must(x.user(false), "dns.zones_list", actions.None{})
	for what, v := range map[string]any{"the answer": out, "the list": list} {
		b, _ := json.Marshal(v)
		leaks(t, what, string(b))
	}
	leaks(t, "the log", x.logs.String())
	var audited string
	if err := x.st.R.QueryRow(`SELECT group_concat(args_json || target || error) FROM audit_log WHERE action = 'dns.zone_set'`).Scan(&audited); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(audited, "Example.COM.") {
		t.Error("the change is not in the audit log:", audited)
	}
	leaks(t, "the audit log", audited)
	leaks(t, "a formatted input", fmt.Sprintf("%v %+v %#v", ZoneSetIn{Token: zoneToken}, ZoneSetIn{Token: zoneToken}, &ZoneSetIn{Token: zoneToken}))
}

func TestZoneSetWarnsAboutTheCheckRecordAndTheSettings(t *testing.T) {
	x := newDNSRig(t)
	x.cf.SetToken(zoneToken, cftest.Token{Zones: []string{"z1"}, NoSettings: true, AccountOwned: true})
	x.cf.Fail(cftest.Failure{Method: "DELETE", Status: 500})
	out, err := x.set("example.com", zoneToken)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(out.Warnings, "\n")
	left := x.cf.Records("z1")
	if len(left) != 1 || !strings.Contains(all, left[0].Name) || !strings.HasPrefix(left[0].Name, "_serverdock-check-") {
		t.Errorf("the record left is not named: %v %v", left, out.Warnings)
	}
	if !strings.HasPrefix(left[0].Comment, "serverdock:1a2b3c4d ") {
		t.Error(left[0].Comment)
	}
	for _, w := range []string{"SSL mode not checked", "no end date"} {
		if !strings.Contains(all, w) {
			t.Errorf("no warning %q: %v", w, out.Warnings)
		}
	}
	if out.Zone.State != "ok" || out.Zone.SSLMode != "" {
		t.Errorf("%+v", out.Zone)
	}
}

func TestZoneSetRefusalsStoreNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func(x *dnsRig)
		zone  string
		want  string
	}{
		"unknown token": {func(x *dnsRig) { x.cf.Revoke(zoneToken) }, "example.com", "refused the token"},
		"another zone":  {nil, "example.org", "cannot see a zone named example.org"},
		"pending zone": {func(x *dnsRig) {
			x.cf.AddZone(cftest.Zone{ID: "z3", Name: "example.net", Status: "pending"})
			x.cf.SetToken(zoneToken, cftest.Token{Zones: []string{"z3"}})
		}, "example.net", "not active"},
		"two zones": {func(x *dnsRig) { x.cf.SetToken(zoneToken, cftest.Token{Zones: []string{"z1", "z2"}}) }, "example.com",
			"This token can see 2 zones. Make one for example.com only. ServerDock cannot check for further rights it may have."},
		"no edit right":          {func(x *dnsRig) { x.cf.SetToken(zoneToken, cftest.Token{Zones: []string{"z1"}, NoDNSEdit: true}) }, "example.com", "cannot write records"},
		"api down":               {func(x *dnsRig) { x.cf.Fail(cftest.Failure{Status: 503}) }, "example.com", "did not answer"},
		"test record unanswered": {func(x *dnsRig) { x.cf.Fail(cftest.Failure{Method: "POST", Status: 502}) }, "example.com", "_serverdock-check-"},
		"held": {func(x *dnsRig) {
			mustExec(x.t, x.st, `INSERT INTO meta(key, value) VALUES ('cloudflare_hold', 'x')`)
		}, "example.com", "restored from a backup"},
	} {
		t.Run(name, func(t *testing.T) {
			x := newDNSRig(t)
			if tc.setup != nil {
				tc.setup(x)
			}
			_, err := x.set(tc.zone, zoneToken)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			leaks(t, "the error", err.Error())
			if n := x.count(`SELECT count(*) FROM dns_zones`); n != 0 {
				t.Error("something was stored")
			}
			if len(x.cf.Records("z1")) != 0 {
				t.Error("a record was left")
			}
			if name == "held" && len(x.cf.Log()) != 0 {
				t.Error("a call was made under the hold:", x.cf.Log())
			}
		})
	}
	x := newDNSRig(t)
	for _, in := range []ZoneSetIn{{Zone: "example.com", Token: "short"}, {Zone: "example.com", Token: zoneToken + "\n"}, {Zone: "*.example.com", Token: zoneToken}, {Zone: zoneToken, Token: zoneToken}} {
		_, err := x.invoke(x.user(true), "dns.zone_set", in)
		if !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("%s: %v", in.Zone, err)
		}
		if err != nil && strings.Contains(err.Error(), zoneToken) {
			t.Error("the error echoes the input:", err)
		}
	}
	if len(x.cf.Log()) != 0 {
		t.Error("a bad input reached Cloudflare")
	}
}

func TestZonePermissions(t *testing.T) {
	x := newDNSRig(t)
	member := actions.UserSessionActor("2", "s", actions.RoleMember, actions.ScopeWrite, x.clock().Add(time.Hour))
	for name, in := range map[string]any{"dns.zone_set": ZoneSetIn{Zone: "example.com", Token: zoneToken}, "dns.zone_remove": ZoneRemoveIn{Zone: "example.com"}, "dns.confirm_machine": ConfirmMachineIn{}} {
		for who, a := range map[string]actions.Actor{"admin token": domAdmin, "mcp": domMCP, "member": member, "no fresh 2FA": x.user(false)} {
			if _, err := x.invoke(a, name, in); !errors.Is(err, actions.ErrDenied) {
				t.Errorf("%s by %s: %v", name, who, err)
			}
		}
	}
	for who, a := range map[string]actions.Actor{"admin token": domAdmin, "session": x.user(false)} {
		if _, err := x.invoke(a, "dns.zones_list", actions.None{}); err != nil {
			t.Errorf("dns.zones_list by %s: %v", who, err)
		}
	}
	for who, a := range map[string]actions.Actor{"write token": domWrite, "member": member, "mcp": domMCP} {
		if _, err := x.invoke(a, "dns.zones_list", actions.None{}); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("dns.zones_list by %s: %v", who, err)
		}
	}
}

func TestZoneStateFollowsTheCallsAndAlertsOnce(t *testing.T) {
	x := newDNSRig(t)
	ctx := context.Background()
	if _, err := x.set("example.com", zoneToken); err != nil {
		t.Fatal(err)
	}
	read := func() (domainstore.Zone, error) {
		z, ok, err := x.dns.ZoneFor(ctx, "*.apps.example.com")
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		c, err := x.dns.Client(z)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Records(ctx, z.CFZoneID, cloudflare.RecordFilter{})
		z, _, _ = x.dns.ZoneFor(ctx, "example.com")
		return z, err
	}
	x.cf.Fail(cftest.Failure{Status: 500})
	if z, err := read(); err == nil || z.State != "unreachable" {
		t.Fatal(z.State, err)
	}
	x.cf.Heal()
	x.cf.Revoke(zoneToken)
	for range 3 {
		if z, err := read(); !errors.Is(err, cloudflare.ErrRefused) || z.State != "refused" {
			t.Fatal(z.State, err)
		}
	}
	if n := x.alerted(alerts.KindDNSTokenFailed); n != 1 {
		t.Errorf("%d alerts", n)
	}
	// The daily run says it again, so the alert does not age away.
	if err := x.dns.DailyAlerts(ctx); err != nil {
		t.Fatal(err)
	}
	if n := x.alerted(alerts.KindDNSTokenFailed); n != 2 {
		t.Errorf("%d alerts", n)
	}
	x.cf.SetToken(otherToken, cftest.Token{Zones: []string{"z1"}})
	x.resolved = nil
	out, err := x.set("example.com", otherToken)
	if err != nil || out.Zone.State != "ok" || out.Zone.TokenHint != "5432" {
		t.Fatal(out.Zone, err)
	}
	if x.count(`SELECT count(*) FROM dns_zones`) != 1 || !strings.Contains(strings.Join(x.resolved, " "), alerts.DNSTokenFailedKey("example.com")) {
		t.Error("not replaced, or the alert stays:", x.resolved)
	}
	// A token removed by admin reset.
	mustExec(t, x.st, `UPDATE dns_zones SET token = NULL, state = 'refused'`)
	z, _, _ := x.dns.ZoneFor(ctx, "example.com")
	if _, err := x.dns.Client(z); !errors.Is(err, actions.ErrConflict) {
		t.Error(err)
	}
	list := x.must(x.user(false), "dns.zones_list", actions.None{}).(ZonesOut)
	if list.Zones[0].TokenSet || !strings.Contains(list.Zones[0].StateDetail, "admin reset") {
		t.Errorf("%+v", list.Zones[0])
	}
}

func TestATokenCloseToItsEndAlerts(t *testing.T) {
	x := newDNSRig(t)
	x.cf.SetToken(zoneToken, cftest.Token{Zones: []string{"z1"}, ExpiresOn: x.clock().Add(20 * 24 * time.Hour).Format(time.RFC3339)})
	if _, err := x.set("example.com", zoneToken); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := x.dns.DailyAlerts(ctx); err != nil || x.alerted(alerts.KindDNSTokenFailed) != 0 {
		t.Fatal("too early", err)
	}
	x.advance(7 * 24 * time.Hour)
	if err := x.dns.DailyAlerts(ctx); err != nil || x.alerted(alerts.KindDNSTokenFailed) != 1 {
		t.Fatal("no alert", err)
	}
}

// zoneDomain puts an app domain of web into the zone.
func (x *dnsRig) zoneDomain(name, challenge string, extra string) {
	x.t.Helper()
	mustExec(x.t, x.st, `INSERT INTO domains(name, kind, service_id, created_at, zone_id, challenge) VALUES (?, 'app', ?, 'x', (SELECT id FROM dns_zones), ?)`, name, x.svc, challenge)
	if extra != "" {
		mustExec(x.t, x.st, `UPDATE domains SET `+extra+` WHERE name = ?`, name)
	}
}

func TestANewTokenResumesTheZonesDNSNames(t *testing.T) {
	x := newDNSRig(t)
	if _, err := x.set("example.com", zoneToken); err != nil {
		t.Fatal(err)
	}
	paused := `acme_paused = 1, paused_until = '2030-01-01T00:00:00.000Z'`
	x.zoneDomain("a.example.com", "dns", paused)
	x.zoneDomain("le.example.com", "dns", paused+`, acme_le_paused = 1`)
	x.zoneDomain("h.example.com", "http", paused)
	before := x.applyCount()
	out, err := x.set("example.com", zoneToken)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(out.Resumed) != "[a.example.com]" {
		t.Fatal(out.Resumed)
	}
	if n := x.count(`SELECT count(*) FROM domains WHERE acme_paused = 1`); n != 2 {
		t.Error("paused:", n)
	}
	if x.applyCount()-before > 1 {
		t.Error("more than one load:", x.applyCount()-before)
	}
}

func TestZoneRemove(t *testing.T) {
	x := newDNSRig(t)
	if _, err := x.set("example.com", zoneToken); err != nil {
		t.Fatal(err)
	}
	remove := func(forget bool) (ZoneRemoveOut, error) {
		out, err := x.invoke(x.user(true), "dns.zone_remove", ZoneRemoveIn{Zone: "example.com", ForgetRecords: forget})
		o, _ := out.(ZoneRemoveOut)
		return o, err
	}
	x.zoneDomain("a.example.com", "dns", "")
	if _, err := remove(true); err == nil || !strings.Contains(err.Error(), "a.example.com") {
		t.Fatal("a zone in use for DNS checks:", err)
	}
	mustExec(t, x.st, `UPDATE domains SET challenge = 'http'`)
	mustExec(t, x.st, `INSERT INTO dns_records(zone_id, kind, cf_record_id, type, name, content, state, created_at, updated_at)
		SELECT id, 'address', 'r1', 'A', 'a.example.com', '93.184.216.34', 'ok', 'x', 'x' FROM dns_zones`)
	if _, err := remove(false); err == nil || !strings.Contains(err.Error(), "A a.example.com") || !strings.Contains(err.Error(), "forget_records") {
		t.Fatal("a zone with records:", err)
	}
	calls := len(x.cf.Log())
	out, err := remove(true)
	if err != nil || len(out.Left) != 1 || out.Left[0].Name != "a.example.com" {
		t.Fatal(out, err)
	}
	if x.count(`SELECT (SELECT count(*) FROM dns_zones) + (SELECT count(*) FROM dns_records) + (SELECT count(*) FROM domains WHERE zone_id IS NOT NULL)`) != 0 {
		t.Error("rows stay")
	}
	if len(x.cf.Log()) != calls {
		t.Error("removing a zone called Cloudflare")
	}
	if _, err := remove(false); !errors.Is(err, actions.ErrNotFound) {
		t.Error(err)
	}
}

func TestEveryWriteIsRefusedUnderTheHold(t *testing.T) {
	x := newDNSRig(t)
	ctx := context.Background()
	if _, err := x.set("example.com", zoneToken); err != nil {
		t.Fatal(err)
	}
	mustExec(t, x.st, `INSERT INTO meta(key, value) VALUES ('cloudflare_hold', '2026-12-01T00:00:00.000Z')`)
	z, _, _ := x.dns.ZoneFor(ctx, "example.com")
	c, err := x.dns.Client(z)
	if err != nil {
		t.Fatal(err)
	}
	writes := x.cf.Writes()
	spec := cloudflare.RecordSpec{Type: "A", Name: "a.example.com", Content: "93.184.216.34"}
	_, e1 := c.CreateRecord(ctx, z.CFZoneID, spec)
	_, e2 := c.UpdateRecord(ctx, z.CFZoneID, "r", spec)
	e3 := c.DeleteRecord(ctx, z.CFZoneID, "r")
	_, e4 := c.Batch(ctx, z.CFZoneID, []string{"r"}, nil)
	_, e5 := c.CreateTunnel(ctx, "acc1", "n", "s")
	e6 := c.DeleteTunnel(ctx, "acc1", "t")
	_, e7 := x.set("example.com", zoneToken)
	for i, err := range []error{e1, e2, e3, e4, e5, e6, e7} {
		if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "restored from a backup") {
			t.Errorf("write %d: %v", i, err)
		}
	}
	if x.cf.Writes() != writes {
		t.Error("a write reached Cloudflare")
	}
	if _, err := c.Records(ctx, z.CFZoneID, cloudflare.RecordFilter{}); err != nil {
		t.Error("reads work:", err)
	}
	if z, _, _ := x.dns.ZoneFor(ctx, "example.com"); z.State != "ok" {
		t.Error("a refused write changed the zone's state:", z.State)
	}
}

func TestConfirmingTheMachineEndsTheHold(t *testing.T) {
	x := newDNSRig(t)
	ctx := context.Background()
	confirm := func(v4, v6 string) (ConfirmMachineOut, error) {
		out, err := x.invoke(x.user(true), "dns.confirm_machine", ConfirmMachineIn{IPv4: v4, IPv6: v6})
		o, _ := out.(ConfirmMachineOut)
		return o, err
	}
	if _, err := confirm("93.184.216.34", ""); !errors.Is(err, actions.ErrConflict) {
		t.Fatal("without a hold:", err)
	}
	if _, err := x.set("example.com", zoneToken); err != nil {
		t.Fatal(err)
	}
	mustExec(t, x.st, `INSERT INTO meta(key, value) VALUES ('cloudflare_hold', '2026-12-01T00:00:00.000Z')`)
	mustExec(t, x.st, `INSERT INTO dns_records(zone_id, kind, cf_record_id, type, name, content, state, created_at, updated_at)
		SELECT id, 'address', 'r1', 'A', 'gone.example.com', '93.184.216.34', 'delete_pending', 'x', 'x' FROM dns_zones`)
	list := x.must(x.user(false), "dns.zones_list", actions.None{}).(ZonesOut)
	if list.Hold == nil || len(list.Hold.PendingDeletions) != 1 || list.Hold.PendingDeletions[0].Name != "gone.example.com" {
		t.Fatalf("%+v", list.Hold)
	}
	for _, bad := range [][2]string{{"10.0.0.1", ""}, {"127.0.0.1", ""}, {"169.254.169.254", ""}, {"100.64.0.1", ""}, {"2606:4700::1111", ""}, {"", "fd00::1"}, {"", "::1"}, {"", "1.1.1.1"}, {"", "::ffff:1.1.1.1"}, {"host.example", ""}} {
		if _, err := confirm(bad[0], bad[1]); !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("%v: %v", bad, err)
		}
	}
	if held, _ := x.dns.Held(ctx); !held {
		t.Fatal("a refused confirmation ended the hold")
	}
	out, err := confirm(" 93.184.216.34 ", "2606:4700:0:0:0:0:0:1111")
	if err != nil || out.IPv4 != "93.184.216.34" || out.IPv6 != "2606:4700::1111" || len(out.PendingDeletions) != 1 {
		t.Fatal(out, err)
	}
	if held, _ := x.dns.Held(ctx); held {
		t.Error("still held")
	}
	list = x.must(x.user(false), "dns.zones_list", actions.None{}).(ZonesOut)
	if list.Hold != nil || list.Address.IPv4 != "93.184.216.34" || list.Address.IPv6 != "2606:4700::1111" {
		t.Errorf("%+v", list)
	}
}

func TestAHoldWithNothingToProtectEndsAtStart(t *testing.T) {
	x := newDNSRig(t)
	ctx := context.Background()
	hold := func() {
		if err := x.st.WriteTx(ctx, func(tx *sql.Tx) error { return domainstore.SetHoldTx(ctx, tx, x.clock()) }); err != nil {
			t.Fatal(err)
		}
	}
	hold()
	if err := x.dns.AtStart(ctx); err != nil {
		t.Fatal(err)
	}
	if held, _ := x.dns.Held(ctx); held || x.alerted(alerts.KindDNSRestoreHold) != 0 {
		t.Fatal("an empty database stays held")
	}
	for name, row := range map[string]string{
		"a zone":   `INSERT INTO dns_zones(name, cf_zone_id, cf_account_id, state, created_at, updated_at) VALUES ('example.com', 'z1', 'acc1', 'refused', 'x', 'x')`,
		"a tunnel": `INSERT INTO tunnels(cf_account_id, cf_tunnel_id, name, state, created_at, updated_at) VALUES ('acc1', 't1', 'n', 'lost', 'x', 'x')`,
	} {
		mustExec(t, x.st, row)
		hold()
		before := x.alerted(alerts.KindDNSRestoreHold)
		if err := x.dns.AtStart(ctx); err != nil {
			t.Fatal(err)
		}
		if held, _ := x.dns.Held(ctx); !held || x.alerted(alerts.KindDNSRestoreHold) != before+1 {
			t.Error(name, "does not keep the hold")
		}
		mustExec(t, x.st, `DELETE FROM dns_zones`)
		mustExec(t, x.st, `DELETE FROM tunnels`)
	}
	var none *DNS
	if held, err := none.Held(ctx); held || err != nil || none.RefuseUnderHold(ctx) != nil || none.DailyAlerts(ctx) != nil {
		t.Error("a nil DNS holds something")
	}
}
