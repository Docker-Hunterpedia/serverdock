package github

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// A head commit that asks for no build starts none (plan 0038 D); any other message does.
func TestPushSkipsACommitThatAsksForNoBuild(t *testing.T) {
	a, _, st := newApp(t)
	connect(t, a)
	for _, q := range []string{
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`,
		`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (1, 1, 'web', 'serverdock.invalid/pending:none', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`,
		`INSERT INTO git_sources(service_id, kind, repo_url, branch, github_installation, github_repo, auto_deploy, created_at, updated_at)
			VALUES (1, 'github', 'https://github.com/acme/app', 'main', 9001, 'acme/app', 1, 'x', 'x')`,
	} {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range []struct {
		message string
		builds  int
	}{
		{"fix [skip ci]", 0}, {"[CI SKIP] docs", 0}, {"x [no ci]", 0}, {"x [skip deploy]", 0}, {"skip ci without brackets", 1},
	} {
		body := []byte(`{"ref":"refs/heads/main","after":"` + strings.Repeat("e", 40) + `","head_commit":{"message":"` + c.message + `"},"repository":{"full_name":"acme/app"},"installation":{"id":9001}}`)
		h := http.Header{}
		h.Set("X-Hub-Signature-256", ghSign([]byte("WEBHOOKSECRET-SENTINEL"), body))
		h.Set("X-GitHub-Delivery", "delivery-000"+string(rune('a'+i)))
		h.Set("X-GitHub-Event", "push")
		calls, err := a.Push(context.Background(), h, body)
		if err != nil || len(calls) != c.builds {
			t.Errorf("%q: %v %v", c.message, calls, err)
		}
	}
}

// Plan 0066: a push proves only the apps it builds, the first 20; a commit that asks for no
// build is seen by all of them. Disconnecting the GitHub App ends what its pushes proved.
func TestOnlyTheAppsAPushBuildsAreProven(t *testing.T) {
	a, _, st := newApp(t)
	connect(t, a)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.W.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	for id := 1; id <= maxAppsPerPush+2; id++ {
		kind, repo := "github", "acme/app"
		if id == maxAppsPerPush+2 {
			kind, repo = "git", "" // not of the GitHub App
		}
		exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (?, 1, 'web' || ?, 'serverdock.invalid/pending:none', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, id, id)
		exec(`INSERT INTO git_sources(service_id, kind, repo_url, branch, github_installation, github_repo, auto_deploy, created_at, updated_at)
			VALUES (?, ?, 'https://github.com/acme/app', 'main', CASE WHEN ?2 = 'github' THEN 9001 END, NULLIF(?, ''), 1, 'x', 'x')`, id, kind, repo)
	}
	push := func(delivery, message string) int {
		t.Helper()
		body := []byte(`{"ref":"refs/heads/main","after":"` + strings.Repeat("e", 40) + `","head_commit":{"message":"` + message + `"},"repository":{"full_name":"acme/app"},"installation":{"id":9001}}`)
		h := http.Header{}
		h.Set("X-Hub-Signature-256", ghSign([]byte("WEBHOOKSECRET-SENTINEL"), body))
		h.Set("X-GitHub-Delivery", delivery)
		h.Set("X-GitHub-Event", "push")
		calls, err := a.Push(ctx, h, body)
		if err != nil {
			t.Fatal(err)
		}
		return len(calls)
	}
	count := func(where string) (n int) {
		t.Helper()
		if err := st.R.QueryRow(`SELECT COUNT(*) FROM git_sources WHERE ` + where).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := push("delivery-0001", "fix"); n != maxAppsPerPush {
		t.Fatal(n)
	}
	if n, last := count(`push_proven_at IS NOT NULL`), count(`push_proven_at IS NOT NULL AND service_id > 20`); n != maxAppsPerPush || last != 0 {
		t.Errorf("proven: %d, beyond 20: %d", n, last)
	}
	if n := push("delivery-0002", "docs [skip ci]"); n != 0 {
		t.Fatal(n)
	}
	if n, p := count(`seen_sha IS NOT NULL AND kind = 'github'`), count(`push_proven_at IS NOT NULL`); n != maxAppsPerPush+1 || p != maxAppsPerPush {
		t.Errorf("seen: %d, proven: %d", n, p)
	}
	exec(`UPDATE git_sources SET push_proven_at = 'x', seen_sha = 'y' WHERE kind = 'git'`)
	if err := a.Disconnect(ctx); err != nil {
		t.Fatal(err)
	}
	if gh, other := count(`kind = 'github' AND (push_proven_at IS NOT NULL OR seen_sha IS NOT NULL)`), count(`kind = 'git' AND push_proven_at = 'x' AND seen_sha = 'y'`); gh != 0 || other != 1 {
		t.Errorf("after disconnect: %d of GitHub left, %d other", gh, other)
	}
}
