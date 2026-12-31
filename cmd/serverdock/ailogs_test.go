package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/reqlog"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

type saidAll string

func (s saidAll) Logs(context.Context, string, int) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(string(s))), nil
}
func (s saidAll) LogsOnce(ctx context.Context, c string, n int) (io.ReadCloser, error) {
	return s.Logs(ctx, c, n)
}

// sealedEveryColumn puts a value of its own into every column of secretbox.AppColumns, sealed
// as the product seals it. It returns the values to look for, by column, and what an app
// could print of them.
func sealedEveryColumn(t *testing.T, st *store.Store, box *secretbox.Box) (map[string][]string, []string) {
	t.Helper()
	marks := map[string][]string{}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.W.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	seal := func(column, aad, plain string, values ...string) []byte {
		t.Helper()
		ct, err := box.Seal(aad, []byte(plain))
		if err != nil {
			t.Fatal(err)
		}
		marks[column] = append(marks[column], values...)
		return ct
	}
	one := func(column, aad, value string) []byte { return seal(column, aad, value, value) }
	var user int64
	if err := st.R.QueryRow(`SELECT min(id) FROM users`).Scan(&user); err != nil {
		t.Fatal(err)
	}
	const hookID = "abcdefghijklmnopqrstuvwx"

	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'demo', 'x')`)
	exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 'web', 'registry.example.test/web:1', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x')`)
	exec(`INSERT INTO service_env_versions(id, service_id, version, ciphertext, names_json, actor_kind, actor_id, created_at) VALUES (1, 1, 1, ?, '["TOKEN"]', 'user', '1', 'x')`,
		seal("service_env_versions.ciphertext", "service_env_versions/1/v1", `{"v":1,"vars":[{"name":"TOKEN","value":"env-value-sentinel","secret":true}]}`, "env-value-sentinel"))
	exec(`INSERT INTO service_file_versions(id, service_id, version, ciphertext, paths_json, actor_kind, actor_id, created_at) VALUES (1, 1, 1, ?, '["/etc/s"]', 'user', '1', 'x')`,
		seal("service_file_versions.ciphertext", "service_file_versions/1/v1", `{"v":1,"files":[{"path":"/etc/s","mode":292,"content":"[db]\nkey = file-value-sentinel\n","secret":true}]}`, "file-value-sentinel"))
	exec(`INSERT INTO shared_env_versions(id, project_id, scope, ciphertext, names_json, actor_kind, actor_id, created_at) VALUES (1, 1, 'project', ?, '["PW"]', 'user', '1', 'x')`,
		seal("shared_env_versions.ciphertext", "shared_env_versions/1/project", `{"v":1,"vars":[{"name":"PW","value":"shared-value-sentinel","secret":true}]}`, "shared-value-sentinel"))
	// A version from before a change: no service and no deploy names it.
	exec(`INSERT INTO service_env_versions(id, service_id, version, ciphertext, names_json, actor_kind, actor_id, created_at) VALUES (2, 1, 2, ?, '["TOKEN"]', 'user', '1', 'x')`,
		seal("service_env_versions.ciphertext", "service_env_versions/1/v2", `{"v":1,"vars":[{"name":"TOKEN","value":"older-value-sentinel","secret":true}]}`, "older-value-sentinel"))
	exec(`UPDATE services SET env_version_id = 1, file_version_id = 1 WHERE id = 1`)
	// A build and a volume copy, so that the tools that tell of them have something to tell.
	exec(`INSERT INTO builds(service_id, number, status, reason, trigger, ref, actor_kind, actor_id, created_at) VALUES (1, 1, 'failed', 'a plain build reason', 'user', 'main', 'user', '1', '2026-12-01T00:00:00.000Z')`)
	exec(`INSERT INTO service_volumes(service_id, kind, name, target, created_at) VALUES (1, 'volume', 'data', '/data', 'x')`)
	exec(`INSERT INTO volume_backups(service_id, service_ref, volume, kind, mode, state, object_key, error, started_at) VALUES (1, 'demo/web', 'data', 'manual', 'stop', 'failed', 'k', 'a plain copy error', '2026-12-01T00:00:00.000Z')`)
	exec(`INSERT INTO registries(host, username, secret, created_at, updated_at) VALUES ('registry.example.test', 'ci', ?, 'x', 'x')`,
		one("registries.secret", "registries/registry.example.test/secret", "registry-value-sentinel"))
	exec(`INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (1, 'postgres', 'app', 'app', 'x')`)
	exec(`INSERT INTO database_readers(service_id, account, password_enc, created_at) VALUES (1, 'serverdock_reader', ?, 1)`,
		one("database_readers.password_enc", "database_readers/1/password_enc", "reader-value-sentinel"))
	exec(`INSERT INTO certificates(id, name, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
		VALUES (1, 'wild', 'c', ?, 's', 'i', '[]', 'x', 'x', 0, 'user', '1', 'x')`, one("certificates.key_ciphertext", "certificates/1/key", "certificate-key-sentinel"))
	exec(`INSERT INTO domains(id, name, kind, service_id, cert_source, created_at) VALUES (2, 'old.example.com', 'app', 1, 'upload', 'x')`)
	exec(`INSERT INTO domain_certificates(domain_id, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
		VALUES (2, 'c', ?, 's', 'i', '[]', 'x', 'x', 0, 'user', '1', 'x')`, one("domain_certificates.key_ciphertext", "domain_certificates/old.example.com/key", "domain-key-sentinel"))
	exec(`INSERT INTO git_credentials(id, name, host, username, token, created_at, updated_at) VALUES (4, 'g', 'h', 'u', ?, 'x', 'x')`,
		one("git_credentials.token", "git_credentials/4/token", "git-value-sentinel"))
	exec(`INSERT INTO webhooks(public_id, service_id, secret, created_at) VALUES ('abc', 1, ?, 'x')`, one("webhooks.secret", "webhooks/abc/secret", "webhook-value-sentinel"))
	exec(`INSERT INTO github_app(id, app_id, slug, html_url, client_id, private_key, webhook_secret, client_secret, created_at) VALUES (1, 77, 's', 'u', 'c', ?, ?, ?, 'x')`,
		one("github_app.private_key", "github_app/77/private_key", "app-private-sentinel"),
		one("github_app.webhook_secret", "github_app/77/webhook_secret", "app-webhook-sentinel"),
		one("github_app.client_secret", "github_app/77/client_secret", "app-client-sentinel"))
	exec(`INSERT INTO backup_target(id, endpoint, region, bucket, access_key, secret, updated_at) VALUES (1, 'https://h', 'r', 'b', 'a', ?, 'x')`,
		one("backup_target.secret", "backup_target/secret", "old-target-sentinel"))
	exec(`INSERT INTO backup_targets(id, name, kind, settings_json, secret, marker, place_since, created_at, updated_at) VALUES (3, 'nas', 'sftp', '{}', ?, 'm', 'x', 'x', 'x')`,
		seal("backup_targets.secret", "backup_targets/3/secret", `{"password":"target-password-sentinel","secret_key":"target-key-sentinel"}`, "target-password-sentinel", "target-key-sentinel"))
	exec(`INSERT INTO notify_channels(name, kind, config_json, secret, created_at, updated_at) VALUES ('ops', 'webhook', '{}', ?, 1, 1)`,
		seal("notify_channels.secret", "notify_channels/ops", `{"url":"https://h.example/notify-url-sentinel","signing_key":"notify-key-sentinel"}`, "notify-url-sentinel", "notify-key-sentinel"))
	exec(`INSERT INTO dns_zones(id, name, cf_zone_id, cf_account_id, token, state, created_at, updated_at) VALUES (5, 'example.net', 'z', 'a', ?, 'ok', 'x', 'x')`,
		one("dns_zones.token", "dns_zones/5/token", "zone-token-sentinel"))
	exec(`INSERT INTO tunnels(id, cf_account_id, cf_tunnel_id, name, secret, state, created_at, updated_at) VALUES (6, 'a', 't', 'n', ?, 'on', 'x', 'x')`,
		one("tunnels.secret", "tunnels/6/secret", "tunnel-value-sentinel"))
	exec(`INSERT INTO cf_analytics(id, label, zone_id, token, created_at, updated_at) VALUES (7, 'l', '0123456789abcdef0123456789abcdef', ?, 1, 1)`,
		one("cf_analytics.token", "cf_analytics/7/token", "analytics-token-sentinel"))
	sum := strings.Repeat("a", 64)
	exec(`INSERT INTO service_config_files(service_id, sha256, body, created_at) VALUES (1, ?, ?, 'x')`, sum,
		seal("service_config_files.body", "service_config_files/1/"+sum+"/body", "[build]\ncontext = \"config-file-sentinel\"\n", "config-file-sentinel"))
	exec(`INSERT INTO compose_stacks(project_id, applied, source, applied_at) VALUES (1, ?, 'file', 'x')`,
		seal("compose_stacks.applied", "compose_stacks/1/applied", `{"v":1,"services":{"web":{"vals":{"env.PW":"stack-value-sentinel"}}}}`, "stack-value-sentinel"))
	exec(`INSERT INTO preview_settings(project_id, enabled, provider, repo_url, base_domain, env, hook_public_id, hook_secret, created_at, updated_at)
		VALUES (1, 0, 'gitea', 'r', 'p.example.com', ?, ?, ?, 'x', 'x')`,
		seal("preview_settings.env", "preview_settings/1/env", `{"web":[{"name":"K","value":"preview-env-sentinel","secret":true}]}`, "preview-env-sentinel"),
		hookID, one("preview_settings.hook_secret", "preview_settings/"+hookID+"/hook_secret", "preview-hook-sentinel"))
	exec(`INSERT INTO previews(id, base_project, number, state, fork, head_ref, head_sha, event_at, read_sha, compose_file, provider, status_host, status_repo, expires_at, created_at, updated_at, closed_at)
		VALUES (9, 'demo', 1, 'closed', 0, 'b', ?1, 'x', ?1, ?2, 'gitea', 'h', 'a/b', 'x', 'x', 'x', 'x')`, strings.Repeat("b", 40),
		seal("previews.compose_file", "previews/9/compose_file", "services:\n  web:\n    environment:\n      TOKEN: compose-file-sentinel\n", "compose-file-sentinel"))
	exec(`INSERT INTO image_hooks(public_id, service_id, secret, created_at) VALUES (?, 1, ?, 'x')`, hookID,
		one("image_hooks.secret", "image_hooks/"+hookID+"/secret", "image-hook-sentinel"))
	exec(`INSERT INTO internal_ca(id, name, zones_json, root_pem, issuer_pem, issuer_key, state, not_after, created_at) VALUES (8, 'corp', '["corp.internal"]', 'r', 'i', ?, 'active', 'x', 'x')`,
		one("internal_ca.issuer_key", "internal_ca/8/issuer_key", "issuer-key-sentinel"))
	exec(`INSERT INTO movein(id, kind, report_json, sealed, created_by, created_at) VALUES (1, 'dokploy', '{}', ?, '1', 'x')`,
		one("movein.sealed", "movein/1/sealed", "move-value-sentinel"))
	exec(`INSERT INTO movein_groups(id, movein_id, name, position, state, sealed_choices, updated_at) VALUES (1, 1, 'shop', 0, 'chosen', ?, 'x')`,
		one("movein_groups.sealed_choices", "movein_groups/1/sealed_choices", "choice-value-sentinel"))
	exec(`INSERT INTO push_keys(id, public_key, private_enc, created_at) VALUES (1, zeroblob(65), ?, 1)`, one("push_keys.private_enc", "push_keys/1/private_enc", "push-key-sentinel"))
	exec(`INSERT INTO push_subscriptions(public_id, user_id, session_ref, endpoint_hash, sub_enc, provider, origin, label, created_at)
		VALUES (?, ?, 's', zeroblob(32), ?, 'google', 'o', 'phone', 1)`, hookID, user,
		seal("push_subscriptions.sub_enc", "push_subscriptions/"+hookID+"/sub_enc", `{"endpoint":"https://push.example/push-address-sentinel","keys":{"auth":"push-auth-sentinel"}}`, "push-address-sentinel", "push-auth-sentinel"))

	for _, c := range secretbox.AppColumns() {
		if len(marks[c.Table+"."+c.Column]) == 0 {
			t.Fatalf("%s.%s is not seeded: give it a value here", c.Table, c.Column)
		}
	}
	// What an app can hold, as it would print it. A secret config file is looked for by its
	// lines, here as everywhere in the panel.
	printed := []string{"env-value-sentinel", "key = file-value-sentinel", "registry-value-sentinel", "reader-value-sentinel", "older-value-sentinel"}
	return marks, printed
}

