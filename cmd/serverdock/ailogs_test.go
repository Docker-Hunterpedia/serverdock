package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/mcp"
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

// The log tools as they are wired (plan 0047): an app that prints every value ServerDock
// keeps sealed for it gets none of them out through any log tool.
func TestNoSealedValueOfAnAppLeavesThroughALogTool(t *testing.T) {
	a := seedAdmin(t)
	seedAppSecrets(t, a.data)
	ctx := context.Background()
	st, err := store.Open(ctx, a.data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	key, err := os.ReadFile(secretbox.KeyPath(a.data))
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := box.Seal("database_readers/1/password_enc", []byte("reader-sentinel-password"))
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.W.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`UPDATE services SET image_ref = 'registry.example.test/web:1' WHERE id = 1`)
	exec(`INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (1, 'postgres', 'app', 'app', 'x')`)
	exec(`INSERT INTO database_readers(service_id, account, password_enc, created_at) VALUES (1, 'serverdock_reader', ?, 1)`, reader)
	exec(`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, ip, status, actor_kind, actor_id, created_at) VALUES (1, 1, 1, 'deploy', '{"env_version_id":2,"file_version_id":1}', '10.250.0.2', 'succeeded', 'user', '1', 'x')`)
	exec(`UPDATE services SET active_deploy_id = 1 WHERE id = 1`)
	exec(`INSERT INTO api_tokens(id, user_id, name, prefix, hash, scope, created_at, expires_at, can_read_logs) VALUES (77, (SELECT min(id) FROM users), 'ai', 'p', x'0077', 'read', 1, 99999999999, 1)`)
	exec(`INSERT INTO token_log_projects(token_id, project_id) VALUES (77, 1)`)

	secrets := []string{"secret-sentinel-value", "file-sentinel-value", appRegPass, "reader-sentinel-password"}
	// A secret config file is looked for by its lines, here as everywhere in the panel.
	printed := saidAll("values: secret-sentinel-value and " + appRegPass + " and reader-sentinel-password end\npass = file-sentinel-value\nplain-sentinel-value\n")
	routes := deploy.NewRoutes(st, nil, nil)
	cid := strings.Repeat("c", 64)
	routes.Track(deploy.Container{ID: cid, Service: 1, Deploy: 1, State: deploy.StateRunning, IP: "10.250.0.2"})
	noSecrets := func(dl *deploy.DeployLogs) *deploy.DeployLogs {
		dl.Secrets = (&deploy.Secrets{DB: st, Box: box}).For
		return dl
	}
	// The kept log is written as it would be before the neighbour's secrets were known to it.
	logs := &deploy.DeployLogs{Root: filepath.Join(t.TempDir(), "deploy-logs"), DB: st, Src: printed, Log: slog.New(slog.DiscardHandler)}
	if err := logs.Keep(ctx, 1, cid); err != nil {
		t.Fatal(err)
	}
	live := &deploy.LiveLogs{DB: st, Routes: routes, Src: printed, Deploys: noSecrets(logs)}
	al, err := audit.New(st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, slog.New(slog.DiscardHandler))
	cfg := mcp.Config{Actions: reg, Audit: al, Version: "test"}
	tr := newTracks()
	wireAILogs(tr, trackDeps{DB: st, Box: box, Auth: auth.NewStore(st, box, nil, auth.Options{}), LiveLogs: func() *deploy.LiveLogs { return live }})
	tr.MCP(&cfg)
	srv := mcp.New(cfg)
	for name, args := range map[string]string{"search_logs": `{"project":"demo"}`, "deploy_log": `{"project":"demo","app":"web","number":1}`, "trace_request": `{"id":"` + strings.Repeat("a", 32) + `"}`} {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req, 77, actions.RoleAdmin)
		got := rec.Body.String()
		for _, s := range secrets {
			if strings.Contains(got, s) {
				t.Errorf("%s gave %q: %s", name, s, got)
			}
		}
		if name != "trace_request" && !strings.Contains(got, "plain-sentinel-value") {
			t.Errorf("%s gave no lines: %s", name, got)
		}
	}
}
