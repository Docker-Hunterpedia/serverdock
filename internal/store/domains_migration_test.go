package store_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// domainCols is the exact column list of the domains table (plan 0006, step 2).
var domainCols = []string{"id", "name", "kind", "service_id", "cert_source", "test_certs", "route_error", "acme_started_at", "cert_error_code",
	"cert_error_detail", "cert_error_at", "cert_retry_after", "cert_obtained_at", "cert_fail_times", "acme_paused", "acme_pause_streak",
	"acme_le_paused", "paused_until", "cert_key_lost", "cert_put_refused", "dns_check_json", "dns_checked_at", "created_at", "certificate_id",
	"redirect_to_id", "redirect_permanent",
	// Migration 0025 (plan 0041).
	"zone_id", "challenge", "via", "via_to", "proxied", "served_by_id",
	// Migration 0036 (plan 0063).
	"status_page_id"}

var certCols = []string{"domain_id", "chain_pem", "key_ciphertext", "sha256", "issuer", "sans_json", "not_before", "not_after", "cloudflare_origin",
	"actor_kind", "actor_id", "uploaded_at"}

func columnsOf(t *testing.T, s *store.Store, table string) []string {
	t.Helper()
	rows, err := s.R.Query(`SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

func sameList(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Migration 0006 on a fresh database creates exactly the planned tables, columns and indexes.
func TestFreshDatabaseHasTheDomainsSchema(t *testing.T) {
	s := openFresh(t)
	if got := columnsOf(t, s, "domains"); !sameList(got, domainCols) {
		t.Errorf("domains columns:\n got %v\nwant %v", got, domainCols)
	}
	if got := columnsOf(t, s, "domain_certificates"); !sameList(got, certCols) {
		t.Errorf("domain_certificates columns:\n got %v\nwant %v", got, certCols)
	}
	if got := columnsOf(t, s, "acme_restart_log"); !sameList(got, []string{"name", "at"}) {
		t.Errorf("acme_restart_log columns %v", got)
	}
	for _, name := range []string{"domains_one_panel", "domains_service", "acme_restart_log_name_at"} {
		var n int
		if err := s.R.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, name).Scan(&n); err != nil || n != 1 {
			t.Errorf("index %s: %d %v", name, n, err)
		}
	}
	// All three are STRICT tables.
	for _, tbl := range []string{"domains", "domain_certificates", "acme_restart_log"} {
		var strict int
		if err := s.R.QueryRow(`SELECT strict FROM pragma_table_list WHERE name = ?`, tbl).Scan(&strict); err != nil || strict != 1 {
			t.Errorf("%s strict=%d %v", tbl, strict, err)
		}
	}
	var maxV int
	if err := s.R.QueryRow(`SELECT max(version) FROM schema_migrations`).Scan(&maxV); err != nil || maxV < 6 {
		t.Errorf("max version %d %v", maxV, err)
	}
}

// A v5 database upgrades to v6 with one verified backup and keeps every row.
func TestUpgradeFromV5AddsTheDomainsSchema(t *testing.T) {
	ctx := context.Background()
	dir := fixtureDir(t, "v5.db")
	s, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	for tbl, want := range map[string]int{"projects": 1, "services": 1, "service_env_versions": 1, "service_volumes": 2, "registries": 1, "deploys": 1,
		"domains": 0, "domain_certificates": 0, "acme_restart_log": 0} {
		var n int
		if err := s.R.QueryRow(`SELECT count(*) FROM ` + tbl).Scan(&n); err != nil || n != want {
			t.Errorf("%s: %d rows, want %d (%v)", tbl, n, want, err)
		}
	}
	assertEnvTriggers(t, s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	bs, _ := filepath.Glob(filepath.Join(dir, "backups", "pre-migrate-*-v0005-v*.db"))
	if len(bs) != 1 {
		t.Errorf("backups %v", bs)
	}
}

// insDomain inserts a domain with the column defaults, then applies sets ("col=value, ...") when given.
func insDomain(t *testing.T, s *store.Store, name, kind string, service any, sets string) {
	t.Helper()
	mustExec(t, s.W, `INSERT INTO domains(name, kind, service_id, created_at) VALUES (?, ?, ?, ?)`, name, kind, service, ts)
	if sets != "" {
		mustExec(t, s.W, `UPDATE domains SET `+sets+` WHERE name = ?`, name)
	}
}

func TestOnePanelDomainAtMost(t *testing.T) {
	s := seedService(t)
	insDomain(t, s, "panel.example.com", "panel", nil, "")
	wantErr(t, s, "a second panel domain", `INSERT INTO domains(name, kind, created_at) VALUES ('panel2.example.com', 'panel', ?)`, ts)
	// App domains are not limited by that index.
	insDomain(t, s, "a.example.com", "app", 1, "")
	insDomain(t, s, "b.example.com", "app", 1, "")
	wantErr(t, s, "a duplicate name", `INSERT INTO domains(name, kind, service_id, created_at) VALUES ('a.example.com', 'app', 1, ?)`, ts)
	wantErr(t, s, "the panel name reused by an app domain", `INSERT INTO domains(name, kind, service_id, created_at) VALUES ('panel.example.com', 'app', 1, ?)`, ts)
	// Removing the panel domain lets a new one in.
	mustExec(t, s.W, `DELETE FROM domains WHERE kind = 'panel'`)
	insDomain(t, s, "panel2.example.com", "panel", nil, "")
}

func TestPanelKindHasNoServiceUsesProductionACME(t *testing.T) {
	s := seedService(t)
	wantErr(t, s, "a panel domain on a service", `INSERT INTO domains(name, kind, service_id, created_at) VALUES ('p.example.com', 'panel', 1, ?)`, ts)
	wantErr(t, s, "an app domain with no service", `INSERT INTO domains(name, kind, created_at) VALUES ('a.example.com', 'app', ?)`, ts)
	wantErr(t, s, "a panel domain with an uploaded certificate", `INSERT INTO domains(name, kind, cert_source, created_at) VALUES ('p.example.com', 'panel', 'upload', ?)`, ts)
	wantErr(t, s, "a panel domain with test certificates", `INSERT INTO domains(name, kind, test_certs, created_at) VALUES ('p.example.com', 'panel', 1, ?)`, ts)
	insDomain(t, s, "p.example.com", "panel", nil, "")
	wantErr(t, s, "switching the panel domain to an upload", `UPDATE domains SET cert_source = 'upload' WHERE kind = 'panel'`)
	wantErr(t, s, "test certificates on the panel domain", `UPDATE domains SET test_certs = 1 WHERE kind = 'panel'`)
	wantErr(t, s, "an unknown kind", `INSERT INTO domains(name, kind, service_id, created_at) VALUES ('x.example.com', 'other', 1, ?)`, ts)
}

func TestTestCertsOnlyForAutomaticAppDomains(t *testing.T) {
	s := seedService(t)
	insDomain(t, s, "a.example.com", "app", 1, "test_certs=1")
	wantErr(t, s, "test certificates on an uploaded domain", `INSERT INTO domains(name, kind, service_id, cert_source, test_certs, created_at) VALUES ('b.example.com', 'app', 1, 'upload', 1, ?)`, ts)
	insDomain(t, s, "c.example.com", "app", 1, "cert_source='upload'")
	wantErr(t, s, "turning test certificates on for an uploaded domain", `UPDATE domains SET test_certs = 1 WHERE name = 'c.example.com'`)
	wantErr(t, s, "an uploaded domain switched while test certificates are on", `UPDATE domains SET cert_source = 'upload' WHERE name = 'a.example.com'`)
	wantErr(t, s, "test_certs 2", `UPDATE domains SET test_certs = 2 WHERE name = 'a.example.com'`)
	mustExec(t, s.W, `UPDATE domains SET test_certs = 0, cert_source = 'upload' WHERE name = 'a.example.com'`)
}

func TestUploadedDomainsAreNeverPaused(t *testing.T) {
	s := seedService(t)
	insDomain(t, s, "a.example.com", "app", 1, "")
	insDomain(t, s, "u.example.com", "app", 1, "cert_source='upload'")
	// An automatic domain may be paused, Let's Encrypt paused, and have a streak.
	mustExec(t, s.W, `UPDATE domains SET acme_paused = 1, acme_le_paused = 1, acme_pause_streak = 3, paused_until = ? WHERE name = 'a.example.com'`, ts)
	for _, q := range []string{
		`UPDATE domains SET acme_paused = 1 WHERE name = 'u.example.com'`,
		`UPDATE domains SET acme_le_paused = 1 WHERE name = 'u.example.com'`,
		// Switching a paused automatic domain to an upload without clearing the flags is refused:
		// the switch must clear acme_paused, acme_le_paused and the streak in the same statement.
		`UPDATE domains SET cert_source = 'upload' WHERE name = 'a.example.com'`,
		`UPDATE domains SET acme_pause_streak = -1 WHERE name = 'a.example.com'`,
	} {
		wantErr(t, s, q, q)
	}
	mustExec(t, s.W, `UPDATE domains SET cert_source = 'upload', acme_paused = 0, acme_le_paused = 0, acme_pause_streak = 0 WHERE name = 'a.example.com'`)
	wantErr(t, s, "a paused uploaded domain at insert", `INSERT INTO domains(name, kind, service_id, cert_source, acme_paused, created_at) VALUES ('v.example.com', 'app', 1, 'upload', 1, ?)`, ts)
	wantErr(t, s, "a Let's Encrypt-paused uploaded domain at insert", `INSERT INTO domains(name, kind, service_id, cert_source, acme_le_paused, created_at) VALUES ('v.example.com', 'app', 1, 'upload', 1, ?)`, ts)
}

func TestRestartAndStreakColumnsDefault(t *testing.T) {
	s := seedService(t)
	insDomain(t, s, "a.example.com", "app", 1, "")
	var streak, le, paused, test, lost, refused int
	var fails string
	var started, errCode, until any
	if err := s.R.QueryRow(`SELECT acme_pause_streak, acme_le_paused, acme_paused, test_certs, cert_key_lost, cert_put_refused, cert_fail_times,
		acme_started_at, cert_error_code, paused_until FROM domains WHERE name = 'a.example.com'`).Scan(&streak, &le, &paused, &test, &lost, &refused, &fails, &started, &errCode, &until); err != nil {
		t.Fatal(err)
	}
	if streak != 0 || le != 0 || paused != 0 || test != 0 || lost != 0 || refused != 0 || fails != "[]" || started != nil || errCode != nil || until != nil {
		t.Errorf("defaults: %d %d %d %d %d %d %q %v %v %v", streak, le, paused, test, lost, refused, fails, started, errCode, until)
	}
	var src string
	if err := s.R.QueryRow(`SELECT cert_source FROM domains WHERE name = 'a.example.com'`).Scan(&src); err != nil || src != "acme" {
		t.Errorf("cert_source default %q %v", src, err)
	}
	var n int
	if err := s.R.QueryRow(`SELECT count(*) FROM acme_restart_log`).Scan(&n); err != nil || n != 0 {
		t.Errorf("acme_restart_log has %d rows on a new database (%v)", n, err)
	}
	// The column the restart log replaced is not on the domains row.
	if err := s.R.QueryRow(`SELECT count(*) FROM pragma_table_info('domains') WHERE name = 'acme_restarts'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("domains has acme_restarts (%d %v)", n, err)
	}
}

