package deploy

import "testing"

// The DNS actions of plan 0041 against the protection of plan 0040: a name cannot be marked
// proxied while an "only these" rule needs visitors' addresses to be proved. The browser
// check does not need that, and taking the mark away is never in the way.
func TestProxiedMarkAndProtection(t *testing.T) {
	dns01On(t)
	x := newRecordRig(t)
	x.addWith(name1, DNSAddIn{Create: true})
	only := func() {
		mustExec(t, x.st, `INSERT INTO guard_rules(service_id, name, action, state, match_json, created_at, updated_at) VALUES (?, 'office', 'only', 'on', '{"cidrs":["203.0.113.0/24"]}', 1, 1)`, x.svc)
	}
	only()
	writes, rows := x.cf.Writes(), x.rows()
	if _, err := x.dnsSet(name1, true); code(err) != "guard_edge_claims" {
		t.Error("marked:", err)
	}
	if _, err := x.invoke(x.user(true), "domains.add", DomainAddIn{Service: "p/web", Name: "b.example.com", dnsAddIn: dnsAddIn{DNS: &DNSAddIn{Create: true, Proxied: true}}}); code(err) != "guard_edge_claims" {
		t.Error("added:", err)
	}
	if x.way(name1) != "false http" || x.marked(name1) || x.cf.Writes() != writes || x.rows() != rows || x.count(`SELECT count(*) FROM domains`) != 1 {
		t.Error("something changed:", x.way(name1), x.writes(0))
	}

	// The browser check works on claimed addresses too.
	mustExec(t, x.st, `DELETE FROM guard_rules`)
	mustExec(t, x.st, `INSERT INTO app_guard(service_id, browser_check, created_at, updated_at) VALUES (?, 1, 1, 1)`, x.svc)
	if _, err := x.dnsSet(name1, true); err != nil || !x.marked(name1) {
		t.Fatal("with the check:", err)
	}
	// A rule that is there although the name is marked (a restored database) does not keep
	// the mark on.
	only()
	if _, err := x.dnsSet(name1, false); err != nil || x.marked(name1) {
		t.Error("the mark cannot be taken away:", err)
	}
}