// engineWith is a fake Docker with one container of the app, whose output is out. Everything
// else is the plain fake engine's.
func engineWith(t *testing.T, install *string, cid string, out []string) string {
	t.Helper()
	plain, _ := startFakeEngine(t, `[]`)
	rest := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.Out.URL.Scheme, r.Out.URL.Host = "http", "docker" },
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", plain)
		}}, FlushInterval: -1, ErrorLog: slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)}
	dir, err := os.MkdirTemp("", "sdl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	labels := func() string {
		return fmt.Sprintf(`{"serverdock.managed":"1","serverdock.instance":%q,"serverdock.project":"1","serverdock.service":"1","serverdock.deploy":"1","serverdock.attempt":"1"}`, *install)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v"), "/")
		switch path {
		case "containers/json":
			_, _ = fmt.Fprintf(w, `[{"Id":%q,"Names":["/web"],"State":"running","Labels":%s}]`, cid, labels())
		case "containers/" + cid + "/json":
			_, _ = fmt.Fprintf(w, `{"Id":%q,"Name":"/web","State":{"Status":"running","Running":true},"Config":{"Tty":true,"Labels":%s},"NetworkSettings":{"Networks":{}}}`, cid, labels())
		case "containers/" + cid + "/logs":
			for _, line := range append([]string{"the end of a longer line"}, out...) {
				if r.URL.Query().Get("timestamps") == "1" {
					_, _ = io.WriteString(w, time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")+" ")
				}
				_, _ = io.WriteString(w, line+"\n")
			}
		default:
			rest.ServeHTTP(w, r)
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return sock
}

// forms are the ways a value could be written in an answer: as it is, in hex, and in base64 of
// both alphabets at each of the three places it can start in a longer encoded text.
func forms(v string) []string {
	out := []string{v, hex.EncodeToString([]byte(v))}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		for before, skip := range []int{0, 2, 3} {
			s := enc.EncodeToString(append(make([]byte, before), v...))
			out = append(out, s[skip:8*(before+len(v))/6])
		}
	}
	return out
}

// Plan 0047 step 7: with a value seeded in every column of secretbox.AppColumns, every tool of
// the running server is called, by a token that may ask for changes and read logs, and no
// answer and no audit row holds any of them.
func TestNoSealedValueLeavesThroughAnyMCPTool(t *testing.T) {
	a := seedAdmin(t)
	ctx := context.Background()
	st, err := store.Open(ctx, a.data)
	if err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(secretbox.KeyPath(a.data))
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	marks, printed := sealedEveryColumn(t, st, box)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.W.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	cid := strings.Repeat("c", 64)
	said := []string{"values: " + printed[0] + " and " + printed[2] + " and " + printed[3] + " and " + printed[4] + " end", printed[1], "a plain line"}
	// And every value an app can hold in its encoded forms, alone and as "user:secret".
	for _, v := range []string{printed[0], "file-value-sentinel", printed[2], printed[3], printed[4]} {
		for _, f := range append(forms(v)[1:], url.QueryEscape("p w:"+v), base64.StdEncoding.EncodeToString([]byte("user:"+v)),
			base64.StdEncoding.EncodeToString([]byte("u:"+v)), base64.URLEncoding.EncodeToString([]byte("x"+v+"y"))) {
			said = append(said, "encoded "+f+" end")
		}
	}
	exec(`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, ip, status, actor_kind, actor_id, created_at) VALUES (1, 1, 1, 'deploy', '{"env_version_id":1,"file_version_id":1}', '10.250.0.2', 'succeeded', 'user', '1', '2026-12-01T00:00:00.000Z')`)
	exec(`UPDATE services SET active_deploy_id = 1 WHERE id = 1`)
	exec(`INSERT INTO app_guard(service_id, log_mode, log_days, created_at, updated_at) VALUES (1, 'all', 7, 1, 1)`)
	// Several tokens of the same kind, so that the limit a minute does not make the test wait.
	var tokens []string
	for i := range 12 {
		token := "sd_" + strings.Repeat(string(rune('a'+i)), 43)
		hash := sha256.Sum256([]byte(token))
		exec(`INSERT INTO api_tokens(id, user_id, name, prefix, hash, scope, created_at, expires_at, can_propose, can_read_logs) VALUES (?, (SELECT min(id) FROM users), 'ai', 'p', ?, 'read', 1, 99999999999, 1, 1)`, 70+i, hash[:])
		exec(`INSERT INTO token_log_projects(token_id, project_id) VALUES (?, 1)`, 70+i)
		tokens = append(tokens, token)
	}
	// The kept deploy log still holds the raw values: only the read removes them.
	kept := &deploy.DeployLogs{Root: filepath.Join(a.data, "deploy-logs"), DB: st, Src: saidAll(strings.Join(said, "\n") + "\n"), Log: slog.New(slog.DiscardHandler)}
	if err := kept.Keep(ctx, 1, cid); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	install := new(string)
	*install, _ = readMeta(t, a.data, "install_id")
	sock := engineWith(t, install, cid, said)
	addrs, stop := startServer(t, serverConfig{Data: a.data, ControlSocket: shortSock(t), DockerSocket: sock, Proxy: true,
		Listen: testbinFree(t), HTTPSListen: testbinFree(t), AppSubnet: "10.77.0.0/24"})
	defer func() {
		if err := stop(); err != nil {
			t.Error(err)
		}
		proxy.CloseRequestLogs()
	}()
	waitFor(t, "the route gate", func() bool { return addrs.routes.Ready() })

	id := fmt.Sprintf("%08x", time.Now().Unix()) + strings.Repeat("e", 24)
	logs := proxy.RequestLogs(a.data)
	if !logs.Admit(1, reqlog.OK, 1, 7) {
		t.Fatal("the request was not admitted")
	}
	entry := reqlog.Entry{Time: time.Now().UnixMilli(), ID: id, Method: "GET", Status: 200, Path: "/k/" + printed[0], Via: "direct"}
	logs.Append(1, entry.AppendLine(nil))
	logs.Flush(1)

	client := &http.Client{Timeout: 30 * time.Second, Transport: xffTransport{&http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", addrs.Control)
	}}}}
	var answers []string
	used := 0
	rpc := func(method string, params any) (map[string]any, string) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		u := url.URL{Scheme: "http", Host: "127.0.0.1", Path: "/mcp"}
		for {
			req, err := http.NewRequest(http.MethodPost, u.String(), strings.NewReader(string(body)))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+tokens[used%len(tokens)])
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusTooManyRequests && used < 20*len(tokens) {
				used++
				time.Sleep(50 * time.Millisecond)
				continue
			}
			answers = append(answers, string(raw))
			var out map[string]any
			if json.Unmarshal(raw, &out) != nil {
				t.Fatalf("%s: %d %s", method, resp.StatusCode, raw)
			}
			return out, string(raw)
		}
	}
	worked := map[string]string{}
	call := func(name string, args map[string]any) {
		t.Helper()
		out, raw := rpc("tools/call", map[string]any{"name": name, "arguments": args})
		if res, ok := out["result"].(map[string]any); ok && res["isError"] != true {
			worked[name] = raw
		}
	}
	rpc("initialize", map[string]any{"protocolVersion": "2025-06-18"})
	list, _ := rpc("tools/list", map[string]any{})
	tools, _ := list["result"].(map[string]any)["tools"].([]any)
	// What an argument of each name is given.
	value := map[string]any{"service": "demo/web", "project": "demo", "app": "web", "name": "demo", "environment": "demo", "server": "local",
		"number": 1, "id": id, "domain": "old.example.com", "services": []string{"demo/web"}, "request": 1, "action": "services.restart"}
	var names []string
	for _, x := range tools {
		tool := x.(map[string]any)
		name := tool["name"].(string)
		names = append(names, name)
		schema, _ := tool["inputSchema"].(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		required, _ := schema["required"].([]any)
		few, every := map[string]any{}, map[string]any{}
		for _, r := range required {
			few[r.(string)] = value[r.(string)]
		}
		for p := range props {
			if v, ok := value[p]; ok {
				every[p] = v
			}
			// A number where the tool takes a number.
			if kind, _ := props[p].(map[string]any)["type"].(string); kind == "integer" {
				few[p], every[p] = 1, 1
			}
		}
		for _, args := range []map[string]any{{}, few, every} {
			switch name {
			case "search_logs", "deploy_log", "trace_request": // ten a minute: each once, below
			default:
				call(name, args)
			}
		}
		for _, one := range []string{"service", "name", "id"} {
			if p, ok := props[one].(map[string]any); ok && len(required) <= 1 {
				if p["type"] == "integer" {
					call(name, map[string]any{one: 1})
				} else {
					call(name, map[string]any{one: value[one]})
				}
			}
		}
	}
	call("certificates_get", map[string]any{"name": "wild"})
	call("templates_get", map[string]any{"template": "uptime-kuma"})
	call("volumes_backups", map[string]any{"service": "demo/web", "volume": "data"})
	call("builds_get", map[string]any{"service": "demo/web", "number": 1})
	call("search_logs", map[string]any{"project": "demo"})
	call("deploy_log", map[string]any{"project": "demo", "app": "web", "number": 1})
	call("trace_request", map[string]any{"id": id})
	call("describe_change", map[string]any{"action": "services.restart"})
	call("propose_change", map[string]any{"action": "services.restart", "input": map[string]any{"service": "demo/web"}, "reason": "a test"})
	call("describe_change", map[string]any{"request": 1})

	// The tools that matter here did answer: a test of errors alone would prove nothing.
	sort.Strings(names)
	var silent []string
	for _, n := range names {
		if worked[n] == "" {
			silent = append(silent, n)
		}
	}
	// These need what a fake Docker has not got (a server, an image list). A tool that joins
	// them unnoticed would be one that nobody looked into.
	if want := []string{"servers_get", "services_versions", "templates_status"}; !slices.Equal(silent, want) {
		t.Errorf("tools without an answer: %v, want %v", silent, want)
	}
	for n, text := range map[string]string{"builds_get": "a plain build reason", "volumes_backups": "a plain copy error"} {
		if !strings.Contains(worked[n], text) {
			t.Errorf("%s did not tell of what was seeded: %s", n, worked[n])
		}
	}
	for _, n := range []string{"search_logs", "deploy_log", "trace_request", "propose_change", "describe_change", "services_get", "services_list", "deploys_get", "deploys_list", "projects_list"} {
		if worked[n] == "" {
			t.Errorf("%s gave no answer", n)
		}
	}
	for _, n := range []string{"search_logs", "deploy_log", "trace_request"} {
		if !strings.Contains(worked[n], "[redacted]") || n != "trace_request" && !strings.Contains(worked[n], "a plain line") {
			t.Errorf("%s gave no cleaned lines: %s", n, worked[n])
		}
	}

	all := strings.Join(answers, "\n")
	ro, err := store.OpenReadOnly(a.data, readOnlyOptions(a.data))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ro.Close() }()
	var audited string
	if err := ro.DB.QueryRow(`SELECT group_concat(action || ' ' || target || ' ' || ifnull(args_json, '') || ' ' || ifnull(error, ''), char(10)) FROM audit_log`).Scan(&audited); err != nil {
		t.Fatal(err)
	}
	for column, values := range marks {
		for _, v := range values {
			for _, f := range forms(v) {
				if strings.Contains(all, f) {
					i := strings.Index(all, f)
					t.Errorf("%s left through a tool: %s", column, all[max(i-300, 0):min(i+100, len(all))])
				}
				if strings.Contains(audited, f) {
					t.Errorf("%s is in the audit", column)
				}
			}
		}
	}
}
