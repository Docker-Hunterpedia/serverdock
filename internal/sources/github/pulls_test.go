package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
)

// A pull_request delivery becomes a previews.event for each project of that repository and
// installation, takes no place of the pushes' quota, and nothing else changes for an app
// that sends none.
func TestPullRequestEvents(t *testing.T) {
	a, _, st := newApp(t)
	ctx := context.Background()
	connect(t, a)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.W.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	// The repository and installation of the documented payload.
	for i, c := range []struct {
		name, repo   string
		installation int
	}{{"one", "codertocat/hello-world", 1}, {"two", "codertocat/hello-world", 1}, {"other-repo", "codertocat/other", 1}, {"other-inst", "codertocat/hello-world", 2}} {
		exec(`INSERT INTO projects(id, name, created_at) VALUES (?, ?, 'x')`, i+1, c.name)
		exec(`INSERT INTO preview_settings(project_id, enabled, provider, repo_url, github_installation, github_repo, base_domain, created_at, updated_at)
			VALUES (?, 1, 'github', ?, ?, ?, 'pr.example.org', 'x', 'x')`, i+1, "https://github.com/"+c.repo, c.installation, c.repo)
	}
	body, err := os.ReadFile("../webhook/testdata/github_opened.json")
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte("WEBHOOKSECRET-SENTINEL")
	hdr := func(delivery, sig, event string) http.Header {
		h := http.Header{}
		h.Set("X-Hub-Signature-256", sig)
		h.Set("X-GitHub-Delivery", delivery)
		h.Set("X-GitHub-Event", event)
		return h
	}
	// The quota pushes use is full; pull requests do not take from it.
	exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?) INSERT INTO webhook_deliveries(source, delivery, expires_at) SELECT 'github', 'f' || i, '9999' FROM n`, webhook.GitHubQuota)
	calls, err := a.Push(ctx, hdr("11111111-aaaa", ghSign(secret, body), "pull_request"), body)
	if err != nil || len(calls) != 2 {
		t.Fatalf("%v %v", calls, err)
	}
	for i, c := range calls {
		var in webhook.PullInput
		if err := json.Unmarshal(c.Input, &in); err != nil || in.Validate() != nil {
			t.Fatalf("%v %s", err, c.Input)
		}
		if c.ActorID != "github:77" || c.Action != "previews.event" || c.Target != []string{"one", "two"}[i] || in.Project != c.Target || in.Provider != "github" || in.Number != 2 {
			t.Errorf("%+v %+v", c, in)
		}
	}
	if _, err := a.Push(ctx, hdr("22222222-bbbb", ghSign([]byte("wrong"), body), "pull_request"), body); !errors.Is(err, webhook.ErrUnauthorized) {
		t.Errorf("bad signature: %v", err)
	}
	// A project with previews off is not called, so nothing of it is audited.
	exec(`UPDATE preview_settings SET enabled = 0 WHERE project_id = 1`)
	if calls, err := a.Push(ctx, hdr("55555555-eeee", ghSign(secret, body), "pull_request"), body); err != nil || len(calls) != 1 || calls[0].Target != "two" {
		t.Errorf("one off: %v %v", calls, err)
	}
	exec(`UPDATE preview_settings SET enabled = 0`)
	if calls, err := a.Push(ctx, hdr("66666666-ffff", ghSign(secret, body), "pull_request"), body); err != nil || len(calls) != 0 {
		t.Errorf("all off: %v %v", calls, err)
	}
	// And the other way round: a full quota of pushes still refuses pushes.
	if _, err := a.Push(ctx, hdr("33333333-cccc", ghSign(secret, body), "push"), body); !errors.Is(err, webhook.ErrBusy) {
		t.Errorf("push: %v", err)
	}
	var n int
	if err := st.R.QueryRow(`SELECT count(*) FROM webhook_deliveries WHERE source <> 'github'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("reading wrote %d rows, %v", n, err)
	}
	// A pull_request body under the push header builds nothing.
	exec(`DELETE FROM webhook_deliveries`)
	if calls, err := a.Push(ctx, hdr("44444444-dddd", ghSign(secret, body), "push"), body); err != nil || len(calls) != 0 {
		t.Errorf("as a push: %v %v", calls, err)
	}
}
