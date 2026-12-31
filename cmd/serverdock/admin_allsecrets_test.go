package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0041 step 41-A3: with every column of secretbox.AppColumns() holding a ciphertext, and a
// wildcard that uses an uploaded certificate, a reset without the key leaves no ciphertext and
// makes a new key. A new column fails here until it is seeded.
func TestAdminResetLeavesNoCiphertextOfAnyAppColumn(t *testing.T) {
	a := seedAdmin(t)
	seedAppSecrets(t, a.data)
	st, err := store.Open(context.Background(), a.data)
	if err != nil {
		t.Fatal(err)
	}
	// What a column holds does not matter to the reset: it is never opened.
	ct := []byte("sealed-under-the-key-that-is-lost")
	for _, q := range []string{
		`INSERT INTO certificates(id, name, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
			VALUES (1, 'wild', 'c', ?, 's', 'i', '[]', 'x', 'x', 0, 'user', '1', 'x')`,
		`INSERT INTO domains(id, name, kind, service_id, cert_source, certificate_id, created_at) VALUES (1, '*.example.com', 'app', 1, 'upload', 1, 'x')`,
		`INSERT INTO domains(id, name, kind, service_id, cert_source, created_at) VALUES (2, 'old.example.com', 'app', 1, 'upload', 'x')`,
	} {
		args := []any{ct}
		if q[len("INSERT INTO "):][:len("domains")] == "domains" {
			args = nil
		}
		if _, err := st.W.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, q := range []string{
		`INSERT INTO domain_certificates(domain_id, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
			VALUES (2, 'c', ?, 's', 'i', '[]', 'x', 'x', 0, 'user', '1', 'x')`,
		`INSERT INTO shared_env_versions(id, project_id, scope, ciphertext, names_json, actor_kind, actor_id, created_at) VALUES (1, 1, 'project', ?, '[]', 'user', '1', 'x')`,
		`INSERT INTO git_credentials(name, host, username, token, created_at, updated_at) VALUES ('g', 'h', 'u', ?, 'x', 'x')`,
		`INSERT INTO webhooks(public_id, service_id, secret, created_at) VALUES ('p', 1, ?, 'x')`,
		`INSERT INTO github_app(id, app_id, slug, html_url, client_id, private_key, webhook_secret, client_secret, created_at) VALUES (1, 1, 's', 'u', 'c', ?1, ?1, ?1, 'x')`,
		`INSERT INTO backup_target(id, endpoint, region, bucket, access_key, secret, updated_at) VALUES (1, 'https://h', 'r', 'b', 'a', ?, 'x')`,
		`INSERT INTO backup_targets(name, kind, settings_json, secret, marker, place_since, created_at, updated_at) VALUES ('nas', 'sftp', '{}', ?, 'm', 'x', 'x', 'x')`,
		`INSERT INTO notify_channels(name, kind, config_json, secret, created_at, updated_at) VALUES ('n', 'webhook', '{}', ?, 1, 1)`,
		`INSERT INTO dns_zones(name, cf_zone_id, cf_account_id, token, state, created_at, updated_at) VALUES ('example.com', 'z', 'a', ?, 'ok', 'x', 'x')`,
		`INSERT INTO tunnels(cf_account_id, cf_tunnel_id, name, secret, state, created_at, updated_at) VALUES ('a', 't', 'n', ?, 'on', 'x', 'x')`,
		`INSERT INTO cf_analytics(label, zone_id, token, created_at, updated_at) VALUES ('l', '0123456789abcdef0123456789abcdef', ?, 1, 1)`,
		`INSERT INTO service_config_files(service_id, sha256, body, created_at) VALUES (1, '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', ?, 'x')`,
		`INSERT INTO compose_stacks(project_id, applied, source, applied_at) VALUES (1, ?, 'file', 'x')`,
		`INSERT INTO preview_settings(project_id, enabled, provider, repo_url, base_domain, env, hook_public_id, hook_secret, created_at, updated_at)
			VALUES (1, 1, 'gitea', 'r', 'p.example.com', ?1, 'abcdefghijklmnopqrstuvwx', ?1, 'x', 'x')`,
		`INSERT INTO previews(base_project, number, state, fork, head_ref, head_sha, event_at, read_sha, compose_file, provider, status_host, status_repo, expires_at, created_at, updated_at)
			VALUES ('demo', 3, 'creating', 0, 'b', 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', 'x', 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', ?, 'gitea', 'h', 'a/b', 'x', 'x', 'x')`,
		`INSERT INTO image_hooks(public_id, service_id, secret, created_at) VALUES ('abcdefghijklmnopqrstuvwx', 1, ?, 'x')`,
		`INSERT INTO internal_ca(name, zones_json, root_pem, issuer_pem, issuer_key, state, not_after, created_at) VALUES ('corp', '["corp.internal"]', 'r', 'i', ?, 'active', 'x', 'x')`,
		`INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (1, 'postgres', 'app', 'app', 'x')`,
		`INSERT INTO database_readers(service_id, account, password_enc, created_at) VALUES (1, 'serverdock_reader', ?, 1)`,
		`INSERT INTO movein(kind, report_json, sealed, created_by, created_at) VALUES ('dokploy', '{"looked_at":"x","records":{"migration":1},"answers":{"lost-host.example.com":{}}}', ?, '1', 'x')`,
		`INSERT INTO movein_groups(movein_id, name, position, state, choices_json, sealed_choices, updated_at) SELECT id, 'shop', 0, 'chosen', '{}', ?, 'x' FROM movein`,
		`INSERT INTO push_keys(id, public_key, private_enc, created_at) VALUES (1, zeroblob(65), ?, 1)`,
		`INSERT INTO push_subscriptions(public_id, user_id, session_ref, endpoint_hash, sub_enc, provider, origin, label, created_at)
			VALUES ('abcdefghijklmnopqrstuvwx', (SELECT min(id) FROM users), 's', zeroblob(32), ?, 'google', 'o', 'phone', 1)`,
	} {
		if _, err := st.W.Exec(q, ct); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	st.Close()
	held := func(c secretbox.Column) string {
		return dbString(t, a.data, `SELECT CAST(count(`+c.Column+`) AS TEXT) FROM `+c.Table)
	}
	for _, c := range secretbox.AppColumns() {
		if held(c) == "0" {
			t.Errorf("%s.%s is not seeded", c.Table, c.Column)
		}
	}
	if err := os.Remove(secretbox.KeyPath(a.data)); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runReset(t, a.data, "--yes", "--forget-app-secrets")
	if code != 0 {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	for _, want := range []string{"read Compose file of demo", "CI deploy hook of demo/web", "previews of 1 project(s) switched off", "1 CI deploy hook(s) deleted", "key of the internal CA corp", "the key of 1 internal CA(s) deleted"} {
		if !strings.Contains(out, want) {
			t.Errorf("%q is not said:\n%s", want, out)
		}
	}
	if got := dbString(t, a.data, `SELECT enabled || '/' || (SELECT quote(read_sha) FROM previews) || '/' || (SELECT count(*) FROM image_hooks) FROM preview_settings`); got != "0/NULL/0" {
		t.Errorf("previews after the reset: %s", got)
	}
	if got := dbString(t, a.data, `SELECT report_json || '/' || quote(sealed) FROM movein`); got != `{"looked_at":"x"}/NULL` {
		t.Errorf("another panel's records after the reset: %s", got)
	}
	if got := dbString(t, a.data, `SELECT state || '/' || quote(issuer_key) FROM internal_ca`); got != "lost/NULL" {
		t.Errorf("the internal CA after the reset: %s", got)
	}
	if !strings.Contains(out, "backup target nas") || dbCount(t, a.data, `SELECT count(*) FROM backup_targets`) != 1 {
		t.Errorf("the backup target must be named and its row kept:\n%s", out)
	}
	for _, c := range secretbox.AppColumns() {
		if n := held(c); n != "0" {
			t.Errorf("%s.%s still holds %s ciphertext(s)", c.Table, c.Column, n)
		}
	}
	if fi, err := os.Stat(secretbox.KeyPath(a.data)); err != nil || fi.Size() == 0 {
		t.Error("no new key:", err)
	}
	if got := dbString(t, a.data, `SELECT name || '/' || CAST(cert_key_lost AS TEXT) FROM domains WHERE id = 1`); got != "*.example.com/1" {
		t.Errorf("the wildcard %q", got)
	}
}
