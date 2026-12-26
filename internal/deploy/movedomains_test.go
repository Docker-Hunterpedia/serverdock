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
	if !plan.Ready || len(plan.Domains) != 1 || plan.Domains[0].Record != "changed by ServerDock after the switch, to 198.51.100.4" || !strings.Contains(plan.Outage, "until DNS has changed") {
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
		ago := jobs.FormatTime(time.Now().Add(-time.Hour))
		mustExec(t, m.st, `UPDATE app_moves SET finished_at = ?1, choices_json = json_set(choices_json, '$.pointed_at', ?1)`, ago)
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
	// What the target holds counts only if it can be served: present, not ended, installed
	// since that server was enrolled.
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(d).Format(domainstore.TimeLayout) }
	mustExec(t, m.st, `UPDATE servers SET enrolled_at = ?`, at(-2*time.Hour))
	mustExec(t, m.st, `INSERT INTO site_certificates(domain_id, server_name, source, state, requested_at) VALUES (1, 'web2', 'own', 'requested', 'x')`)
	for _, c := range []struct {
		why                  string
		chain, ends, install any
		ready                bool
	}{
		{"only asked for", nil, nil, nil, false},
		{"ended", "c", at(-time.Minute), at(-time.Hour), false},
		{"of an earlier enrollment", "c", at(time.Hour), at(-3 * time.Hour), false},
		{"usable", "c", at(time.Hour), at(-time.Hour), true},
	} {
		mustExec(t, m.st, `UPDATE site_certificates SET chain_pem = ?, sha256 = 's', not_after = ?, installed_at = ?`, c.chain, c.ends, c.install)
		if out := m.plan(t); out.Ready != c.ready {
			t.Fatal(c.why, out.Blocks)
		}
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
	if _, err := m.reg.Invoke(ctx, adminActor(), "moves.move", []byte(m.planned("moves.plan", `{"service":"p/web","server":"web2","accept_names":["api.shop.example.com"]}`)), actions.Options{Confirm: "p/web"}); err != nil {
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

// Nothing is signed in advance, so a name of the internal CA stays where it is unless the
// target already holds a certificate of the authority that signs now.
func TestMoveDomainsOfTheInternalCA(t *testing.T) {
	m := newMoveRig(t)
	const host = "wiki.corp.internal"
	m.domain(t, host, m.old, "cert_source = 'upload'")
	blocked := func(sentence string) {
		t.Helper()
		if out := m.plan(t); out.Ready || !strings.Contains(strings.Join(out.Blocks, ";"), sentence) {
			t.Fatalf("want %q, got %q", sentence, out.Blocks)
		}
	}
	const way = "remove the name, move the app, add it again and sign it there"
	blocked("a private name is signed on the server its app is on, and nothing is signed on web2 in advance: " + way)

	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(d).Format(domainstore.TimeLayout) }
	mustExec(t, m.st, `UPDATE servers SET enrolled_at = ?`, at(-2*time.Hour))
	mustExec(t, m.st, `INSERT INTO internal_ca(id, name, zones_json, root_pem, issuer_pem, issuer_key, state, not_after, created_at)
		VALUES (1, 'home', '["corp.internal"]', 'r', 'i', x'00', 'active', ?, 'x')`, at(time.Hour))
	mustExec(t, m.st, `INSERT INTO site_certificates(domain_id, server_name, source, ca_id, state, chain_pem, sha256, not_after, requested_at, installed_at)
		VALUES (1, 'web2', 'internal', 1, 'installed', 'c', 's', ?, 'x', ?)`, at(time.Hour), at(-time.Hour))
	if out := m.plan(t); !out.Ready {
		t.Fatal(out.Blocks)
	}
	mustExec(t, m.st, `INSERT INTO meta(key, value) VALUES (?, '1')`, domainstore.CAUnconfirmedKey)
	blocked("the internal CA waits for a confirmation after a restore")
	mustExec(t, m.st, `DELETE FROM meta WHERE key = ?`, domainstore.CAUnconfirmedKey)
	mustExec(t, m.st, `UPDATE internal_ca SET state = 'retired', issuer_key = NULL`)
	blocked(way)

	// A certificate made on the server for a public name has the same way out.
	mustExec(t, m.st, `DELETE FROM site_certificates`)
	mustExec(t, m.st, `DELETE FROM domains`)
	m.domain(t, "shop.example.com", m.old, "cert_source = 'upload'")
	mustExec(t, m.st, `INSERT INTO site_certificates(domain_id, server_name, source, state, requested_at) SELECT id, NULL, 'own', 'requested', 'x' FROM domains`)
	blocked("its certificate's key was made on ")
	blocked(way)
}

// The names are part of what was read: another one is another plan, and it is not acted on.
func TestMovePlanValueCoversTheNames(t *testing.T) {
	m := newMoveRig(t)
	m.domain(t, "shop.example.com", m.old, "")
	in := m.planned("moves.plan", `{"service":"p/web","server":"web2"}`)
	before := m.plan(t).Plan
	m.domain(t, "www.example.com", m.old, "")
	if m.plan(t).Plan == before {
		t.Fatal("the same value for other names")
	}
	if _, err := m.reg.Invoke(context.Background(), adminActor(), "moves.move", []byte(in), actions.Options{Confirm: "p/web"}); err == nil || !strings.Contains(err.Error(), "plan has changed") {
		t.Fatal(err)
	}
}

// A server whose agent cannot serve a certificate it holds would leave the name out.
func TestMoveNeedsAnAgentThatServesSiteCerts(t *testing.T) {
	d := &svcDeps{ServiceDeps: ServiceDeps{Gate: gateFunc(func() error { return ErrAgentTooOld })}}
	names := []MoveDomain{{Name: "a.example.com"}, {Name: "shop.example.com", site: true}}
	if why := d.siteGate(context.Background(), "web2", names); !strings.HasPrefix(why, "shop.example.com is served") || !strings.HasSuffix(why, "upgrade its agent") {
		t.Fatal(why)
	}
	if why := d.siteGate(context.Background(), "web2", names[:1]) + d.siteGate(context.Background(), "", names); why != "" {
		t.Fatal(why)
	}
}

// A name is listed as waiting while the server it left still answers it: 48 hours, longer
// only while a record of ServerDock's could not be changed.
func TestMoveWaitingNamesEnd(t *testing.T) {
	m := newMoveRig(t)
	m.domain(t, "shop.example.com", m.old, "")
	m.switched(t)
	waiting := func() []string {
		t.Helper()
		out, err := m.invoke(adminActor(), "moves.list", map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		listed := out.(AppMovesOut).Moves[0]
		// One move says the same as the list: the pages ask for it too.
		one, err := m.invoke(adminActor(), "moves.get", MoveRefIn{Move: listed.ID})
		if err != nil || !slices.Equal(one.(MoveGetOut).Waiting, listed.Waiting) || one.(MoveGetOut).WaitingReason != listed.WaitingReason {
			t.Fatal(one, err)
		}
		return listed.Waiting
	}
	mustExec(t, m.st, `UPDATE app_moves SET finished_at = ?, choices_json = json_set(choices_json, '$.why', 'shop.example.com: not yet')`, jobs.FormatTime(time.Now()))
	// Both ways of asking give the reason with the name.
	if out, err := m.invoke(adminActor(), "moves.list", map[string]any{}); err != nil || out.(AppMovesOut).Moves[0].WaitingReason != "shop.example.com: not yet" {
		t.Fatal(out, err)
	}
	if w := waiting(); !slices.Equal(w, []string{"shop.example.com"}) {
		t.Fatal(w)
	}
	mustExec(t, m.st, `UPDATE app_moves SET finished_at = ?`, jobs.FormatTime(time.Now().Add(-49*time.Hour)))
	if w := waiting(); len(w) != 0 {
		t.Fatal(w)
	}
	mustExec(t, m.st, `UPDATE app_moves SET choices_json = json_set(choices_json, '$.unpointed', json('["shop.example.com"]'))`)
	if w := waiting(); len(w) != 1 {
		t.Fatal(w)
	}
}

// A private name goes where a certificate for it is already held, as on a way back that was
// left before. Its pages are given with that certificate, never for an authority to order.
func TestMovePrivateNameWithItsCertificate(t *testing.T) {
	m := newMoveRig(t)
	const host = "wiki.corp.internal"
	m.domain(t, host, m.old, "cert_source = 'upload'")
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(d).Format(domainstore.TimeLayout) }
	mustExec(t, m.st, `UPDATE servers SET enrolled_at = ?`, at(-2*time.Hour))
	for _, server := range []any{nil, "web2"} {
		mustExec(t, m.st, `INSERT INTO site_certificates(domain_id, server_name, source, state, chain_pem, sha256, not_after, requested_at, installed_at)
			SELECT id, ?, 'own', 'installed', 'c', 's', ?, 'x', ? FROM domains`, server, at(time.Hour), at(-time.Hour))
	}
	m.switched(t)
	mustExec(t, m.st, `UPDATE app_moves SET finished_at = ?`, jobs.FormatTime(time.Now()))
	m.want(t, "switched", "web2:app "+host+", local:page "+host+"+order")
	p := domainPart{source: map[string]string{}}
	if err := (&Routes{db: m.st}).moveNames(context.Background(), &p); err != nil || !slices.Equal(p.uploaded, []string{host}) {
		t.Fatal(err, p.uploaded)
	}
}
