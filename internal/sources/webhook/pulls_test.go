package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// payload is a documented payload with some values replaced: "a.b.c" to a value, nil
// removing it. testdata: GitHub's from octokit/webhooks (payload-examples/api.github.com/
// pull_request), GitLab's from doc/user/project/integrations/webhook_events.md, both cut
// down; Gitea's built from modules/structs/{hook,pull,repo,user}.go.
func payload(t testing.TB, file string, set map[string]any) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for path, v := range set {
		keys := strings.Split(path, ".")
		at := doc
		for _, k := range keys[:len(keys)-1] {
			next, ok := at[k].(map[string]any)
			if !ok {
				t.Fatalf("%s: no %s", file, path)
			}
			at = next
		}
		if v == nil {
			delete(at, keys[len(keys)-1])
		} else {
			at[keys[len(keys)-1]] = v
		}
	}
	out, _ := json.Marshal(doc)
	return out
}

type reader func([]byte) (Pull, bool, error)

func TestPullReaders(t *testing.T) {
	const gh, gl, gt = "github_opened.json", "gitlab_open.json", "gitea_opened.json"
	sha := strings.Repeat("a", 40)
	for _, c := range []struct {
		name   string
		read   reader
		file   string
		set    map[string]any
		action string // "": nothing counts
		fork   bool
	}{
		{"github opened", ReadGitHubPull, gh, nil, PullOpened, false},
		{"github closed", ReadGitHubPull, "github_closed.json", nil, PullClosed, false},
		{"github reopened", ReadGitHubPull, gh, map[string]any{"action": "reopened"}, PullReopened, false},
		{"github synchronize", ReadGitHubPull, gh, map[string]any{"action": "synchronize"}, PullUpdated, false},
		{"github edited", ReadGitHubPull, gh, map[string]any{"action": "edited"}, "", false},
		{"github labeled", ReadGitHubPull, gh, map[string]any{"action": "labeled"}, "", false},
		{"github fork", ReadGitHubPull, gh, map[string]any{"pull_request.head.repo.id": 5}, PullOpened, true},
		{"github fork deleted", ReadGitHubPull, gh, map[string]any{"pull_request.head.repo": nil}, PullOpened, true},
		{"github bot", ReadGitHubPull, gh, map[string]any{"pull_request.user.type": "Bot"}, PullOpened, true},
		{"gitlab open", readGitLabPull, gl, nil, PullOpened, false},
		{"gitlab reopen", readGitLabPull, gl, map[string]any{"object_attributes.action": "reopen"}, PullReopened, false},
		{"gitlab new commit", readGitLabPull, gl, map[string]any{"object_attributes.action": "update", "object_attributes.oldrev": sha}, PullUpdated, false},
		{"gitlab update without commits", readGitLabPull, gl, map[string]any{"object_attributes.action": "update"}, "", false},
		{"gitlab approved", readGitLabPull, gl, map[string]any{"object_attributes.action": "approved"}, "", false},
		{"gitlab close", readGitLabPull, gl, map[string]any{"object_attributes.action": "close"}, PullClosed, false},
		{"gitlab merge", readGitLabPull, gl, map[string]any{"object_attributes.action": "merge"}, PullClosed, false},
		{"gitlab fork", readGitLabPull, gl, map[string]any{"object_attributes.source_project_id": 9}, PullOpened, true},
		{"gitlab dependabot branch", readGitLabPull, gl, map[string]any{"object_attributes.source_branch": "dependabot/go/x"}, PullOpened, true},
		{"gitlab renovate branch", readGitLabPull, gl, map[string]any{"object_attributes.source_branch": "renovate/x"}, PullOpened, true},
		{"gitlab bot author", readGitLabPull, gl, map[string]any{"user.username": "renovate-bot"}, PullOpened, true},
		{"gitlab bot's name", readGitLabPull, gl, map[string]any{"user.name": "Release Bot"}, PullOpened, true},
		{"gitlab a bot acts on a person's", readGitLabPull, gl, map[string]any{"user.username": "labelbot", "user.id": 7}, PullOpened, false},
		{"gitea opened", readGiteaPull, gt, nil, PullOpened, false},
		{"gitea reopened", readGiteaPull, gt, map[string]any{"action": "reopened"}, PullReopened, false},
		{"gitea synchronized", readGiteaPull, gt, map[string]any{"action": "synchronized"}, PullUpdated, false},
		{"gitea closed", readGiteaPull, gt, map[string]any{"action": "closed"}, PullClosed, false},
		{"gitea edited", readGiteaPull, gt, map[string]any{"action": "edited"}, "", false},
		{"gitea fork", readGiteaPull, gt, map[string]any{"pull_request.head.repo_id": 4}, PullOpened, true},
		{"gitea fork deleted", readGiteaPull, gt, map[string]any{"pull_request.head.repo": nil}, PullOpened, true},
		{"gitea bot author", readGiteaPull, gt, map[string]any{"pull_request.user.login": "RenovateBot"}, PullOpened, true},
		{"gitea bot branch", readGiteaPull, gt, map[string]any{"pull_request.head.ref": "renovate/x"}, PullOpened, true},
	} {
		p, ok, err := c.read(payload(t, c.file, c.set))
		if err != nil || ok != (c.action != "") {
			t.Errorf("%s: %v %v", c.name, ok, err)
			continue
		}
		if !ok {
			continue
		}
		if p.Action != c.action || p.Fork != c.fork || p.Number == 0 || len(p.HeadSHA) != 40 || p.HeadRef == "" || p.Repo == "" {
			t.Errorf("%s: %+v", c.name, p)
		}
		in := p.PullInput
		in.Project, in.Provider, in.Deliveries = "shop", "github", DeliveryIDs("11111111-aaaa", []byte("x"))
		if err := in.Validate(); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// The values themselves, once for each provider.
	for _, c := range []struct {
		read reader
		file string
		want Pull
	}{
		{ReadGitHubPull, gh, Pull{PullInput{Action: PullOpened, Number: 2, HeadRef: "changes", HeadSHA: "ec26c3e57ca3a959ca5aad62de7213c562f8c821", UpdatedAt: "2019-05-15T15:20:33.000Z", Repo: "codertocat/hello-world", Installation: 1}}},
		{readGitLabPull, gl, Pull{PullInput{Action: PullOpened, Number: 16, HeadRef: "feature/booking-validation", HeadSHA: "e59094b8de0f2f91abbe4760a52d9137260252d8", UpdatedAt: "2026-01-16T05:56:25.000Z", Repo: "gitlab.example.com/flightjs/flight-management"}}},
		{readGiteaPull, gt, Pull{PullInput{Action: PullOpened, Number: 2, HeadRef: "changes", HeadSHA: "28e1879d029cb852e4844d9c718537df08844e03", UpdatedAt: "2026-03-13T11:52:11.000Z", Repo: "localhost:3000/gitea/webhooks"}}},
	} {
		p, ok, err := c.read(payload(t, c.file, nil))
		got, _ := json.Marshal(p)
		want, _ := json.Marshal(c.want)
		if !ok || err != nil || string(got) != string(want) {
			t.Errorf("%s: %v %s\nwant %s", c.file, err, got, want)
		}
	}
}

// What a reader refuses: no commit, no number, no time, an odd branch of the repository
// itself. A fork's branch is only shown, so it is cleaned and kept.
func TestPullReadersRefuse(t *testing.T) {
	const gh = "github_opened.json"
	for name, set := range map[string]map[string]any{
		"short commit":    {"pull_request.head.sha": "abc123"},
		"zero commit":     {"pull_request.head.sha": zeroCommit},
		"no time":         {"pull_request.updated_at": "yesterday"},
		"local zone":      {"pull_request.updated_at": "2026-01-01 10:00:00 CET"},
		"no number":       {"pull_request.number": 0},
		"huge number":     {"pull_request.number": maxPullNumber + 1},
		"odd branch":      {"pull_request.head.ref": "--upload-pack"},
		"no installation": {"installation": nil},
		"no base":         {"pull_request.base.repo": nil},
	} {
		if _, ok, err := ReadGitHubPull(payload(t, gh, set)); ok || err == nil {
			t.Errorf("%s: %v %v", name, ok, err)
		}
	}
	p, ok, err := ReadGitHubPull(payload(t, gh, map[string]any{"pull_request.head.ref": "-x\x1b[31m" + strings.Repeat("y", 400), "pull_request.head.repo": nil}))
	if !ok || err != nil || len(p.HeadRef) > 255 || strings.ContainsRune(p.HeadRef, 0x1b) {
		t.Errorf("a fork's branch: %v %v %q", ok, err, p.HeadRef)
	}
	// GitLab writes its time in more than one way; all come out alike.
	for _, at := range []string{"2026-01-16T05:56:25Z", "2026-01-16T06:56:25+01:00", "2026-01-16 05:56:25 UTC", "2026-01-16 07:56:25 +0200"} {
		if got, ok := pullTime(at); !ok || got != "2026-01-16T05:56:25.000Z" {
			t.Errorf("%s: %q %v", at, got, ok)
		}
	}
}

func TestPreviewHooksLookup(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _ := secretbox.New([]byte(strings.Repeat("k", 32)))
	secret := []byte("sdwh_PREVIEW-SECRET")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.W.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range []struct{ id, provider, repo string }{
		{"aaaaaaaaaaaaaaaaaaaaaaaa", ProviderGitLab, "http://gitlab.example.com/flightjs/flight-management.git"},
		{"bbbbbbbbbbbbbbbbbbbbbbbb", ProviderGitea, "http://localhost:3000/gitea/webhooks"},
	} {
		sealed, err := box.Seal(PreviewHookSecretAAD(c.id), secret)
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO projects(id, name, created_at) VALUES (?, ?, 'x')`, i+1, []string{"lab", "tea"}[i])
		exec(`INSERT INTO preview_settings(project_id, enabled, provider, repo_url, base_domain, hook_public_id, hook_secret, created_at, updated_at)
			VALUES (?, 1, ?, ?, 'pr.example.org', ?, ?, 'x', 'x')`, i+1, c.provider, c.repo, c.id, sealed)
	}
	p := PreviewHooks{DB: st, Box: box}
	sign := func(body []byte) string {
		m := hmac.New(sha256.New, secret)
		m.Write(body)
		return hex.EncodeToString(m.Sum(nil))
	}
	gitlab := func(token, event string) http.Header {
		h := http.Header{}
		h.Set("X-Gitlab-Token", token)
		h.Set("X-Gitlab-Event", event)
		h.Set("Idempotency-Key", "11111111-aaaa")
		return h
	}
	gitea := func(sig, event string) http.Header {
		h := http.Header{}
		h.Set("X-Gitea-Signature", sig)
		h.Set("X-Gitea-Event", event)
		h.Set("X-Gitea-Delivery", "22222222-bbbb")
		return h
	}
	lab, tea := payload(t, "gitlab_open.json", nil), payload(t, "gitea_opened.json", nil)
	for _, c := range []struct {
		id, project, delivery string
		h                     http.Header
		body                  []byte
	}{
		{"aaaaaaaaaaaaaaaaaaaaaaaa", "lab", "id:11111111-aaaa", gitlab(string(secret), "Merge Request Hook"), lab},
		{"bbbbbbbbbbbbbbbbbbbbbbbb", "tea", "id:22222222-bbbb", gitea(sign(tea), "pull_request"), tea},
	} {
		calls, found, err := p.Lookup(ctx, c.id, c.h, c.body)
		if !found || err != nil || len(calls) != 1 {
			t.Fatalf("%s: %v %v %v", c.project, calls, found, err)
		}
		var in PullInput
		if err := json.Unmarshal(calls[0].Input, &in); err != nil || in.Validate() != nil {
			t.Fatalf("%s: %v %s", c.project, err, calls[0].Input)
		}
		if calls[0].Action != "previews.event" || calls[0].Target != c.project || in.Project != c.project || calls[0].ActorID != "hook:"+c.id || in.Deliveries[0] != c.delivery || len(in.Deliveries) != 2 {
			t.Errorf("%s: %+v %+v", c.project, calls[0], in)
		}
	}
	for name, c := range map[string]struct {
		id   string
		h    http.Header
		body []byte
		want error // nil: no call and no error
	}{
		"wrong token":      {"aaaaaaaaaaaaaaaaaaaaaaaa", gitlab("nope", "Merge Request Hook"), lab, ErrUnauthorized},
		"wrong signature":  {"bbbbbbbbbbbbbbbbbbbbbbbb", gitea(sign(lab), "pull_request"), tea, ErrUnauthorized},
		"no delivery id":   {"bbbbbbbbbbbbbbbbbbbbbbbb", http.Header{"X-Gitea-Signature": {sign(tea)}, "X-Gitea-Event": {"pull_request"}}, tea, ErrUnauthorized},
		"gitlab push":      {"aaaaaaaaaaaaaaaaaaaaaaaa", gitlab(string(secret), "Push Hook"), lab, nil},
		"gitea push":       {"bbbbbbbbbbbbbbbbbbbbbbbb", gitea(sign(tea), "push"), tea, nil},
		"other repository": {"bbbbbbbbbbbbbbbbbbbbbbbb", gitea(sign(payload(t, "gitea_opened.json", map[string]any{"repository.clone_url": "http://localhost:3000/x/y.git"})), "pull_request"), payload(t, "gitea_opened.json", map[string]any{"repository.clone_url": "http://localhost:3000/x/y.git"}), IgnoredRepository},
	} {
		calls, found, err := p.Lookup(ctx, c.id, c.h, c.body)
		if !found || len(calls) != 0 || !errors.Is(err, c.want) {
			t.Errorf("%s: %v %v %v", name, calls, found, err)
		}
	}
	// A hook whose secret is gone (admin reset) refuses everything.
	exec(`UPDATE preview_settings SET hook_secret = NULL WHERE project_id = 1`)
	// Not even with the secret that stands in for it, which anybody can read in the source.
	for _, token := range []string{"", string(dummySecret)} {
		if _, found, err := p.Lookup(ctx, "aaaaaaaaaaaaaaaaaaaaaaaa", gitlab(token, "Merge Request Hook"), lab); !found || !errors.Is(err, ErrUnauthorized) {
			t.Errorf("no secret, token %q: %v %v", token, found, err)
		}
	}
	var written int
	if err := st.R.QueryRow(`SELECT (SELECT count(*) FROM webhook_deliveries) + (SELECT count(*) FROM previews)`).Scan(&written); err != nil || written != 0 {
		t.Errorf("reading wrote %d rows, %v", written, err)
	}
	if _, found, err := p.Lookup(ctx, "cccccccccccccccccccccccc", gitea("", "pull_request"), tea); found || err != nil {
		t.Errorf("unknown hook: %v %v", found, err)
	}
	// A database that cannot be read is not "no such hook".
	st.Close()
	if _, found, err := p.Lookup(ctx, "aaaaaaaaaaaaaaaaaaaaaaaa", gitlab(string(secret), "Merge Request Hook"), lab); !found || err == nil {
		t.Errorf("closed database: %v %v", found, err)
	}
}

func FuzzPullReaders(f *testing.F) {
	for _, file := range []string{"github_opened.json", "github_closed.json", "gitlab_open.json", "gitea_opened.json"} {
		f.Add(payload(f, file, nil))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		for _, read := range []reader{ReadGitHubPull, readGitLabPull, readGiteaPull} {
			p, ok, err := read(body)
			if !ok {
				continue
			}
			in := p.PullInput
			in.Project, in.Provider, in.Deliveries = "shop", "github", DeliveryIDs("11111111-aaaa", body)
			if verr := in.Validate(); err != nil || verr != nil {
				t.Fatalf("a read event that previews.event refuses: %v %v %+v", err, verr, p)
			}
		}
	})
}

// Nothing is called, and so nothing is audited, for what previews.event could only refuse.
func TestPullRefused(t *testing.T) {
	st, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.W.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`)
	exec(`INSERT INTO preview_settings(project_id, enabled, provider, repo_url, base_domain, created_at, updated_at) VALUES (1, 1, 'gitea', 'https://git.example.net/a/b', 'pr.example.org', 'x', 'x')`)
	now := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	ask := func(action string, fork bool) error {
		return PullRefused(t.Context(), st.R, "shop", Pull{PullInput: PullInput{Number: 1, Action: action, Fork: fork}}, []string{"id:12345678"}, now)
	}
	row := func(fork int) {
		exec(`DELETE FROM previews`)
		exec(`INSERT INTO previews(base_project, number, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
			VALUES ('shop', 1, 'active', ?, 'x', '0123456789012345678901234567890123456789', 'x', 'gitea', 'git.example.net', 'a/b', 'x', 'x', 'x')`, fork)
	}
	check := func(name string, got, want error) {
		t.Helper()
		if !errors.Is(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	check("own branch", ask(PullOpened, false), nil)
	check("a fork, forks off, no row", ask(PullOpened, true), IgnoredPreviews)
	check("its close", ask(PullClosed, true), IgnoredPreviews)
	row(1)
	check("a fork's row, forks off", ask(PullUpdated, true), IgnoredPreviews)
	check("its close still counts", ask(PullClosed, true), nil)
	exec(`INSERT INTO servers(name, state, cert_serial, cert_sha256, created_at, updated_at) VALUES ('fork', 'enrolled', 's', 'h', 'x', 'x')`)
	exec(`UPDATE preview_settings SET forks = 1, server_name = 'fork'`)
	check("forks on", ask(PullUpdated, true), nil)
	row(0)
	check("a fork's event for an own row", ask(PullUpdated, true), IgnoredPreviews)
	exec(`UPDATE preview_settings SET enabled = 0`)
	check("off", ask(PullUpdated, false), IgnoredPreviews)
	check("off, a close of an open one", ask(PullClosed, false), nil)
	exec(`DELETE FROM previews`)
	check("off, a close of none", ask(PullClosed, false), IgnoredPreviews)
	exec(`UPDATE preview_settings SET enabled = 1`)
	exec(`INSERT INTO webhook_deliveries(source, delivery, expires_at) VALUES ('pulls:1', 'id:12345678', '2026-03-02T00:00:00.000Z')`)
	check("seen before", ask(PullOpened, false), IgnoredRepeat)
	exec(`DELETE FROM webhook_deliveries`)
	exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?) INSERT INTO webhook_deliveries(source, delivery, expires_at) SELECT 'pulls:1:fork', 'f' || i, '2026-03-02T00:00:00.000Z' FROM n`, PullQuota)
	check("the forks' quota is full, own branch", ask(PullOpened, false), nil)
	check("the forks' quota is full, fork", ask(PullOpened, true), ErrBusy)
}

func TestBotNames(t *testing.T) {
	for name, want := range map[string]bool{"renovatebot": true, "project_123_bot_4ffca233d8298ea1": true, "group_7_bot_abc": true, "Group_7_Bot": true,
		"project_x_bot_1": false, "bottom": false, "ada": false} {
		if botName(name) != want {
			t.Errorf("%s: %v", name, !want)
		}
	}
}
