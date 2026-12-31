package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0042: the bundle looks for a backup target's password and key in the journal.
func TestBundleLooksForBackupTargetSecrets(t *testing.T) {
	a := seedAdmin(t)
	key, err := os.ReadFile(secretbox.KeyPath(a.data))
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), a.data)
	if err != nil {
		t.Fatal(err)
	}
	for id, doc := range map[string]string{
		"3": `{"kind":"sftp","password":"target-password-sentinel"}`,
		"4": `{"kind":"sftp","private_key":"-----BEGIN KEY-----\ntargetkeysentinel0123456789\n-----END KEY-----\n"}`,
		"5": `{"kind":"s3","secret_key":"target-s3-sentinel"}`,
	} {
		sealed, err := box.Seal("backup_targets/"+id+"/secret", []byte(doc))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.W.Exec(`INSERT INTO backup_targets(id, name, kind, settings_json, secret, marker, place_since, created_at, updated_at)
			VALUES (?, ?, 'sftp', '{}', ?, '', 'x', 'x', 'x')`, id, "t"+id, sealed); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	vals, err := appSecretValues(a.data)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"target-password-sentinel", "targetkeysentinel0123456789", "target-s3-sentinel"} {
		if !slices.Contains(vals, want) {
			t.Errorf("%s is not looked for: %q", want, vals)
		}
	}
}

// Every sealed column has a decoder, so a new one cannot be forgotten. No exceptions: a column
// that must not be looked for needs its reason written in bundleDecoders.
func TestEverySealedColumnIsKnownToTheBundle(t *testing.T) {
	d := bundleDecoders()
	for _, c := range secretbox.SealedValues() {
		if d[c.Table+"."+c.Column] == nil {
			t.Errorf("%s.%s is sealed but the support bundle does not look for it", c.Table, c.Column)
		}
		delete(d, c.Table+"."+c.Column)
	}
	for name := range d {
		t.Errorf("%s has a decoder but is not a sealed column", name)
	}
}

