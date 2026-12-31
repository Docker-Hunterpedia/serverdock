package webhook

import (
	"context"
	"strings"
	"testing"
)

// Plan 0066 D3: a verified push of the app's repository teaches its fixed id and ends a
// warning; a push of another repository, or one that does not verify, teaches nothing.
func TestAVerifiedPushTeachesTheRepositorysID(t *testing.T) {
	ctx := context.Background()
	r, st := providerRig(t)
	pub := providerHooks[ProviderGitea]
	body := func(repo, ref string) []byte {
		return []byte(strings.Replace(string(push(ProviderGitea, ref, sha, "x", repo)), `"repository":{`, `"repository":{"id":42,`, 1))
	}
	id := func() (id, warning string) {
		t.Helper()
		if err := st.R.QueryRow(`SELECT COALESCE(g.repo_id, ''), COALESCE(g.repo_warning, '') FROM git_sources g JOIN webhooks w ON w.service_id = g.service_id WHERE w.public_id = ?`, pub).Scan(&id, &warning); err != nil {
			t.Fatal(err)
		}
		return id, warning
	}
	send := func(delivery string, b []byte, signed []byte) {
		t.Helper()
		_, _ = r.Generic(ctx, pub, sign(ProviderGitea, delivery, signed), b)
	}
	other := body("https://git.example.com:8443/acme/other", "refs/heads/main")
	send("delivery-1", other, other)
	forged := body(providerRepos[ProviderGitea], "refs/heads/main")
	send("delivery-2", forged, []byte("something else"))
	if got, _ := id(); got != "" {
		t.Fatalf("taught by a push that proves nothing: %q", got)
	}
	if _, err := st.W.Exec(`UPDATE git_sources SET repo_warning = 'moved', repo_warning_at = 'x'`); err != nil {
		t.Fatal(err)
	}
	// Another branch is still a push of this repository.
	side := body(providerRepos[ProviderGitea], "refs/heads/side")
	send("delivery-3", side, side)
	if got, warning := id(); got != "42" || warning != "" {
		t.Fatalf("id %q, warning %q", got, warning)
	}
}
