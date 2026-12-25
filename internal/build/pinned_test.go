package build

import (
	"strings"
	"testing"
)

// A preview's commit is fetched from its ref with the commit as checksum (plan 0045).
func TestPinnedRefSource(t *testing.T) {
	repo, err := ParseRepoURL("https://git.example.net/acme/app.git")
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("a", 40)
	r := Request{Repo: repo, Ref: "feature", Commit: sha, PinnedRef: "refs/heads/feature", Dockerfile: "Dockerfile", ContextDir: "web/", Tag: ImageTag(1, 1)}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	const want = "https://git.example.net/acme/app.git?ref=refs/heads/feature&checksum="
	if got := r.gitContext(); got != want+sha+"&subdir=web" {
		t.Error(got)
	}
	if got := strings.Join(configArgv(r, "serverdock.toml"), " "); !strings.Contains(got, want+sha) {
		t.Error("serverdock.toml is read from elsewhere:", got)
	}
	for _, ref := range []string{"refs/pull/7/head", "refs/merge-requests/7/head"} {
		r.PinnedRef = ref
		if err := r.Validate(); err != nil {
			t.Error(ref, err)
		}
	}
	for _, ref := range []string{"feature", "refs/tags/v1", "refs/heads/x&checksum=y", "refs/heads/x#y", "refs/pull/x/head", "refs/pull/7/merge"} {
		r.PinnedRef = ref
		if r.Validate() == nil {
			t.Error("accepted", ref)
		}
	}
	r.PinnedRef, r.Commit = "refs/heads/feature", ""
	if r.Validate() == nil {
		t.Error("a pinned ref without a commit was accepted")
	}
}
