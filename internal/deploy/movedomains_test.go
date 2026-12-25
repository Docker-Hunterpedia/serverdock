package deploy

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

func (m *moveRig) domain(t *testing.T, name string, service int64, set string) {
	t.Helper()
	mustExec(t, m.st, `INSERT INTO domains(name, kind, service_id, created_at) VALUES (?, 'app', ?, 'x')`, name, service)
	if set != "" {
		mustExec(t, m.st, `UPDATE domains SET `+set+` WHERE name = ?`, name)
	}
}

func (m *moveRig) zone(t *testing.T) {
	t.Helper()
	mustExec(t, m.st, `INSERT INTO dns_zones(id, name, cf_zone_id, cf_account_id, token, state, created_at, updated_at) VALUES (1, 'example.com', 'z', 'a', x'00', 'ok', 'x', 'x')`)
	mustExec(t, m.st, `INSERT INTO server_addresses(server_name, ipv4, updated_at) VALUES (NULL, '203.0.113.7', 'x'), ('web2', '198.51.100.4', 'x')`)
}

// answers is what each server does with each name: "app" for the server whose app has it,
// "page" for one that only shows the maintenance page, with "+order" when it may order.
func (m *moveRig) answers(t *testing.T) string {
	t.Helper()
	var out []string
	for _, server := range []string{"", "web2"} {
		p := domainPart{source: map[string]string{}}
		if err := (&Routes{db: m.st, server: server}).moveNames(context.Background(), &p); err != nil {
			t.Fatal(err)
		}
		at := server
		if at == "" {
			at = "local"
		}
		for _, s := range p.specs {
			var here bool
			if err := m.st.R.QueryRow(`SELECT EXISTS (SELECT 1 FROM domains d JOIN services v ON v.id = d.service_id JOIN projects p ON p.id = v.project_id
				WHERE d.name = ? AND ifnull(p.server_name, '') = ?)`, s.Host, server).Scan(&here); err != nil {
				t.Fatal(err)
			}
			if here {
				t.Fatalf("%s has both the app and a page for %s", at, s.Host)
			}
			e := at + ":page " + s.Host
			if !s.Paused {
				e += "+order"
			}
			out = append(out, e)
		}
	}
	var owner string
	if err := m.st.R.QueryRow(`SELECT group_concat(ifnull(p.server_name, 'local') || ':app ' || d.name, ', ') FROM domains d
		JOIN services v ON v.id = d.service_id JOIN projects p ON p.id = v.project_id`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	return strings.Join(append([]string{owner}, out...), ", ")
}

func (m *moveRig) want(t *testing.T, step, want string) {
	t.Helper()
	if got := m.answers(t); got != want {
		t.Errorf("%s:\n got %s\nwant %s", step, got, want)
	}
}

// Before the switch the new server has the page and the old one the app; after it the old one
// keeps the page until DNS is seen to have changed; the record changes only after the new
// server's list is applied. Then the same back.
func TestMoveDomains(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	m.zone(t)
	m.domain(t, "shop.example.com", m.old, "zone_id = 1")
	mustExec(t, m.st, `INSERT INTO dns_records(zone_id, domain_id, kind, cf_record_id, type, name, content, state, created_at, updated_at)
		VALUES (1, 1, 'address', 'r', 'A', 'shop.example.com', '203.0.113.7', 'ok', 'x', 'x')`)
	plan := m.plan(t)
	if !plan.Ready || len(plan.Domains) != 1 || plan.Domains[0].Record != "changed by ServerDock after the switch" || !strings.Contains(plan.Outage, "until DNS has changed") {
		t.Fatalf("%+v", plan)
	}
	m.want(t, "before", "local:app shop.example.com")
	newID := m.switched(t)
	for _, state := range []string{"preparing", "running"} {
		mustExec(t, m.st, `UPDATE domains SET service_id = ?`, m.old)
		mustExec(t, m.st, `UPDATE app_moves SET state = ?`, state)
		// HTTP-01: nothing to order yet, the name still points to the old server.
		m.want(t, state, "local:app shop.example.com, web2:page shop.example.com")
	}
	mustExec(t, m.st, `UPDATE app_moves SET state = 'failed'`)
	m.want(t, "failed", "local:app shop.example.com")
	mustExec(t, m.st, `UPDATE app_moves SET state = 'switched'`)
	mustExec(t, m.st, `UPDATE domains SET service_id = ?`, newID)
	m.want(t, "switched", "web2:app shop.example.com, local:page shop.example.com+order")

	// Neither app can be deleted: the new one has the domains, and the record still points at
	// the old server.
	for _, ref := range []string{"p-2/web", "p/web"} {
		if _, err := m.reg.Invoke(ctx, adminActor(), "services.delete", []byte(`{"service":"`+ref+`"}`), actions.Options{Confirm: ref}); err == nil {
			t.Error(ref, "deleted")
		}
	}

	var events []string
	fail := map[string]bool{"serve web2": true, "point": true}
	seen := false
	x := moveDNS{
		serve: func(_ context.Context, server string) error {
			events = append(events, "serve "+server)
			if fail["serve "+server] {
				return errors.New("not connected")
			}
			return nil
		},
		point: func(_ context.Context, name, server string) (bool, error) {
			events = append(events, "point "+name+" "+server)
			if fail["point"] {
				return false, errors.New("Cloudflare did not answer")
			}
			return true, nil
		},
		managed: func(context.Context, string) bool { return true },
		seen:    func(context.Context, string, string) bool { return seen },
	}
	run := func(want ...string) {
		t.Helper()
		events = nil
		_ = pointMoved(ctx, m.st, x)
		if !slices.Equal(events, want) {
			t.Errorf("%q, want %q", events, want)
		}
	}
	old := func() { // the switch was long enough ago for a resolver
		mustExec(t, m.st, `UPDATE app_moves SET finished_at = ?`, jobs.FormatTime(time.Now().Add(-time.Hour)))
	}
	const both = "web2:app shop.example.com, local:page shop.example.com+order"
	run("serve web2") // no record changes while the new server does not have the list
	delete(fail, "serve web2")
	run("serve web2", "point shop.example.com web2")
	m.want(t, "Cloudflare down", both)
	delete(fail, "point")
	seen = true
	run("serve web2", "point shop.example.com web2") // just changed: not looked at yet
	m.want(t, "pointed", both)
	seen = false
	old()
	run("serve web2")
	m.want(t, "not seen", both)
	seen = true
	run("serve web2", "serve ")
	m.want(t, "seen", "web2:app shop.example.com")
	run()
	if _, err := m.reg.Invoke(ctx, adminActor(), "services.delete", []byte(`{"service":"p-2/web"}`), actions.Options{Confirm: "p-2/web"}); err == nil || !strings.Contains(err.Error(), "domains of a move") {
		t.Error("the moved app's delete:", err)
	}

	// The way back, the same in reverse. web2 cannot be asked to stop: that is ticked.
	mustExec(t, m.st, `UPDATE servers SET cert_serial = '09'`)
	out, err := m.back(adminActor(), `{"service":"p-2/web","accept":["server_away"]}`)
	if err != nil {
		t.Fatal(err)
	}
	m.want(t, "returning", "web2:app shop.example.com, local:page shop.example.com")
	m.sched.OpenGate()
	if state := m.wait(out.Job); state != jobs.StateSucceeded {
		t.Fatalf("%s: %+v", state, m.row(int64(0)))
	}
	m.want(t, "returned", "local:app shop.example.com, web2:page shop.example.com+order")
	seen = false
	run("serve ", "point shop.example.com ")
	// 48 hours end the page of a name that nothing was seen of, but not while the record of
	// ServerDock still points at that server.
	mustExec(t, m.st, `UPDATE app_moves SET finished_at = ?`, jobs.FormatTime(time.Now().Add(-49*time.Hour)))
	m.want(t, "48 hours", "local:app shop.example.com")
}

// A record that could not be changed keeps the old server answering however long it takes; a
// name that is not ServerDock's gets 48 hours, and behind Cloudflare nothing can be seen.
func TestMoveDomainsOldServerKeepsAnswering(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	m.domain(t, "shop.example.com", m.old, "proxied = 1")
	m.switched(t)
	const both = "web2:app shop.example.com, local:page shop.example.com+order"
	m.want(t, "switched", both)
	mustExec(t, m.st, `UPDATE app_moves SET finished_at = ?`, jobs.FormatTime(time.Now().Add(-time.Hour)))
	x := moveDNS{
		serve: func(context.Context, string) error { return nil },
		point: func(context.Context, string, string) (bool, error) {
			t.Fatal("a foreign record was touched")
			return false, nil
		},
		managed: func(context.Context, string) bool { return false },
		seen:    func(context.Context, string, string) bool { return true },
	}
	if err := pointMoved(ctx, m.st, x); err != nil {
		t.Fatal(err)
	}
	m.want(t, "behind Cloudflare", both)
	mustExec(t, m.st, `UPDATE app_moves SET finished_at = ?`, jobs.FormatTime(time.Now().Add(-49*time.Hour)))
	m.want(t, "after 48 hours", "web2:app shop.example.com")
	mustExec(t, m.st, `UPDATE app_moves SET choices_json = json_set(choices_json, '$.unpointed', json('["shop.example.com"]'))`)
	m.want(t, "a record of ServerDock left unchanged", both)
}

// A certificate of the server's own has to be on the target first.
func TestMoveDomainsOwnCertificate(t *testing.T) {
	m := newMoveRig(t)
	m.domain(t, "shop.example.com", m.old, "cert_source = 'upload'")
	if out := m.plan(t); out.Ready || !strings.Contains(strings.Join(out.Blocks, ";"), "shop.example.com: its certificate's key does not leave") {
		t.Fatalf("%+v", out.Blocks)
	}
	if _, err := m.move(); err == nil || !strings.Contains(err.Error(), "shop.example.com") {
		t.Fatal(err)
	}
	mustExec(t, m.st, `INSERT INTO site_certificates(domain_id, server_name, source, state, chain_pem, sha256, not_after, requested_at)
		VALUES (1, 'web2', 'own', 'installed', 'c', 's', 'x', 'x')`)
	if out := m.plan(t); !out.Ready {
		t.Fatalf("%+v", out.Blocks)
	}
	if _, err := m.move(); err != nil {
		t.Fatal(err)
	}
	p := domainPart{source: map[string]string{}}
	if err := (&Routes{db: m.st, server: "web2"}).moveNames(context.Background(), &p); err != nil || len(p.specs) != 1 || !slices.Equal(p.uploaded, []string{"shop.example.com"}) {
		t.Fatal(err, p.specs, p.uploaded)
	}
}

// A DNS check gives the new server certificates for every name below: the list is sent back,
// and the hub answers for the arriving name only while the move is open.
func TestMoveDomainsDNSTrust(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	m.zone(t)
	m.domain(t, "shop.example.com", m.old, "zone_id = 1, challenge = 'dns'")
	mustExec(t, m.st, `INSERT INTO projects(id, name, created_at) VALUES (90, 'other', 'x')`)
	mustExec(t, m.st, `CREATE TABLE copy AS SELECT * FROM services WHERE id = ?`, m.old)
	mustExec(t, m.st, `UPDATE copy SET id = 90, project_id = 90, name = 'api', active_deploy_id = NULL`)
	mustExec(t, m.st, `INSERT INTO services SELECT * FROM copy`)
	m.domain(t, "api.shop.example.com", 90, "")
	if out := m.plan(t); !slices.Equal(out.Covered, []string{"api.shop.example.com"}) {
		t.Fatalf("%+v", out)
	}
	ss := &ServerSync{cfg: SyncConfig{DB: m.st}}
	answers := func() string {
		_, ok, err := domainstore.DNSNameZone(ctx, m.st.R, "web2", "shop.example.com")
		if err != nil {
			t.Fatal(err)
		}
		names, err := ss.arrivingDNS01(ctx, "web2")
		if err != nil {
			t.Fatal(err)
		}
		return strconv.FormatBool(ok) + " " + strings.Join(names, ",")
	}
	_, err := m.move()
	var ue *actions.UserError
	if !errors.As(err, &ue) || ue.Code != "names_covered" || !slices.Equal(ue.Names, []string{"api.shop.example.com"}) || answers() != "false " {
		t.Fatal(err, answers())
	}
	if _, err := m.reg.Invoke(ctx, adminActor(), "moves.move", []byte(`{"service":"p/web","server":"web2","accept_names":["api.shop.example.com"]}`), actions.Options{Confirm: "p/web"}); err != nil {
		t.Fatal(err)
	}
	if got := answers(); got != "true shop.example.com" {
		t.Fatal(got)
	}
	m.want(t, "preparing", "local:app shop.example.com, local:app api.shop.example.com, web2:page shop.example.com+order")
	mustExec(t, m.st, `UPDATE app_moves SET state = 'failed'`)
	if got := answers(); got != "false " {
		t.Fatal(got)
	}
}
