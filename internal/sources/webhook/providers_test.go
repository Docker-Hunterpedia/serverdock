package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const hookSecret = "sdwh_0123456789abcdef0123456789abcdef"

var providerHooks = map[string]string{
	ProviderGitLab:    "aaaaaaaaaaaaaaaaaaaaaaaa",
	ProviderGitea:     "bbbbbbbbbbbbbbbbbbbbbbbb",
	ProviderBitbucket: "cccccccccccccccccccccccc",
}

var providerRepos = map[string]string{
	ProviderGitLab:    "https://gitlab.example.com/group/sub/app.git",
	ProviderGitea:     "https://git.example.com:8443/acme/app",
	ProviderBitbucket: "https://bitbucket.org/acme/app.git",
}

func providerRig(t *testing.T) (*Resolver, *store.Store) {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	box, _ := secretbox.New(bytes.Repeat([]byte{4}, 32))
	exec := func(q string, a ...any) {
		if _, err := st.W.Exec(q, a...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	id := 0
	for provider, pub := range providerHooks {
		id++
		exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (?, 1, ?, 'serverdock.invalid/pending:none', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, id, provider)
		exec(`INSERT INTO git_sources(service_id, kind, repo_url, branch, created_at, updated_at) VALUES (?, 'git', ?, 'main', 'x', 'x')`, id, providerRepos[provider])
		ct, _ := box.Seal(SecretAAD(pub), []byte(hookSecret))
		exec(`INSERT INTO webhooks(public_id, service_id, provider, secret, created_at) VALUES (?, ?, ?, ?, 'x')`, pub, id, provider, ct)
	}
	return &Resolver{DB: st, Box: box, Cache: DBReplay{DB: st}, Now: func() time.Time { return time.Unix(1_800_000_000, 0) }}, st
}

var sha = strings.Repeat("d", 40)

// push is a provider's push payload as its documents show it.
func push(provider, ref, after, message, repo string) []byte {
	var v any
	switch provider {
	case ProviderGitLab:
		v = map[string]any{"object_kind": "push", "ref": ref, "after": after, "checkout_sha": after,
			"commits": []any{map[string]any{"id": strings.Repeat("1", 40), "message": "older [skip ci]"}, map[string]any{"id": after, "message": message}},
			"project": map[string]any{"git_http_url": repo}}
	case ProviderGitea:
		v = map[string]any{"ref": ref, "after": after, "head_commit": map[string]any{"id": after, "message": message},
			"repository": map[string]any{"clone_url": repo}}
	case ProviderBitbucket:
		var next any
		if after != zeroCommit {
			kind, name := "branch", strings.TrimPrefix(ref, "refs/heads/")
			if tag, ok := strings.CutPrefix(ref, "refs/tags/"); ok {
				kind, name = "tag", tag
			}
			next = map[string]any{"type": kind, "name": name, "target": map[string]any{"hash": after, "message": message}}
		}
		full := strings.TrimSuffix(strings.TrimPrefix(repo, "https://bitbucket.org/"), ".git")
		v = map[string]any{"push": map[string]any{"changes": []any{map[string]any{"new": next}}}, "repository": map[string]any{"full_name": full}}
	}
	b, _ := json.Marshal(v)
	return b
}

// sign is the headers a provider sends with a push.
func sign(provider, delivery string, body []byte) http.Header {
	h := http.Header{}
	sum := hmacHex([]byte(hookSecret), body)
	switch provider {
	case ProviderGitLab:
		h.Set("X-Gitlab-Event", "Push Hook")
		h.Set("X-Gitlab-Token", hookSecret)
		h.Set("Idempotency-Key", delivery)
	case ProviderGitea:
		h.Set("X-Gitea-Event", "push")
		h.Set("X-Gitea-Signature", sum)
		h.Set("X-Gitea-Delivery", delivery)
		// Gitea sends GitHub's and Gogs's too; they are not read.
		h.Set("X-Hub-Signature-256", "sha256=00")
		h.Set("X-GitHub-Event", "ping")
	case ProviderBitbucket:
		h.Set("X-Event-Key", "repo:push")
		h.Set("X-Hub-Signature", "sha256="+sum)
		h.Set("X-Request-UUID", delivery)
	}
	return h
}

func rows(t *testing.T, st *store.Store) (n int) {
	t.Helper()
	if err := st.R.QueryRow(`SELECT count(*) FROM webhook_deliveries`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Bitbucket's documented test vector.
func TestBitbucketVector(t *testing.T) {
	h := http.Header{}
	h.Set("X-Hub-Signature", "sha256=a4771c39fbe90f317c7824e83ddef3caae9cb3d976c214ace1f2937e133263c9")
	if _, ok := proven(ProviderBitbucket, []byte("It's a Secret to Everybody"), h, []byte("Hello World!")); !ok {
		t.Fatal("the vector did not verify")
	}
}

func TestProviderDeliveries(t *testing.T) {
	ctx := context.Background()
	for provider, pub := range providerHooks {
		t.Run(provider, func(t *testing.T) {
			r, st := providerRig(t)
			repo := providerRepos[provider]
			body := push(provider, "refs/heads/main", sha, "ship it", repo)

			// Every failure before the proof is the same refusal and remembers nothing.
			other := map[string]string{ProviderGitLab: ProviderGitea, ProviderGitea: ProviderBitbucket, ProviderBitbucket: ProviderGitLab}[provider]
			bad := map[string]func() (string, http.Header){
				"unknown hook": func() (string, http.Header) {
					return "ffffffffffffffffffffffff", sign(provider, "delivery-1", body)
				},
				"another provider's headers": func() (string, http.Header) { return pub, sign(other, "delivery-1", body) },
				"no headers":                 func() (string, http.Header) { return pub, http.Header{} },
				"empty proof": func() (string, http.Header) {
					h := sign(provider, "delivery-1", body)
					for _, k := range []string{"X-Gitlab-Token", "X-Gitea-Signature", "X-Hub-Signature"} {
						h.Set(k, "")
					}
					return pub, h
				},
				"wrong proof": func() (string, http.Header) {
					h := sign(provider, "delivery-1", body)
					h.Set("X-Gitlab-Token", "nope")
					h.Set("X-Gitea-Signature", strings.Repeat("0", 64))
					h.Set("X-Hub-Signature", "sha1="+strings.Repeat("0", 40))
					return pub, h
				},
				"no delivery id": func() (string, http.Header) {
					h := sign(provider, "", body)
					h.Set("X-Gitlab-Event-UUID", "not-used-as-the-id")
					return pub, h
				},
			}
			for name, c := range bad {
				id, h := c()
				if calls, err := r.Generic(ctx, id, h, body); !errors.Is(err, ErrUnauthorized) || calls != nil {
					t.Errorf("%s: %v %v", name, calls, err)
				}
			}
			if n := rows(t, st); n != 0 {
				t.Fatalf("%d rows written before a proof held", n)
			}

			calls, err := r.Generic(ctx, pub, sign(provider, "delivery-1", body), body)
			if err != nil || len(calls) != 1 {
				t.Fatalf("%v %v", calls, err)
			}
			var in struct{ Service, Commit string }
			_ = json.Unmarshal(calls[0].Input, &in)
			if calls[0].ActorID != "hook:"+pub || calls[0].Action != "builds.start" || in.Service != "p/"+provider || in.Commit != sha {
				t.Fatalf("%+v %+v", calls[0], in)
			}
			// A repeat, under the same id or a new one, starts nothing and is no refusal.
			for _, id := range []string{"delivery-1", "delivery-2"} {
				if calls, err := r.Generic(ctx, pub, sign(provider, id, body), body); !ignored(err, "already received") || calls != nil {
					t.Errorf("repeat %s: %v %v", id, calls, err)
				}
			}
			if n := rows(t, st); n != 2 {
				t.Errorf("%d rows, want the id and the body", n)
			}
			// The same id with another body is a repeat too.
			again := push(provider, "refs/heads/main", strings.Repeat("9", 40), "x", repo)
			if calls, err := r.Generic(ctx, pub, sign(provider, "delivery-1", again), again); !ignored(err, "already received") || calls != nil {
				t.Errorf("reused id: %v %v", calls, err)
			}

			host := strings.TrimSuffix(repo, "app.git")
			host = strings.TrimSuffix(host, "app")
			// Bitbucket names no branch for a deletion, so there is nothing to say.
			deleted := ""
			for i, c := range []struct {
				body   []byte
				reason string
			}{
				{push(provider, "refs/heads/main", sha, "x", host+"fork"), "another repository"},
				{push(provider, "refs/heads/dev", sha, "x", repo), "another branch"},
				{push(provider, "refs/tags/main", sha, "x", repo), "another branch"},
				{push(provider, "refs/heads/main", zeroCommit, "x", repo), deleted},
				{push(provider, "refs/heads/main", sha, "x [skip ci]", repo), "skipped by the commit message"},
				{push(provider, "refs/heads/main", sha, "[Skip Deploy] x", repo), "skipped by the commit message"},
			} {
				calls, err := r.Generic(ctx, pub, sign(provider, fmt.Sprint("delivery-case-", i), c.body), c.body)
				if (c.reason == "" && err != nil) || (c.reason != "" && !ignored(err, c.reason)) || calls != nil {
					t.Errorf("case %d: %v %v", i, calls, err)
				}
			}
			// Another event is accepted and ignored.
			ev := push(provider, "refs/heads/main", sha, "event", repo)
			h := sign(provider, "delivery-event", ev)
			h.Set("X-Gitlab-Event", "Tag Push Hook")
			h.Set("X-Gitea-Event", "create")
			h.Set("X-Event-Key", "pullrequest:created")
			if calls, err := r.Generic(ctx, pub, h, ev); err != nil || calls != nil {
				t.Errorf("another event: %v %v", calls, err)
			}
			// A verified body that is not JSON is an error, not a refusal.
			junk := []byte("payload=1")
			if _, err := r.Generic(ctx, pub, sign(provider, "delivery-junk", junk), junk); err == nil || errors.Is(err, ErrUnauthorized) {
				t.Errorf("junk: %v", err)
			}
		})
	}
}

func ignored(err error, reason string) bool {
	var i Ignored
	return errors.As(err, &i) && string(i) == reason
}

// A source that cannot be read leaves the delivery unspent: the sender's retry builds.
func TestProviderSourceReadFailureSpendsNothing(t *testing.T) {
	ctx := context.Background()
	r, st := providerRig(t)
	body := push(ProviderGitea, "refs/heads/main", sha, "x", providerRepos[ProviderGitea])
	pub := providerHooks[ProviderGitea]
	exec := func(q string) {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`ALTER TABLE git_sources RENAME COLUMN branch TO branch_gone`)
	if _, err := r.Generic(ctx, pub, sign(ProviderGitea, "delivery-1", body), body); err == nil {
		t.Fatal("no error")
	}
	if n := rows(t, st); n != 0 {
		t.Fatalf("%d rows", n)
	}
	exec(`ALTER TABLE git_sources RENAME COLUMN branch_gone TO branch`)
	if calls, err := r.Generic(ctx, pub, sign(ProviderGitea, "delivery-1", body), body); err != nil || len(calls) != 1 {
		t.Fatalf("%v %v", calls, err)
	}
}

// Repositories are compared by host and path only.
// A delivery whose build could not be queued may be sent again; one that built may not.
func TestProviderForgetsAFailedStart(t *testing.T) {
	ctx := context.Background()
	r, _ := providerRig(t)
	body := push(ProviderGitea, "refs/heads/main", sha, "x", providerRepos[ProviderGitea])
	send := func() ([]Call, error) {
		return r.Generic(ctx, providerHooks[ProviderGitea], sign(ProviderGitea, "delivery-1", body), body)
	}
	calls, err := send()
	if err != nil || len(calls) != 1 || calls[0].Forget == nil {
		t.Fatalf("%v %v", calls, err)
	}
	if _, err := send(); !ignored(err, string(IgnoredRepeat)) {
		t.Fatalf("a repeat: %v", err)
	}
	if err := calls[0].Forget(ctx); err != nil {
		t.Fatal(err)
	}
	if calls, err := send(); err != nil || len(calls) != 1 {
		t.Fatalf("sent again: %v %v", calls, err)
	}
}

func TestRepoKey(t *testing.T) {
	want := repoKey("https://git.example.com/Acme/App.git")
	for _, same := range []string{"http://git.example.com/acme/app", "https://GIT.example.com:443/acme/app/"} {
		if repoKey(same) != want {
			t.Errorf("%s differs", same)
		}
	}
	for _, other := range []string{"https://git.example.com:8443/acme/app", "https://evil.example.com/acme/app", "https://git.example.com/acme/app2", ""} {
		if repoKey(other) == want {
			t.Errorf("%s matches", other)
		}
	}
}

// GitLab 19's webhook-id serves where Idempotency-Key is missing, and a provider hook's
// quota holds two rows a delivery.
func TestGitLabWebhookIDAndProviderQuota(t *testing.T) {
	ctx := context.Background()
	r, st := providerRig(t)
	body := push(ProviderGitLab, "refs/heads/main", sha, "x", providerRepos[ProviderGitLab])
	h := sign(ProviderGitLab, "", body)
	h.Set("webhook-id", "delivery-19")
	if calls, err := r.Generic(ctx, providerHooks[ProviderGitLab], h, body); err != nil || len(calls) != 1 {
		t.Fatalf("%v %v", calls, err)
	}
	if ProviderQuota != 4000 {
		t.Fatal(ProviderQuota)
	}
	c := DBReplay{DB: st}
	now := time.Unix(1000, 0)
	if err := c.AddAll(ctx, "hook:q", []string{"a", "b"}, time.Minute, 3, now); err != nil {
		t.Fatal(err)
	}
	if err := c.AddAll(ctx, "hook:q", []string{"c", "d"}, time.Minute, 3, now); !errors.Is(err, ErrBusy) {
		t.Fatalf("over quota: %v", err)
	}
	// Neither of a refused pair was kept.
	if err := c.Add(ctx, "hook:q", "c", time.Minute, 3, now); err != nil {
		t.Fatal(err)
	}
}

// A signed delivery whose build is refused can be sent again 20 times an hour and then stays
// remembered. Refusals take no place from new pushes.
func TestARefusedDeliveryIsGivenBackSoOftenAnHour(t *testing.T) {
	ctx := context.Background()
	r, st := providerRig(t)
	now := time.Now()
	r.Now = func() time.Time { return now }
	pub := providerHooks[ProviderGitea]
	body := push(ProviderGitea, "refs/heads/main", sha, "x", providerRepos[ProviderGitea])
	// Room for the refused delivery and one new push.
	if _, err := st.W.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		INSERT INTO webhook_deliveries(source, delivery, expires_at) SELECT ?, 'old ' || i, '2999-01-01T00:00:00.000Z' FROM n`, ProviderQuota-4, "hook:"+pub); err != nil {
		t.Fatal(err)
	}
	refused := func() (ran int, last error) {
		t.Helper()
		for range 100 {
			calls, err := r.Generic(ctx, pub, sign(ProviderGitea, "delivery-again", body), body)
			if err != nil {
				return ran, err
			}
			ran++
			if err := calls[0].Forget(ctx); err != nil && !errors.Is(err, ErrBusy) {
				t.Fatal(err)
			}
		}
		return ran, nil
	}
	// Twenty are given back; the twenty-first stays.
	if ran, err := refused(); ran != 21 || !ignored(err, string(IgnoredRepeat)) {
		t.Fatalf("a refused delivery ran %d times, then %v", ran, err)
	}
	next := push(ProviderGitea, "refs/heads/main", strings.Repeat("b", 40), "y", providerRepos[ProviderGitea])
	if calls, err := r.Generic(ctx, pub, sign(ProviderGitea, "delivery-next", next), next); err != nil || len(calls) != 1 {
		t.Fatalf("a real push after the refusals: %v %v", calls, err)
	}
	// An hour later another refused one is given back again.
	now = now.Add(time.Hour + time.Minute)
	if _, err := st.W.Exec(`DELETE FROM webhook_deliveries WHERE source = ?`, "hook:"+pub); err != nil {
		t.Fatal(err)
	}
	if ran, _ := refused(); ran != 21 {
		t.Errorf("an hour later it ran %d times", ran)
	}
}
