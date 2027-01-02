package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/commitstatus"
)

// Commit statuses and webhooks of GitLab, Gitea and Bitbucket (plan 0038 D).

type fakeStatuses struct {
	gate chan struct{} // when set, a send waits until it is closed
	mu   sync.Mutex
	sent []commitstatus.Status
	err  error
}

func (f *fakeStatuses) Send(_ context.Context, s commitstatus.Status) error {
	if f.gate != nil {
		<-f.gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, s)
	return f.err
}

// waitEnd waits for the status that says how the build ended. How many came before it is not
// known: one that says the work goes on is dropped when the build has ended by then.
func (f *fakeStatuses) waitEnd(t *testing.T) []commitstatus.Status {
	t.Helper()
	for n := 1; ; {
		got := f.wait(t, n)
		if last := got[len(got)-1].State; last != commitstatus.Pending && last != commitstatus.Running {
			return got
		}
		n = len(got) + 1
	}
}

func (f *fakeStatuses) wait(t *testing.T, n int) []commitstatus.Status {
	t.Helper()
	for range 500 {
		f.mu.Lock()
		got := append([]commitstatus.Status(nil), f.sent...)
		f.mu.Unlock()
		if len(got) >= n {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("fewer than %d statuses", n)
	return nil
}

const (
	fetchToken  = "FETCH-TOKEN-SENTINEL"
	writeToken  = "WRITE-TOKEN-SENTINEL"
	statusRepo  = "https://git.example.com/acme/app.git"
	statusOther = "https://git.example.com/acme/other"
)

func statusRig(t *testing.T) (*buildRig, *fakeStatuses) {
	t.Helper()
	g := newBuildRig(t)
	f := &fakeStatuses{}
	g.e.Statuses = f
	for name, tok := range map[string]string{"read": fetchToken, "write": writeToken} {
		must[GitTokenOut](g.svcRig, "git_tokens.set", m{"name": name, "host": "git.example.com", "username": "u", "token": tok})
	}
	must[GitTokenOut](g.svcRig, "git_tokens.set", m{"name": "elsewhere", "host": "gitlab.com", "username": "u", "token": "tok-elsewhere"})
	g.createGit("web", m{"git": m{"repo_url": statusRepo, "branch": "main"}})
	return g, f
}

func setSource(g *buildRig, extra m) (ServiceChangeOut, error) {
	git := m{"repo_url": statusRepo, "branch": "main", "credential": "read"}
	for k, v := range extra {
		git[k] = v
	}
	return callAs[ServiceChangeOut](g.svcRig, adminActor(), "services.set_git_source", m{"service": "p/web", "git": git})
}

func TestStatusSettings(t *testing.T) {
	g, _ := statusRig(t)
	for name, c := range map[string]m{
		"unknown provider":         {"status_provider": "github", "status_credential": "write"},
		"provider without a token": {"status_provider": "gitea"},
		"token without a provider": {"status_credential": "write"},
		"token removed with one":   {"status_provider": "", "status_credential": "write"},
		"no such token":            {"status_provider": "gitea", "status_credential": "nope"},
		"a token of another host":  {"status_provider": "gitea", "status_credential": "elsewhere"},
		"bitbucket elsewhere":      {"status_provider": "bitbucket", "status_credential": "write"},
		"gitea under a subpath":    {"status_provider": "gitea", "status_credential": "write", "repo_url": "https://git.example.com/a/b/c"},
		"with the GitHub App":      {"status_provider": "gitea", "status_credential": "write", "github": true, "credential": "", "repo_url": "https://github.com/a/b"},
	} {
		if _, err := setSource(g, c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// services.create (no fresh code) cannot attach a status token.
	for _, c := range []m{{"status_provider": "gitea", "status_credential": "write"}, {"status_credential": "write"}} {
		c["repo_url"], c["branch"] = statusRepo, "main"
		if _, err := callAs[ServiceChangeOut](g.svcRig, adminActor(), "services.create", m{"project": "p", "name": "x", "git": c}); err == nil {
			t.Errorf("create accepted %v", c)
		}
	}

	out, err := setSource(g, m{"status_provider": "gitea", "status_credential": "write"})
	if err != nil || out.Service.Git.StatusProvider != "gitea" || out.Service.Git.StatusCredential != "write" {
		t.Fatalf("%+v %v", out.Service.Git, err)
	}
	// Both uses of a token count, and a status token cannot be deleted.
	for _, tk := range must[GitTokensOut](g.svcRig, "git_tokens.list", m{}).Tokens {
		if want := map[string]int{"read": 1, "write": 1}[tk.Name]; tk.UsedBy != want {
			t.Errorf("%s used by %d", tk.Name, tk.UsedBy)
		}
	}
	if _, err := callAs[GitTokenNameIn](g.svcRig, adminActor(), "git_tokens.delete", m{"name": "write"}); err == nil {
		t.Fatal("a status token in use was deleted")
	}
	// Left out: kept while the repository is the same, cleared when it changes.
	out, err = setSource(g, m{"branch": "dev", "repo_url": "https://git.example.com/acme/app"})
	if err != nil || out.Service.Git.StatusProvider != "gitea" || out.Service.Git.StatusCredential != "write" {
		t.Fatalf("kept: %+v %v", out.Service.Git, err)
	}
	out, err = setSource(g, m{"repo_url": statusOther})
	if err != nil || out.Service.Git.StatusProvider != "" || out.Service.Git.StatusCredential != "" {
		t.Fatalf("cleared: %+v %v", out.Service.Git, err)
	}
	// Set again in the same call as a change; "" removes.
	if out, err = setSource(g, m{"status_provider": "gitlab", "status_credential": "write"}); err != nil || out.Service.Git.StatusProvider != "gitlab" {
		t.Fatalf("set with a change: %v", err)
	}
	if out, err = setSource(g, m{"status_provider": ""}); err != nil || out.Service.Git.StatusProvider != "" || out.Service.Git.StatusCredential != "" {
		t.Fatalf("removed: %+v %v", out.Service.Git, err)
	}
}

func queue(t *testing.T, g *buildRig, commit string) BuildStartOut {
	t.Helper()
	q, err := callAs[BuildStartOut](g.svcRig, seedSession(t, g.svcRig, "sess-st"), "builds.start", m{"service": "p/web", "commit": commit})
	if err != nil {
		t.Fatal(err)
	}
	return q
}

// The statuses follow the build and its deploy with the status token only, which no build
// request, log or error carries. A provider build has no installation id.
func TestProviderStatusesFollowTheBuildAndDeploy(t *testing.T) {
	g, f := statusRig(t)
	g.e.PanelDomain = func() string { return "panel.example.com" }
	if _, err := setSource(g, m{"status_provider": "gitea", "status_credential": "write"}); err != nil {
		t.Fatal(err)
	}
	commit := strings.Repeat("c", 40)
	q := queue(t, g, commit)
	first := f.wait(t, 1)[0]
	if first.State != commitstatus.Pending || first.Provider != "gitea" || first.Host != "git.example.com" || first.Repo != "acme/app" ||
		first.SHA != commit || first.Token != writeToken || first.URL != "https://panel.example.com/services/p/web/builds" {
		t.Fatalf("%+v", first.State)
	}
	if err := g.runJob(q.Job); err != nil {
		t.Fatal(err)
	}
	if got := f.wait(t, 3); got[1].State != commitstatus.Running || got[2].State != commitstatus.Running {
		t.Fatalf("%s %s", got[1].State, got[2].State)
	}
	raw, _ := json.Marshal(g.fb.reqs)
	if r := g.fb.reqs[0]; r.Token != fetchToken || strings.Contains(string(raw), writeToken) || strings.Contains(fmt.Sprint(r.Secrets()), writeToken) {
		t.Fatal("the build request's token is not the fetch token")
	}
	var installation, host any
	var job int64
	if err := g.st.R.QueryRow(`SELECT b.status_installation, b.status_host, d.job_id FROM builds b JOIN deploys d ON d.id = b.deploy_id`).Scan(&installation, &host, &job); err != nil {
		t.Fatal(err)
	}
	if installation != nil || host != "git.example.com" {
		t.Fatal(installation, host)
	}
	mustExec(t, g.st, `UPDATE deploys SET status = 'succeeded'`)
	g.e.DeployDone(jobs.Job{ID: job, Kind: jobs.KindDeploy})
	if last := f.wait(t, 4)[3]; last.State != "success" || last.SHA != commit {
		t.Fatalf("%s", last.State)
	}
}

// An edited source redirects no status: another host's token sends nothing, and a failed
// build's error carries no token.
func TestProviderStatusNeedsTheFrozenHost(t *testing.T) {
	g, f := statusRig(t)
	if _, err := setSource(g, m{"status_provider": "gitea", "status_credential": "write"}); err != nil {
		t.Fatal(err)
	}
	f.err = errors.New("commit status: git.example.com answered 401")
	q := queue(t, g, strings.Repeat("c", 40))
	f.wait(t, 1)
	mustExec(t, g.st, `UPDATE git_sources SET status_credential_id = (SELECT id FROM git_credentials WHERE name = 'elsewhere')`)
	g.fb.err = &build.Failure{Code: build.CodeBuild, Msg: "the Dockerfile has no FROM line"}
	if err := g.runJob(q.Job); err == nil || strings.Contains(err.Error(), writeToken) {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if n := len(f.wait(t, 1)); n != 1 {
		t.Fatalf("%d statuses were sent after the token's host changed", n)
	}
	var log string
	_ = g.st.R.QueryRow(`SELECT log FROM build_logs`).Scan(&log)
	if strings.Contains(log, writeToken) {
		t.Fatal("the status token is in the build log")
	}
}

// Bitbucket takes no status without a link, so none is sent without a panel domain.
func TestBitbucketStatusNeedsAPanelDomain(t *testing.T) {
	g := newBuildRig(t)
	f := &fakeStatuses{}
	g.e.Statuses = f
	must[GitTokenOut](g.svcRig, "git_tokens.set", m{"name": "write", "host": "bitbucket.org", "username": "u", "token": writeToken})
	g.createGit("web", m{"git": m{"repo_url": "https://bitbucket.org/acme/app", "branch": "main"}})
	must[ServiceChangeOut](g.svcRig, "services.set_git_source", m{"service": "p/web", "git": m{"repo_url": "https://bitbucket.org/acme/app", "branch": "main",
		"status_provider": "bitbucket", "status_credential": "write"}})
	queue(t, g, strings.Repeat("c", 40))
	time.Sleep(200 * time.Millisecond)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) != 0 {
		t.Fatalf("%d sent", len(f.sent))
	}
}

// No build fetches with a token that writes statuses, whichever call or service
// would make the two one.
func TestFetchAndStatusTokensStayApart(t *testing.T) {
	g, _ := statusRig(t)
	refused := func(name string, extra m) {
		t.Helper()
		if _, err := setSource(g, extra); err == nil || !strings.Contains(err.Error(), "store the status token separately") {
			t.Errorf("%s: %v", name, err)
		}
	}
	refused("one call", m{"status_provider": "gitea", "status_credential": "read"})
	if _, err := setSource(g, m{"status_provider": "gitea", "status_credential": "write"}); err != nil {
		t.Fatal(err)
	}
	refused("the kept status token becomes the fetch token", m{"credential": "write"})
	refused("swapped", m{"credential": "write", "status_provider": "gitea", "status_credential": "read"})

	g.createGit("other", m{"git": m{"repo_url": statusOther, "branch": "main"}})
	other := func(extra m) error {
		git := m{"repo_url": statusOther, "branch": "main"}
		for k, v := range extra {
			git[k] = v
		}
		_, err := callAs[ServiceChangeOut](g.svcRig, adminActor(), "services.set_git_source", m{"service": "p/other", "git": git})
		return err
	}
	for name, c := range map[string]m{
		"another service's status token fetches":    {"credential": "write"},
		"another service's fetch token as statuses": {"status_provider": "gitea", "status_credential": "read"},
	} {
		if err := other(c); err == nil || !strings.Contains(err.Error(), "store the status token separately") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Sharing one status token, or one fetch token, is fine.
	if err := other(m{"credential": "read", "status_provider": "gitea", "status_credential": "write"}); err != nil {
		t.Fatal(err)
	}
}

// The tokens of previews count too: what a preview fetches with never writes statuses for
// a service, and the other way round.
func TestPreviewTokensStayApart(t *testing.T) {
	g, _ := statusRig(t)
	mustExec(t, g.st, `INSERT INTO projects(name, created_at) VALUES ('shop', 'x')`)
	for name, column := range map[string]string{"write": "status_credential_id", "read": "credential_id"} {
		mustExec(t, g.st, `DELETE FROM preview_settings`)
		mustExec(t, g.st, `INSERT INTO preview_settings(project_id, provider, repo_url, `+column+`, base_domain, created_at, updated_at)
			SELECT p.id, 'gitea', 'https://git.example.com/a/b', c.id, 'pr.example.com', 'x', 'x' FROM projects p, git_credentials c WHERE p.name = 'shop' AND c.name = ?`, name)
		extra := m{"credential": "write"}
		if name == "read" {
			extra = m{"status_provider": "gitea", "status_credential": "read", "credential": ""}
		}
		if _, err := setSource(g, extra); err == nil || !strings.Contains(err.Error(), "store the status token separately") {
			t.Errorf("a preview's %s token: %v", column, err)
		}
	}
}

// A build's statuses arrive in the order they were made, and none that says it goes on
// follows its end.
func TestStatusOrder(t *testing.T) {
	for name, c := range map[string]struct {
		fail, deployed bool
		want           []string
	}{
		"in order":         {want: []string{"pending", "running", "running"}},
		"the build failed": {fail: true, want: []string{"pending", "failure"}},
		"deployed already": {deployed: true, want: []string{"pending", "success"}},
	} {
		t.Run(name, func(t *testing.T) {
			g, f := statusRig(t)
			if _, err := setSource(g, m{"status_provider": "gitea", "status_credential": "write"}); err != nil {
				t.Fatal(err)
			}
			f.gate = make(chan struct{})
			q := queue(t, g, strings.Repeat("c", 40))
			// The first send is under way (held) before anything else happens.
			time.Sleep(100 * time.Millisecond)
			if c.fail {
				g.fb.err = &build.Failure{Code: build.CodeBuild, Msg: "no"}
			}
			if err := g.runJob(q.Job); (err != nil) != c.fail {
				t.Fatal(err)
			}
			if c.deployed {
				var job int64
				if err := g.st.R.QueryRow(`SELECT job_id FROM deploys`).Scan(&job); err != nil {
					t.Fatal(err)
				}
				mustExec(t, g.st, `UPDATE deploys SET status = 'succeeded'`)
				g.e.DeployDone(jobs.Job{ID: job, Kind: jobs.KindDeploy})
			}
			close(f.gate)
			f.wait(t, len(c.want))
			time.Sleep(200 * time.Millisecond)
			var got []string
			for _, s := range f.wait(t, len(c.want)) {
				got = append(got, s.State)
			}
			if fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Fatalf("%v, want %v", got, c.want)
			}
		})
	}
}

func TestWebhookProvider(t *testing.T) {
	g, _ := statusRig(t)
	create := func(extra m) WebhookCreateOut {
		in := m{"service": "p/web"}
		for k, v := range extra {
			in[k] = v
		}
		return must[WebhookCreateOut](g.svcRig, "webhooks.create", in)
	}
	a := create(nil)
	b := create(m{"provider": "gitlab"})
	c := create(nil) // a rotation keeps the provider
	if a.Provider != "generic" || b.Provider != "gitlab" || c.Provider != "gitlab" || a.Secret == b.Secret || b.Secret == c.Secret || b.Path == c.Path {
		t.Fatal(a.Provider, b.Provider, c.Provider)
	}
	if got := must[WebhookOut](g.svcRig, "webhooks.get", m{"service": "p/web"}); got.Provider != "gitlab" {
		t.Fatal(got.Provider)
	}
	if _, err := callAs[WebhookCreateOut](g.svcRig, adminActor(), "webhooks.create", m{"service": "p/web", "provider": "github"}); err == nil {
		t.Fatal("an unknown provider was accepted")
	}
}