// The restart budget is keyed by the name, not the row (Revision 5 final fixes, item 5):
// no foreign key, so deleting a domain or its service never clears it.
func TestRestartLogSurvivesDomainDelete(t *testing.T) {
	s := seedService(t)
	insDomain(t, s, "a.example.com", "app", 1, "")
	insDomain(t, s, "b.example.com", "app", 1, "")
	for _, n := range []string{"a.example.com", "a.example.com", "b.example.com"} {
		mustExec(t, s.W, `INSERT INTO acme_restart_log(name, at) VALUES (?, ?)`, n, ts)
	}
	mustExec(t, s.W, `DELETE FROM domains WHERE name = 'a.example.com'`)
	count := func(name string) (n int) {
		if err := s.R.QueryRow(`SELECT count(*) FROM acme_restart_log WHERE name = ?`, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return
	}
	if count("a.example.com") != 2 {
		t.Error("deleting the domain row cleared its restart log")
	}
	mustExec(t, s.W, `DELETE FROM services WHERE id = 1`) // cascades b.example.com
	var n int
	if err := s.R.QueryRow(`SELECT count(*) FROM domains`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("domains left: %d %v", n, err)
	}
	if count("b.example.com") != 1 || count("a.example.com") != 2 {
		t.Error("deleting the service cleared a restart log")
	}
	// The table has no foreign key at all.
	var fk int
	if err := s.R.QueryRow(`SELECT count(*) FROM pragma_foreign_key_list('acme_restart_log')`).Scan(&fk); err != nil || fk != 0 {
		t.Errorf("acme_restart_log has %d foreign keys (%v)", fk, err)
	}
}

func TestDomainsCascadeWithTheService(t *testing.T) {
	s := seedService(t)
	insDomain(t, s, "a.example.com", "app", 1, "cert_source='upload'")
	insDomain(t, s, "panel.example.com", "panel", nil, "")
	mustExec(t, s.W, `INSERT INTO domain_certificates(domain_id, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
		VALUES (1, 'c', x'01', 'ab', 'ca', '[]', ?, ?, 0, 'user', '1', ?)`, ts, ts, ts)
	wantErr(t, s, "a certificate for a domain that does not exist", `INSERT INTO domain_certificates(domain_id, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
		VALUES (99, 'c', x'01', 'ab', 'ca', '[]', ?, ?, 0, 'user', '1', ?)`, ts, ts, ts)
	wantErr(t, s, "a second certificate for one domain", `INSERT INTO domain_certificates(domain_id, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
		VALUES (1, 'c', x'01', 'ab', 'ca', '[]', ?, ?, 0, 'user', '1', ?)`, ts, ts, ts)
	wantErr(t, s, "cloudflare_origin 2", `UPDATE domain_certificates SET cloudflare_origin = 2`)
	mustExec(t, s.W, `DELETE FROM services WHERE id = 1`)
	var d, c, p int
	if err := s.R.QueryRow(`SELECT (SELECT count(*) FROM domains WHERE kind = 'app'), (SELECT count(*) FROM domain_certificates), (SELECT count(*) FROM domains WHERE kind = 'panel')`).Scan(&d, &c, &p); err != nil {
		t.Fatal(err)
	}
	if d != 0 || c != 0 || p != 1 {
		t.Errorf("after deleting the service: app domains %d, certificates %d, panel domains %d", d, c, p)
	}
}

func TestKeyLostAndPutRefusedOnlyForUploadDomains(t *testing.T) {
	s := seedService(t)
	insDomain(t, s, "a.example.com", "app", 1, "")
	insDomain(t, s, "u.example.com", "app", 1, "cert_source='upload'")
	insDomain(t, s, "panel.example.com", "panel", nil, "")
	for _, q := range []string{
		`UPDATE domains SET cert_key_lost = 1 WHERE name = 'a.example.com'`,
		`UPDATE domains SET cert_put_refused = 1 WHERE name = 'a.example.com'`,
		`UPDATE domains SET cert_key_lost = 1 WHERE kind = 'panel'`,
		`INSERT INTO domains(name, kind, service_id, cert_key_lost, created_at) VALUES ('b.example.com', 'app', 1, 1, '` + ts + `')`,
	} {
		wantErr(t, s, q, q)
	}
	mustExec(t, s.W, `UPDATE domains SET cert_key_lost = 1, cert_put_refused = 1 WHERE name = 'u.example.com'`)
	// Switching an uploaded domain that carries the flags to automatic needs them cleared in the same statement.
	wantErr(t, s, "switch with flags", `UPDATE domains SET cert_source = 'acme' WHERE name = 'u.example.com'`)
	mustExec(t, s.W, `UPDATE domains SET cert_source = 'acme', cert_key_lost = 0, cert_put_refused = 0 WHERE name = 'u.example.com'`)
}

func TestDomainNameIsNeverEdited(t *testing.T) {
	s := seedService(t)
	insDomain(t, s, "a.example.com", "app", 1, "")
	wantErr(t, s, "rename", `UPDATE domains SET name = 'b.example.com' WHERE name = 'a.example.com'`)
	wantErr(t, s, "rename to itself", `UPDATE domains SET name = name`)
	mustExec(t, s.W, `UPDATE domains SET route_error = 'x' WHERE name = 'a.example.com'`)
}

func TestCertificateRowsOnlyForUploadAppDomains(t *testing.T) {
	s := seedService(t)
	insDomain(t, s, "a.example.com", "app", 1, "")
	insDomain(t, s, "u.example.com", "app", 1, "cert_source='upload'")
	insDomain(t, s, "panel.example.com", "panel", nil, "")
	ins := `INSERT INTO domain_certificates(domain_id, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
		VALUES (?, 'c', x'01', 'ab', 'ca', '[]', '` + ts + `', '` + ts + `', 0, 'user', '1', '` + ts + `')`
	for _, id := range []int{1, 3, 99} {
		if _, err := s.W.Exec(ins, id); err == nil {
			t.Errorf("a certificate row for domain %d was accepted", id)
		}
	}
	mustExec(t, s.W, ins, 2)
	wantErr(t, s, "switch to automatic with the certificate row present", `UPDATE domains SET cert_source = 'acme' WHERE name = 'u.example.com'`)
	mustExec(t, s.W, `DELETE FROM domain_certificates`)
	mustExec(t, s.W, `UPDATE domains SET cert_source = 'acme' WHERE name = 'u.example.com'`)
}
