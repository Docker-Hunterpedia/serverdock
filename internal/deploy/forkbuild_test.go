package deploy_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/previews"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The two halves of a fork's build (plan 0045): previews make it a fork's build of the
// approved commit without a credential, and it is built on the server kept for forks and
// nowhere else.
func TestAForkIsBuiltOnItsServerOnly(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sha := strings.Repeat("a", 40)
	for _, q := range []string{
		`INSERT INTO servers(name, state, created_at, updated_at) VALUES ('forks', 'pending', 'x', 'x'), ('plain', 'pending', 'x', 'x')`,
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`,
		`INSERT INTO projects(id, name, created_at, server_name, environment, environment_of) VALUES (2, 'shop-pr-1', 'x', 'forks', 'pr-1', 'shop')`,
		`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at) VALUES (7, 2, 'web', 'serverdock.invalid/s7:b1', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`,
		`INSERT INTO git_sources(service_id, kind, repo_url, branch, pinned_ref, created_at, updated_at) VALUES (7, 'git', 'https://git.example.net/acme/shop.git', 'main', 'refs/pull/1/head', 'x', 'x')`,
		`INSERT INTO preview_settings(project_id, provider, repo_url, base_domain, server_name, forks, created_at, updated_at)
			VALUES (1, 'gitea', 'https://git.example.net/acme/shop.git', 'preview.example.net', 'forks', 1, 'x', 'x')`,
		`INSERT INTO previews(base_project, number, project_id, state, fork, head_ref, head_sha, approved_sha, approved_at, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
			VALUES ('shop', 1, 2, 'creating', 1, 'feature', '` + sha + `', '` + sha + `', 'x', 'x', 'gitea', 'git.example.net', 'acme/shop', 'x', 'x', 'x')`,
	} {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var hooks deploy.PreviewHooks
	(&previews.Previews{DB: st, Log: slog.New(slog.DiscardHandler)}).Hooks(&hooks)
	req := &build.Request{Commit: sha, Ref: "feature", Username: "u", Token: "secret-token"}
	if err := hooks.BeforeBuild(ctx, 7, req); err != nil {
		t.Fatal(err)
	}
	if req.Preview == nil || !req.Preview.Fork || req.Username != "" || req.Token != "" {
		t.Fatalf("not a fork's build without a credential: %+v", req)
	}
	if got, err := deploy.PlaceForTest(t, st, "forks", req.Preview); err != nil || got != "forks" {
		t.Fatalf("on its server: %q %v", got, err)
	}
	for _, target := range []string{"", "plain"} {
		if got, err := deploy.PlaceForTest(t, st, target, req.Preview); err == nil || !strings.Contains(err.Error(), "kept for the previews of forks") {
			t.Errorf("%q: %q %v", target, got, err)
		}
	}
}
