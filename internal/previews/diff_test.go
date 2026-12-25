package previews

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

func TestComposeDiffOfAPreview(t *testing.T) {
	g := newRig(t)
	deploy.RegisterServiceActions(g.reg, deploy.ServiceDeps{DB: g.st, Box: g.box, Routes: deploy.NewRoutes(g.st, nil, slog.New(slog.DiscardHandler)), Log: slog.New(slog.DiscardHandler)})
	g.exec(`UPDATE services SET env_version_id = NULL`)
	g.save(m{"compose_path": "compose.yaml", "forks": false})
	sha, newer := strings.Repeat("a", 40), strings.Repeat("b", 40)
	g.exec(`INSERT INTO previews(id, base_project, number, head_ref, head_sha, fork, state, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
		VALUES (5, 'shop', 7, 'feature', ?, 0, 'creating', 'x', 'gitea', 'git.example.net', 'acme/shop', 'x', 'x', 'x')`, sha)
	member := actions.UserSessionActor("2", "s", actions.RoleMember, actions.ScopeWrite, time.Now().Add(time.Hour))
	diff := func(a actions.Actor) (ComposeDiffOut, error) {
		return call[ComposeDiffOut](g, a, "previews.compose_diff", m{"project": "shop", "number": 7})
	}
	reason := func(want string) ComposeDiffOut {
		t.Helper()
		out, err := diff(member)
		if err != nil {
			t.Fatal(err)
		}
		if out.Available != (want == "") || out.Reason != want || want != "" && out.Message == "" {
			t.Fatalf("want %q: %+v", want, out)
		}
		return out
	}
	store := func(file string) {
		t.Helper()
		ct, err := g.box.Seal(composeAAD(5), []byte(file))
		if err != nil {
			t.Fatal(err)
		}
		g.exec(`UPDATE previews SET read_sha = ?, compose_file = ? WHERE id = 5`, sha, ct)
	}

	reason(DiffNotRead)
	store("services:\n  web:\n    build: .\n    environment: {KEY: canary-value}\n  cache:\n    image: redis:7.4.5-alpine\n")
	out := reason("")
	b, _ := json.Marshal(out)
	if out.Commit != sha || out.Stale || len(out.Diff.Services) != 3 || strings.Contains(string(b), "canary") {
		t.Fatalf("%s", b)
	}
	g.exec(`UPDATE previews SET head_sha = ? WHERE id = 5`, newer)
	if out := reason(""); !out.Stale || out.Commit != sha {
		t.Fatalf("%+v", out)
	}
	store("services:\n  web:\n    image: nginx:1\n    privileged: true\n")
	if out := reason(DiffRefused); len(out.Refused) != 1 || out.Refused[0] != "services.web.privileged" || out.Diff != nil {
		t.Fatalf("%+v", out)
	}
	g.exec(`UPDATE previews SET compose_file = x'00' WHERE id = 5`)
	reason(DiffUnreadable)
	// The same settings keep the file; another path drops it.
	store("services:\n  web:\n    image: nginx:1\n")
	g.save(m{"compose_path": "compose.yaml", "forks": false})
	reason("")
	g.save(m{"compose_path": "other.yaml", "forks": false})
	reason(DiffNotRead)
	// So does another spelling of the repository's address.
	store("services:\n  web:\n    image: nginx:1\n")
	g.save(m{"compose_path": "other.yaml", "forks": false, "repository": "https://git.example.net/acme/shop.git"})
	reason(DiffNotRead)
	// A fork that nobody approved: nothing of it was fetched, and the answer says so.
	g.exec(`UPDATE previews SET fork = 1, state = 'waiting', read_sha = NULL, compose_file = NULL WHERE id = 5`)
	reason(DiffNotApproved)
	g.exec(`UPDATE previews SET state = 'closed', closed_at = 'x' WHERE id = 5`)
	reason(DiffClosed)
	g.exec(`UPDATE previews SET state = 'failed', closed_at = NULL, fork = 0 WHERE id = 5`)
	g.exec(`UPDATE preview_settings SET compose_path = NULL`)
	reason(DiffNoFile)

	// Read risk with write scope: a read token is refused, and reading is recorded.
	if _, err := diff(actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead)); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("a read token: %v", err)
	}
	if _, err := diff(actions.TokenActor("t", actions.RoleAdmin, actions.ScopeWrite)); err != nil {
		t.Fatal(err)
	}
	var args string
	if err := g.st.R.QueryRowContext(context.Background(), `SELECT ifnull(group_concat(args_json), '') FROM audit_log WHERE action = 'previews.compose_diff'`).Scan(&args); err != nil || !strings.Contains(args, sha) {
		t.Fatalf("the audit rows do not name the commit: %s %v", args, err)
	}
}
