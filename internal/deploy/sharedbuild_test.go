package deploy

import (
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

// Plan 0051 D8: a build secret with a reference arrives filled in, the log is told what to
// hide, a short value is not searched for, and a preview never gets a value.
func TestSharedValuesThroughBuilds(t *testing.T) {
	const canary = "canary-build-password"
	g := newGitRig(t)
	c := &cfgRig{rrig: &rrig{t: t, st: g.st}, box: g.box}
	sharedAt(c, "p", canary)
	g.env(envDocVar{Name: "TOKEN", Value: "tok:${{project.PW}}", Secret: true, Ref: true})
	const file = "[build]\nsecrets = [\"TOKEN\"]\n"
	if err := g.build(file); err != nil {
		t.Fatal(err)
	}
	req := g.fb.reqs[len(g.fb.reqs)-1]
	if !slices.Equal(req.BuildSecrets, []build.BuildSecret{{Name: "TOKEN", Value: "tok:" + canary}}) || !slices.Contains(req.Hide, canary) {
		t.Fatalf("secrets %d, hidden %d", len(req.BuildSecrets), len(req.Hide))
	}
	if !slices.Contains(req.LogSecrets(), canary) {
		t.Fatal("the password alone is not hidden")
	}

	var recorded, current int64
	if err := g.st.R.QueryRow(`SELECT COALESCE(MAX(shared_project_id), 0) FROM builds`).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if err := g.st.R.QueryRow(`SELECT MAX(id) FROM shared_env_versions`).Scan(&current); err != nil || recorded != current {
		t.Fatalf("the build recorded version %d of %d: %v", recorded, current, err)
	}

	sharedAt(c, "p", "ab")
	if err := g.build(file); err != nil {
		t.Fatal(err)
	}
	req = g.fb.reqs[len(g.fb.reqs)-1]
	if req.BuildSecrets[0].Value != "tok:ab" || slices.Contains(req.LogSecrets(), "ab") {
		t.Fatalf("%v", req.LogSecrets())
	}

	sharedAt(c, "p", canary)
	mustExec(t, g.st, `INSERT INTO previews(base_project, number, project_id, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
		SELECT 'base', 7, id, 'active', 0, 'topic', ?, 'x', 'gitea', 'git.example', 'a/b', 'x', 'x', 'x' FROM projects WHERE name = 'p'`, strings.Repeat("a", 40))
	before := len(g.fb.reqs)
	err := g.build(file)
	if err == nil || strings.Contains(err.Error(), canary) || !strings.Contains(err.Error(), "Previews cannot read") {
		t.Fatalf("a preview's build: %v", err)
	}
	for _, req := range g.fb.reqs[before:] {
		if slices.ContainsFunc(req.BuildSecrets, func(s build.BuildSecret) bool { return strings.Contains(s.Value, canary) }) {
			t.Fatal("a preview's build got the value")
		}
	}
}