// The columns that the bundle did not look for before, each through the real database; and a
// value that cannot be opened leaves the whole check, and so the journal, out.
func TestBundleLooksForEverySealedValue(t *testing.T) {
	a := seedAdmin(t)
	seedAppSecrets(t, a.data)
	key, err := os.ReadFile(secretbox.KeyPath(a.data))
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), a.data)
	if err != nil {
		t.Fatal(err)
	}
	seal := func(aad, v string) []byte {
		ct, err := box.Seal(aad, []byte(v))
		if err != nil {
			t.Fatal(err)
		}
		return ct
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.W.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`DELETE FROM git_credentials`)
	exec(`DELETE FROM webhooks`)
	exec(`DELETE FROM github_app`)
	exec(`DELETE FROM backup_target`)
	exec(`DELETE FROM notify_channels`)
	exec(`INSERT INTO git_credentials(id, name, host, username, token, created_at, updated_at) VALUES (4, 'g', 'h', 'u', ?, 'x', 'x')`,
		seal("git_credentials/4/token", "git-token-sentinel"))
	exec(`INSERT INTO webhooks(public_id, service_id, secret, created_at) VALUES ('abc', 1, ?, 'x')`, seal("webhooks/abc/secret", "webhook-sentinel"))
	exec(`INSERT INTO github_app(id, app_id, slug, html_url, client_id, private_key, webhook_secret, client_secret, created_at) VALUES (1, 77, 's', 'u', 'c', ?, ?, ?, 'x')`,
		seal("github_app/77/private_key", "-----BEGIN KEY-----\nappkeysentinel0123456789\n-----END KEY-----\n"),
		seal("github_app/77/webhook_secret", "app-hook-sentinel"), seal("github_app/77/client_secret", "app-client-sentinel"))
	exec(`INSERT INTO backup_target(id, endpoint, region, bucket, access_key, secret, updated_at) VALUES (1, 'e', 'r', 'b', 'a', ?, 'x')`,
		seal("backup_target/secret", "old-s3-sentinel"))
	exec(`INSERT INTO notify_channels(name, kind, config_json, secret, created_at, updated_at) VALUES ('ops', 'webhook', '{}', ?, 1, 1)`,
		seal("notify_channels/ops", `{"url":"https://h.example/notify-url-sentinel","signing_key":"notify-key-sentinel"}`))
	exec(`INSERT OR REPLACE INTO meta(key, value) VALUES ('state_backup_mac', ?)`,
		base64.StdEncoding.EncodeToString(seal("meta/state_backup_mac", "mac-key-sentinel")))
	var user int64
	if err := st.R.QueryRow(`SELECT id FROM users LIMIT 1`).Scan(&user); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE users SET totp_pending_seed = ? WHERE id = ?`, seal(fmt.Sprintf("users/%d/totp_pending_seed", user), "totp-seed-sentinel"), user)

	var service, project int64
	if err := st.R.QueryRow(`SELECT id, project_id FROM services LIMIT 1`).Scan(&service, &project); err != nil {
		t.Fatal(err)
	}
	sum := strings.Repeat("a", 64)
	exec(`INSERT INTO service_config_files(service_id, sha256, body, created_at) VALUES (?, ?, ?, 'x')`, service, sum,
		seal(fmt.Sprintf("service_config_files/%d/%s/body", service, sum), "[build]\ncontext = \"config-file-sentinel\"\n[app]\ncommand = [\"run\", 'literal-item-sentinel']\n[[x]]\ny = \"\"\"\ntable-item-sentinel\"\"\"\n"))
	exec(`INSERT INTO compose_stacks(project_id, applied, source, applied_at) VALUES (?, ?, 'file', 'x')`, project,
		seal(fmt.Sprintf("compose_stacks/%d/applied", project), "{\"v\":1,\"services\":{\"web\":{\"vals\":{\"env.PW\":\"s\\u0000stack-value-sentinel\",\"command\":\"[\\\"run\\\",\\\"--key=stack-command-sentinel\\\"]\"}}}}"))

	exec(`INSERT INTO preview_settings(project_id, provider, repo_url, base_domain, env, hook_public_id, hook_secret, created_at, updated_at)
		VALUES (?, 'gitea', 'r', 'p.example.com', ?, 'abcdefghijklmnopqrstuvwx', ?, 'x', 'x')`, project,
		seal(fmt.Sprintf("preview_settings/%d/env", project), `{"web":[{"name":"K","value":"preview-env-sentinel","secret":true},{"name":"P","value":"preview-plain-value"}]}`),
		seal("preview_settings/abcdefghijklmnopqrstuvwx/hook_secret", "preview-hook-sentinel"))
	exec(`INSERT INTO previews(id, base_project, number, state, fork, head_ref, head_sha, event_at, read_sha, compose_file, provider, status_host, status_repo, expires_at, created_at, updated_at)
		VALUES (9, 'demo', 1, 'creating', 0, 'b', ?1, 'x', ?1, ?2, 'gitea', 'h', 'a/b', 'x', 'x', 'x')`, strings.Repeat("b", 40),
		seal("previews/9/compose_file", "services:\n  web:\n    environment:\n      TOKEN: compose-file-sentinel\n"))
	exec(`INSERT INTO image_hooks(public_id, service_id, secret, created_at) VALUES ('abcdefghijklmnopqrstuvwx', ?, ?, 'x')`, service,
		seal("image_hooks/abcdefghijklmnopqrstuvwx/secret", "image-hook-sentinel"))
	exec(`INSERT INTO internal_ca(id, name, zones_json, root_pem, issuer_pem, issuer_key, state, not_after, created_at) VALUES (7, 'corp', '["corp.internal"]', 'r', 'i', ?, 'active', 'x', 'x')`,
		seal("internal_ca/7/issuer_key", "-----BEGIN KEY-----\nissuerkeysentinel0123456789\n-----END KEY-----\n"))

	// Plan 0047.
	exec(`INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'postgres', 'app', 'app', 'x')`, service)
	exec(`INSERT INTO database_readers(service_id, account, password_enc, created_at) VALUES (?, 'serverdock_reader', ?, 1)`, service,
		seal(fmt.Sprintf("database_readers/%d/password_enc", service), "reader-password-sentinel"))
	exec(`INSERT INTO push_keys(id, public_key, private_enc, created_at) VALUES (1, zeroblob(65), ?, 1)`, seal("push_keys/1/private_enc", "push-key-sentinel"))
	exec(`INSERT INTO push_subscriptions(public_id, user_id, session_ref, endpoint_hash, sub_enc, provider, origin, label, created_at)
		VALUES ('abcdefghijklmnopqrstuvwx', ?, 's', zeroblob(32), ?, 'google', 'o', 'phone', 1)`, user,
		seal("push_subscriptions/abcdefghijklmnopqrstuvwx/sub_enc", `{"endpoint":"https://push.example/push-address-sentinel","keys":{"auth":"push-auth-sentinel"},"more":["push-listed-sentinel"]}`))

	exec(`INSERT INTO movein(id, kind, report_json, sealed, created_by, created_at) VALUES (3, 'dokploy', '{}', ?, '1', 'x')`,
		seal("movein/3/sealed", `{"logins":[{"app_name":"a","user":"u","hash":"move-hash-sentinel"}],"schedules":[{"name":"n","command":"move-command-sentinel"}]}`))

	exec(`INSERT INTO movein_groups(id, movein_id, name, position, state, sealed_choices, updated_at) VALUES (5, 3, 'shop', 0, 'chosen', ?, 'x')`,
		seal("movein_groups/5/sealed_choices", `{"apps":{"a":{"values":{"K":"choice-value-sentinel"},"test_values":{"K":"choice-test-sentinel"},"login_hash":"choice-hash-sentinel"}}}`))

	vals, err := appSecretValues(a.data)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"move-hash-sentinel", "move-command-sentinel", "choice-value-sentinel", "choice-test-sentinel", "choice-hash-sentinel"} {
		if !slices.Contains(vals, want) {
			t.Errorf("%s is not looked for", want)
		}
	}
	if slices.Contains(vals, "preview-plain-value") {
		t.Error("a preview variable that is not secret is looked for")
	}
	for _, want := range []string{"reader-password-sentinel", "push-key-sentinel", "https://push.example/push-address-sentinel", "push-auth-sentinel", "push-listed-sentinel", "preview-env-sentinel", "preview-hook-sentinel", "compose-file-sentinel", "TOKEN: compose-file-sentinel", "image-hook-sentinel", "issuerkeysentinel0123456789", `context = "config-file-sentinel"`, "config-file-sentinel", "literal-item-sentinel", "table-item-sentinel", "stack-value-sentinel", "--key=stack-command-sentinel", "git-token-sentinel", "webhook-sentinel", "appkeysentinel0123456789", "app-hook-sentinel", "app-client-sentinel",
		"old-s3-sentinel", "https://h.example/notify-url-sentinel", "notify-key-sentinel",
		base64.StdEncoding.EncodeToString([]byte("mac-key-sentinel")), auth.TOTPSecret([]byte("totp-seed-sentinel"))} {
		if !slices.Contains(vals, want) {
			t.Errorf("%s is not looked for", want)
		}
	}

	exec(`UPDATE webhooks SET secret = x'00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff'`)
	if _, err := appSecretValues(a.data); err == nil || !strings.Contains(err.Error(), "webhooks.secret") {
		t.Fatalf("a value that cannot be opened: %v", err)
	}
	st.Close()
}

// Security: a Compose file that repeats a long text by aliases costs what its bytes cost, and
// the text is still looked for.
func TestBundleComposeFileWithAliases(t *testing.T) {
	doc := "a: &a \"" + strings.Repeat("alias-sentinel\\n", 100) + "\"\nb: &b [" + strings.Repeat("*a,", 60) + "*a]\nc: [" + strings.Repeat("*b,", 60) + "*b]\n"
	got, err := composeFileSecrets([]byte(doc))
	if err != nil || len(got) > 1000 || !slices.Contains(got, "alias-sentinel") {
		t.Fatal(err, len(got))
	}
}
