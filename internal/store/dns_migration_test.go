package store

import (
	"strings"
	"testing"
)

// Migrations 0024 (plan 0040) and 0025 (plan 0041). Both only add, so existing domains must keep
// their rows and get the direct, HTTP-01 defaults, and every new CHECK, index and trigger must
// refuse what the plans say.

const dnsService = `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
	VALUES (%s, 1, '%s', 'nginx:1', 'running', 60, 3, 'stop_first', 10, 10, 'x', 'x')`

func dnsSeed() []string {
	svc := func(id, name string) string {
		return strings.Replace(strings.Replace(dnsService, "%s", id, 1), "%s", name, 1)
	}
	return []string{
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`,
		svc("3", "web"), svc("4", "api"),
		`INSERT INTO domains(id, name, kind, created_at) VALUES (1, 'panel.example.com', 'panel', 'x')`,
		`INSERT INTO domains(id, name, kind, service_id, created_at) VALUES (2, 'a.example.com', 'app', 3, 'x')`,
		`INSERT INTO domains(id, name, kind, service_id, cert_source, created_at) VALUES (3, 'b.example.com', 'app', 3, 'upload', 'x')`,
		`INSERT INTO domains(id, name, kind, service_id, test_certs, created_at) VALUES (4, 'c.example.com', 'app', 4, 1, 'x')`,
	}
}

func TestMigrations0024And0025OnAFilledSchema23(t *testing.T) {
	dir := t.TempDir()
	s, err := openWithT(t, dir, Options{Migrations: builtin[:23]})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range dnsSeed() {
		if _, err := s.W.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	s.Close()

	s, err = openWithT(t, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for q, want := range map[string]string{
		`SELECT group_concat(id || '/' || challenge || '/' || via || '/' || proxied || '/' || (zone_id IS NULL AND via_to IS NULL), ',')
			FROM (SELECT * FROM domains ORDER BY id)`: "1/http/direct/0/1,2/http/direct/0/1,3/http/direct/0/1,4/http/direct/0/1",
		`SELECT count(*) FROM pragma_foreign_key_check`: "0",
		`SELECT count(*) FROM app_guard`:                "0",
		`SELECT count(*) FROM guard_settings`:           "1",
		`SELECT count(*) FROM netdata`:                  "2",
		`SELECT count(*) FROM dns_zones`:                "0",
	} {
		var got string
		if err := s.R.QueryRow(q).Scan(&got); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if got != want {
			t.Errorf("%s = %q, want %q", q, got, want)
		}
	}
}

// rules opens a fresh database with the seed and returns the two assertions.
func rules(t *testing.T) (s *Store, ok func(string), no func(want, q string)) {
	t.Helper()
	s, err := openWithT(t, t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ok = func(q string) {
		t.Helper()
		if _, err := s.W.Exec(q); err != nil {
			t.Errorf("refused: %s: %v", q, err)
		}
	}
	no = func(want, q string) {
		t.Helper()
		if _, err := s.W.Exec(q); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q: %s", err, want, q)
		}
	}
	for _, q := range dnsSeed() {
		ok(q)
	}
	return s, ok, no
}

const (
	checkFailed  = "CHECK constraint failed"
	uniqueFailed = "UNIQUE constraint failed"
	fkFailed     = "FOREIGN KEY constraint failed"
)

func TestMigration0024Rules(t *testing.T) {
	s, ok, no := rules(t)
	guard := func(col, val string) string {
		return `INSERT OR REPLACE INTO app_guard(service_id, ` + col + `, created_at, updated_at) VALUES (3, ` + val + `, 1, 1)`
	}
	for _, c := range []struct{ col, good, bad string }{
		{"version", "1", "0"},
		{"enabled", "0", "2"},
		{"cloudflare_only", "1", "2"},
		{"request_id", "'replace'", "'on'"},
		{"log_mode", "'all'", "'some'"},
		{"log_sample", "1000", "0"},
		{"log_days", "30", "31"},
		{"log_address", "'short'", "'x'"},
		{"log_country", "1", "2"},
		{"log_show_uuids", "1", "2"},
		{"log_hide_json", "'[]'", "'['"},
		{"app_per_min", "1", "0"},
		{"probes", "'watch'", "'x'"},
		{"probes_skip_json", "'[]'", "'['"},
		{"bans", "'on'", "'x'"},
		{"sensitive_json", "'[]'", "'['"},
		{"sensitive_tor", "1", "2"},
		{"sensitive_hosting", "1", "2"},
		{"sensitive_tools", "1", "2"},
		{"signin_detect", "1", "2"},
		{"browser_check", "1", "2"},
		{"excluded_json", "'[]'", "'['"},
		{"headers_json", "'{}'", "'{'"},
	} {
		ok(guard(c.col, c.good))
		no(checkFailed, guard(c.col, c.bad))
	}
	ok(guard("proxy_header, proxy_cidrs_json", `'X-Real-IP', '["10.0.0.0/8"]'`))
	no(checkFailed, guard("proxy_header, proxy_cidrs_json", `'Forwarded', '["10.0.0.0/8"]'`))
	no(checkFailed, guard("proxy_header, proxy_cidrs_json", `'X-Real-IP', '['`))
	no(checkFailed, guard("proxy_header", `'X-Real-IP'`)) // a header needs its addresses
	ok(guard("visitor_per_min, visitor_burst", "100000, 1"))
	no(checkFailed, guard("visitor_per_min, visitor_burst", "0, 1"))
	no(checkFailed, guard("visitor_per_min, visitor_burst", "1, 100001"))
	no(checkFailed, guard("visitor_per_min", "5"))

	rule := func(cols, vals string) string {
		return `INSERT INTO guard_rules(` + cols + `, created_at, updated_at) VALUES (` + vals + `, 1, 1)`
	}
	const base = "service_id, name, action, match_json"
	ok(rule(base, `3, 'r', 'only', '{}'`))
	ok(rule(base, `NULL, 'r', 'block', '{}'`))
	no(uniqueFailed, rule(base, `3, 'R', 'allow', '{}'`))
	no(checkFailed, rule(base, `3, '', 'allow', '{}'`))
	no(checkFailed, rule(base, `3, 'b', 'deny', '{}'`))
	no(checkFailed, rule(base, `3, 'b', 'allow', '{'`))
	no(checkFailed, rule(base, `NULL, 'b', 'only', '{}'`))
	no(checkFailed, rule(base, `3, 'b', 'limit', '{}'`))
	ok(rule(base+", limit_per_min", `3, 'l', 'limit', '{}', 10`))
	no(checkFailed, rule(base+", limit_per_min", `3, 'm', 'limit', '{}', 0`))
	no(checkFailed, rule(base+", state", `3, 's', 'allow', '{}', 'paused'`))

	no(checkFailed, `INSERT INTO guard_settings(id, updated_at) VALUES (2, 1)`)
	for _, c := range []struct{ col, good, bad string }{
		{"version", "2", "0"}, {"enabled", "0", "2"}, {"log_mb", "50", "49"}, {"member_addresses", "1", "2"},
	} {
		ok(`UPDATE guard_settings SET ` + c.col + ` = ` + c.good)
		no(checkFailed, `UPDATE guard_settings SET `+c.col+` = `+c.bad)
	}

	no(checkFailed, `INSERT INTO netdata(kind) VALUES ('asn')`)
	ok(`UPDATE netdata SET auto = 1`)
	no(checkFailed, `UPDATE netdata SET auto = 2`)
	ok(`UPDATE netdata SET sha256 = '` + strings.Repeat("a", 64) + `', fetched_at = 1`)
	no(checkFailed, `UPDATE netdata SET sha256 = 'ab'`)
	no(checkFailed, `UPDATE netdata SET fetched_at = NULL`)

	zone := func(label, id, limits string) string {
		return `INSERT INTO cf_analytics(label, zone_id, limits_json, created_at, updated_at) VALUES ('` + label + `', '` + id + `', ` + limits + `, 1, 1)`
	}
	ok(zone("z", strings.Repeat("a", 32), "NULL"))
	no(uniqueFailed, zone("y", strings.Repeat("a", 32), "NULL"))
	no(checkFailed, zone("", strings.Repeat("b", 32), "NULL"))
	no(checkFailed, zone("y", "short", "NULL"))
	no(checkFailed, zone("y", strings.Repeat("c", 32), "'{'"))

	// What belongs to a service goes with it.
	ok(`DELETE FROM services WHERE id = 3`)
	var left int
	if err := s.R.QueryRow(`SELECT (SELECT count(*) FROM app_guard) + (SELECT count(*) FROM guard_rules WHERE service_id = 3)`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d rows left after the service (%v)", left, err)
	}
}

func TestMigration0025Rules(t *testing.T) {
	s, ok, no := rules(t)
	zone := func(cols, vals string) string {
		return `INSERT INTO dns_zones(` + cols + `, cf_zone_id, cf_account_id, created_at, updated_at) VALUES (` + vals + `, 'z', 'a', 'x', 'x')`
	}
	ok(zone("id, name, token, state", `1, 'example.com', x'00', 'ok'`))
	ok(zone("name, state", `'lost.example', 'refused'`))
	no(uniqueFailed, zone("name, state", `'example.com', 'refused'`))
	no(checkFailed, zone("name, token, state", `'b.example', x'00', 'broken'`))
	no(checkFailed, zone("name, state", `'b.example', 'ok'`)) // no token is only ever "refused"
	no(checkFailed, zone("name, token, state, can_read_settings", `'b.example', x'00', 'ok', 2`))

	record := func(cols, vals string) string {
		return `INSERT INTO dns_records(zone_id, ` + cols + `, created_at, updated_at) VALUES (1, ` + vals + `, 'x', 'x')`
	}
	const rec = "kind, type, name, content, state"
	ok(record(rec, `'address', 'A', 'a.example.com', '192.0.2.1', 'creating'`))
	no(uniqueFailed, record(rec, `'address', 'A', 'a.example.com', '192.0.2.2', 'creating'`))
	ok(record(rec, `'challenge', 'TXT', '_acme-challenge.example.com', 'one', 'creating'`))
	ok(record(rec, `'challenge', 'TXT', '_acme-challenge.example.com', 'two', 'creating'`))
	no(uniqueFailed, record(rec, `'challenge', 'TXT', '_acme-challenge.example.com', 'two', 'creating'`))
	no(checkFailed, record(rec, `'other', 'A', 'x', 'y', 'creating'`))
	no(checkFailed, record(rec, `'address', 'MX', 'x', 'y', 'creating'`))
	no(checkFailed, record(rec, `'address', 'TXT', 'x', 'y', 'creating'`))
	no(checkFailed, record(rec, `'tunnel', 'A', 'x', 'y', 'creating'`))
	no(checkFailed, record(rec, `'address', 'A', 'x', 'y', 'gone'`))
	no(checkFailed, record(rec, `'address', 'A', 'x', 'y', 'ok'`)) // "ok" needs Cloudflare's id
	no(checkFailed, record(rec+", proxied", `'address', 'A', 'x', 'y', 'creating', 2`))
	no(fkFailed, `DELETE FROM dns_zones WHERE id = 1`)

	ok(`INSERT INTO servers(name, state, created_at, updated_at) VALUES ('far', 'pending', 'x', 'x')`)
	ok(`INSERT INTO server_addresses(ipv4, updated_at) VALUES ('192.0.2.1', 'x')`)
	ok(`INSERT INTO server_addresses(server_name, ipv6, updated_at) VALUES ('far', '2001:db8::1', 'x')`)
	no(uniqueFailed, `INSERT INTO server_addresses(ipv4, updated_at) VALUES ('192.0.2.2', 'x')`)
	no(uniqueFailed, `INSERT INTO server_addresses(server_name, ipv4, updated_at) VALUES ('FAR', '192.0.2.2', 'x')`)
	no(checkFailed, `INSERT INTO server_addresses(updated_at) VALUES ('x')`)

	tunnel := func(cols, vals string) string {
		return `INSERT INTO tunnels(` + cols + `, cf_account_id, name, created_at, updated_at) VALUES (` + vals + `, 'a', 't', 'x', 'x')`
	}
	ok(tunnel("cf_tunnel_id, secret, state", `'t1', x'00', 'on'`))
	no(uniqueFailed, tunnel("cf_tunnel_id, secret, state", `'t2', x'00', 'on'`)) // one a server
	ok(tunnel("cf_tunnel_id, state", `'t3', 'lost'`))
	no(uniqueFailed, tunnel("cf_tunnel_id, state", `'t3', 'lost'`))
	no(checkFailed, tunnel("server_name, cf_tunnel_id, secret, state", `'far', 't4', x'00', 'off'`))
	no(checkFailed, tunnel("server_name, cf_tunnel_id, state", `'far', 't4', 'on'`))
	ok(tunnel("server_name, cf_tunnel_id, secret, state", `'far', 't5', x'00', 'removing'`))
	no(fkFailed, `DELETE FROM servers WHERE name = 'far'`)
	ok(`DELETE FROM tunnels WHERE server_name = 'far'`)
	ok(`DELETE FROM servers WHERE name = 'far'`) // and its address with it

	set := func(id, what string) string { return `UPDATE domains SET ` + what + ` WHERE id = ` + id }
	no(fkFailed, set("2", "zone_id = 99"))
	no(checkFailed, set("2", "challenge = 'dns'")) // needs a zone
	ok(set("2", "zone_id = 1, challenge = 'dns'"))
	no(checkFailed, set("2", "challenge = 'tls'"))
	no(checkFailed, set("1", "zone_id = 1, challenge = 'dns'")) // never the panel
	no(checkFailed, set("2", "via = 'vpn'"))
	no(checkFailed, set("1", "via = 'tunnel'"))
	no(checkFailed, set("2", "via = 'moving'"))
	no(checkFailed, set("2", "via_to = 'tunnel'"))
	ok(set("2", "via = 'moving', via_to = 'tunnel'"))
	no(checkFailed, set("2", "via_to = 'moving'"))
	ok(set("2", "via = 'direct', via_to = NULL"))
	ok(set("2", "proxied = 1"))
	no(checkFailed, set("2", "proxied = 2"))
	no(checkFailed, set("1", "proxied = 1"))
	no(fkFailed, `DELETE FROM dns_zones WHERE id = 1`)

	const wildcard = "a wildcard needs a DNS check, a tunnel or an uploaded certificate"
	add := func(name, cols, vals string) string {
		return `INSERT INTO domains(name, kind, service_id, created_at` + cols + `) VALUES ('` + name + `', 'app', 4, 'x'` + vals + `)`
	}
	no(wildcard, add("*.w.example.com", "", ""))
	ok(add("*.dns.example.com", ", zone_id, challenge", ", 1, 'dns'"))
	ok(add("*.up.example.com", ", cert_source", ", 'upload'"))
	ok(add("*.tun.example.com", ", via", ", 'tunnel'"))
	no(wildcard, `INSERT INTO domains(name, kind, created_at, cert_source) VALUES ('*.p.example.com', 'panel', 'x', 'upload')`)
	no(wildcard, `UPDATE domains SET challenge = 'http' WHERE name = '*.dns.example.com'`)
	no(wildcard, `UPDATE domains SET cert_source = 'acme' WHERE name = '*.up.example.com'`)
	no(wildcard, `UPDATE domains SET via = 'direct' WHERE name = '*.tun.example.com'`)
	ok(`UPDATE domains SET cert_source = 'upload' WHERE name = '*.dns.example.com'`)

	// A service deleted by cascade queues its domains' records; ones that are not ours to remove
	// any more are forgotten.
	ok(`DELETE FROM dns_records`)
	ok(record(rec+", domain_id", `'address', 'A', 'a.example.com', '192.0.2.1', 'creating', 2`))
	ok(record(rec+", domain_id", `'address', 'AAAA', 'a.example.com', '2001:db8::1', 'missing', 2`))
	ok(record(rec+", domain_id", `'address', 'A', 'b.example.com', '192.0.2.1', 'changed_outside', 3`))
	ok(`DELETE FROM services WHERE id = 3`)
	var got string
	if err := s.R.QueryRow(`SELECT group_concat(type || '/' || state || '/' || (domain_id IS NULL)) FROM dns_records`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "A/delete_pending/1" {
		t.Errorf("records after the cascade: %q", got)
	}
}
