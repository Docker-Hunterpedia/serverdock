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
