package api

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/ciworkflow"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

// The deploy hook of a CI job (plan 0045 E), through the real route, resolver and actions.

const ciRepo = "ghcr.io/acme/shop-web"

var (
	digestA = "sha256:" + strings.Repeat("a", 64)
	digestB = "sha256:" + strings.Repeat("b", 64)
)

type ciHooks struct{ *webhook.Resolver }

func (ciHooks) GitHub(context.Context, http.Header, []byte) ([]webhook.Call, error) {
	return nil, webhook.ErrUnauthorized
}

type ciRig struct {
	t       *testing.T
	st      *store.Store
	reg     *actions.Registry
	url     string // the server's address
	path    string // of the hook
	secret  string
	mu      sync.Mutex // the server's goroutines write notices
	notices []alerts.Alert
}

func (g *ciRig) noticed() []alerts.Alert {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.notices)
}

func (g *ciRig) exec(q string, args ...any) {
	g.t.Helper()
	if _, err := g.st.W.Exec(q, args...); err != nil {
		g.t.Fatalf("%s: %v", q, err)
	}
}

func (g *ciRig) count(q string) (n int) {
	g.t.Helper()
	if err := g.st.R.QueryRow(q).Scan(&n); err != nil {
		g.t.Fatal(err)
	}
	return n
}

func (g *ciRig) call(name, input string) (any, error) {
	admin := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	res, err := g.reg.Invoke(context.Background(), admin, name, []byte(input), actions.Options{})
	return res.Out, err
}

func newCIRig(t *testing.T) *ciRig {
	t.Helper()
	st := storetest.Open(t)
	g := &ciRig{t: t, st: st}
	box, err := secretbox.New(bytes.Repeat([]byte{5}, 32))
	if err != nil {
		t.Fatal(err)
	}
	al, err := audit.New(st, slogDiscard())
	if err != nil {
		t.Fatal(err)
	}
	g.reg = actions.New(al, slogDiscard())
	sched, err := jobs.NewScheduler(jobs.Config{Store: jobs.NewStore(st, nil), Run: func(context.Context, jobs.Job) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	builds := &deploy.BuildEngine{DB: st, Box: box}
	deploy.RegisterServiceActions(g.reg, deploy.ServiceDeps{DB: st, Routes: deploy.NewRoutes(st, stubApplier{}, nil), Exposure: stubPorts{},
		Box: box, Builds: builds, Jobs: sched, Log: slogDiscard()})
	builds.RegisterImageHooks(g.reg, func(a alerts.Alert) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.notices = append(g.notices, a)
	})
	g.exec(`INSERT INTO users(id, username, scope, created_at) VALUES (1, 'admin', 'admin', 1)`)
	g.exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`)
	g.exec(`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 'web', ?, 80, 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, ciRepo+":first")
	out, err := g.call("image_hooks.create", `{"service":"shop/web"}`)
	if err != nil {
		t.Fatal(err)
	}
	hook := out.(deploy.ImageHookCreateOut)
	g.path, g.secret = hook.Path, hook.Secret
	srv := httptest.NewServer(New(Config{Hooks: ciHooks{&webhook.Resolver{DB: st, Box: box, Cache: webhook.DBReplay{DB: st},
		ImageHook: webhook.ImageHook(st, box, webhook.DBReplay{DB: st}, nil)}}, Actions: g.reg,
		// As cmd/serverdock wires it.
		RefusedPush: func(ctx context.Context, service, commit string) error {
			return deploy.NoteRefusedPush(ctx, st, service, commit, time.Now())
		}}).Handler())
	t.Cleanup(srv.Close)
	g.url = srv.URL
	return g
}

// run runs the step of the written workflow that asks for the deploy, as GitHub would.
func (g *ciRig) run(runID, image string) (string, error) {
	g.t.Helper()
	text, err := ciworkflow.Generate(ciworkflow.Params{Project: "shop", Service: "web", Image: ciRepo, Branch: "main", Dockerfile: "Dockerfile", Folder: ".", Arch: "amd64"})
	if err != nil {
		g.t.Fatal(err)
	}
	_, step, _ := strings.Cut(text, "- name: Queue the deploy")
	_, script, ok := strings.Cut(step, "        run: |\n")
	if !ok {
		g.t.Fatal("the workflow has no posting step")
	}
	// GitHub runs a step with "bash -e".
	cmd := exec.Command("bash", "-e", "-c", strings.ReplaceAll(script, "\n          ", "\n"))
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOOK_URL=" + g.url + g.path, "HOOK_SECRET=" + g.secret, "IMAGE_REF=" + image,
		"GITHUB_SHA=" + strings.Repeat("c", 40), "GITHUB_RUN_ID=" + runID, "GITHUB_RUN_ATTEMPT=1", "no_proxy=127.0.0.1"}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// post sends a signed delivery and returns the status code.
func (g *ciRig) post(delivery, body string) int {
	g.t.Helper()
	code, _ := g.postBody(delivery, body)
	return code
}

// postBody is post with the answer.
func (g *ciRig) postBody(delivery, body string) (int, string) {
	g.t.Helper()
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	req, _ := http.NewRequest("POST", g.url+g.path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(webhook.HeaderTimestamp, ts)
	req.Header.Set(webhook.HeaderDelivery, delivery)
	req.Header.Set(webhook.HeaderSignature, webhook.Sign([]byte(g.secret), ts, delivery, []byte(body)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatal(err)
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(answer)
}

// makeLive marks the deploy with number as the live one.
func (g *ciRig) makeLive(number int) {
	g.exec(`UPDATE deploys SET status = 'succeeded', committed_at = 'x' WHERE number = ?`, number)
	g.exec(`UPDATE services SET active_deploy_id = (SELECT id FROM deploys WHERE number = ?)`, number)
}

func TestTheWorkflowsStepQueuesADeploy(t *testing.T) {
	g := newCIRig(t)
	a, b := ciRepo+"@"+digestA, ciRepo+"@"+digestB

	out, err := g.run("1001", a)
	if err != nil || !strings.Contains(out, `"status":"queued"`) {
		t.Fatalf("%v: %s", err, out)
	}
	var kind, id, image string
	if err := g.st.R.QueryRow(`SELECT j.actor_kind, j.actor_id, s.image_ref FROM deploys d JOIN jobs j ON j.id = d.job_id JOIN services s ON s.id = d.service_id`).Scan(&kind, &id, &image); err != nil {
		t.Fatal(err)
	}
	if kind != "webhook" || !strings.HasPrefix(id, "imagehook:") || image != a {
		t.Errorf("job of %s %s, image %s", kind, id, image)
	}
	if n := g.noticed(); len(n) != 1 || n[0].Kind != alerts.KindCIDeploy || !strings.Contains(n[0].Detail, "cccccccccccc") || strings.Contains(n[0].Detail, g.secret) {
		t.Errorf("notice: %+v", n)
	}
	// The same run again, and another run for the same image while it waits: one deploy.
	if out, err := g.run("1001", a); err != nil || !strings.Contains(out, `"ignored":"already received"`) {
		t.Fatalf("the same delivery again: %v: %s", err, out)
	}
	if out, err := g.run("1002", a); err != nil || !strings.Contains(out, `"accepted":1`) {
		t.Fatalf("another run for the same image: %v: %s", err, out)
	}
	// The image that runs: nothing to do.
	g.makeLive(1)
	if out, err := g.run("1003", a); err != nil || !strings.Contains(out, `"status":"live"`) {
		t.Fatalf("live: %v: %s", err, out)
	}
	if n := g.count(`SELECT COUNT(*) FROM deploys`); n != 1 || len(g.noticed()) != 1 {
		t.Fatalf("%d deploys, %d notices", n, len(g.noticed()))
	}
	// A newer image goes live; the earlier one is then refused.
	if out, err := g.run("1004", b); err != nil {
		t.Fatalf("second image: %v: %s", err, out)
	}
	g.makeLive(2)
	out, err = g.run("1005", a)
	if err == nil || !strings.Contains(out, "refused the deploy") || strings.Contains(out, "ran here before") || strings.Contains(out, "has the request") {
		t.Fatalf("an earlier image: %v: %s", err, out)
	}
	if n := g.count(`SELECT COUNT(*) FROM deploys`); n != 2 {
		t.Fatalf("%d deploys", n)
	}
}

func TestTheHookRefuses(t *testing.T) {
	g := newCIRig(t)
	for name, image := range map[string]string{
		"another repository": "ghcr.io/acme/other@" + digestA,
		"another registry":   "docker.io/acme/shop-web@" + digestA,
		"a tag":              ciRepo + ":latest",
		"a tag and a digest": ciRepo + ":latest@" + digestA,
	} {
		if out, err := g.run("2000-"+strings.ReplaceAll(name, " ", "-"), image); err == nil || strings.Contains(out, "has the request") {
			t.Errorf("%s: %v: %s", name, err, out)
		}
	}
	post := func(secret string, at time.Time, delivery, body string) int {
		ts := strconv.FormatInt(at.Unix(), 10)
		req, _ := http.NewRequest("POST", g.url+g.path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(webhook.HeaderTimestamp, ts)
		req.Header.Set(webhook.HeaderDelivery, delivery)
		req.Header.Set(webhook.HeaderSignature, webhook.Sign([]byte(secret), ts, delivery, []byte(body)))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	good := `{"image":"` + ciRepo + "@" + digestA + `"}`
	for name, c := range map[string]struct {
		secret, body string
		at           time.Time
		want         int
	}{
		"a wrong secret":    {"sdci_wrong", good, time.Now(), 401},
		"an old timestamp":  {g.secret, good, time.Now().Add(-6 * time.Minute), 401},
		"not JSON":          {g.secret, "x", time.Now(), 400},
		"an unknown field":  {g.secret, `{"image":"x","service":"shop/web"}`, time.Now(), 400},
		"two values":        {g.secret, good + good, time.Now(), 400},
		"a short commit":    {g.secret, `{"image":"x","commit":"abc"}`, time.Now(), 400},
		"a body over 4 KiB": {g.secret, good + strings.Repeat(" ", 5000), time.Now(), 400},
	} {
		if got := post(c.secret, c.at, "delivery-"+strings.ReplaceAll(name, " ", "-"), c.body); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
	if n := g.count(`SELECT COUNT(*) FROM deploys`); n != 0 {
		t.Fatalf("%d deploys were queued", n)
	}
	// The newest refusal of a signed request is kept for the page; what was refused before
	// the action ran (a wrong secret, a bad body) is not.
	hook := func() deploy.ImageHookOut {
		out, err := g.call("image_hooks.get", `{"service":"shop/web"}`)
		if err != nil {
			t.Fatal(err)
		}
		return out.(deploy.ImageHookOut)
	}
	if h := hook(); h.RefusedAt == "" || h.Refusal == "" || strings.Contains(h.Refusal, g.secret) {
		t.Fatalf("no refusal was kept: %+v", h)
	}
	// A call that did not run is forgotten: the same delivery runs once the reason is gone.
	g.exec(`INSERT INTO service_volumes(service_id, kind, host_path, target, read_only, created_at) VALUES (1, 'bind', '/srv', '/srv', 1, 'x')`)
	if out, err := g.run("3000", ciRepo+"@"+digestA); err == nil || !strings.Contains(out, "refused the deploy") || strings.Contains(out, "folder of the server") {
		t.Fatalf("beside a bind mount: %v: %s", err, out)
	}
	if h := hook(); !strings.Contains(h.Refusal, "folder of the server") {
		t.Fatalf("the refusal: %q", h.Refusal)
	}
	g.exec(`DELETE FROM service_volumes`)
	if out, err := g.run("3000", ciRepo+"@"+digestA); err != nil || !strings.Contains(out, `"status":"queued"`) {
		t.Fatalf("the same delivery again: %v: %s", err, out)
	}
	if h := hook(); h.RefusedAt != "" || h.Refusal != "" {
		t.Fatalf("a taken request left the refusal: %+v", h)
	}
	// The refusal goes with its hook.
	if code := post(g.secret, time.Now(), "other-repo-1", `{"image":"ghcr.io/acme/other@`+digestA+`"}`); code >= 500 || hook().Refusal == "" {
		t.Fatalf("%d %+v", code, hook())
	}
	// A deleted hook verifies nothing.
	if _, err := g.call("image_hooks.delete", `{"service":"shop/web"}`); err != nil {
		t.Fatal(err)
	}
	if got := post(g.secret, time.Now(), "after-delete-1", good); got != 401 {
		t.Errorf("after delete: %d", got)
	}
	if n := g.count(`SELECT COUNT(*) FROM meta WHERE key LIKE 'image_hook_refused.%'`); n != 0 || hook().Refusal != "" {
		t.Errorf("%d refusals are left after the delete", n)
	}
}

// The action is for the hook alone, and the file and the answers hold no secret.
func TestCIWorkflowAction(t *testing.T) {
	g := newCIRig(t)
	if _, err := g.call("services.deploy_image", `{"service":"shop/web","image":"`+ciRepo+"@"+digestA+`"}`); err == nil {
		t.Error("an administrator ran the hook's action")
	}
	g.exec(`INSERT INTO registries(host, username, secret, allow_private, created_at, updated_at) VALUES ('ghcr.io', 'u', x'00', 0, 'x', 'x')`)
	out, err := g.call("ci.workflow", `{"service":"shop/web","branch":"main"}`)
	if err != nil {
		t.Fatal(err)
	}
	w := out.(deploy.WorkflowOut)
	if w.Repository != ciRepo || !w.Exists || !w.RegistryCredential || w.Environment != "serverdock-shop.web" || w.File != ".github/workflows/serverdock-shop.web.yml" {
		t.Errorf("%+v", w)
	}
	if !slices.Equal(w.Secrets, []string{"SERVERDOCK_HOOK_URL", "SERVERDOCK_HOOK_SECRET"}) || !strings.Contains(strings.Join(w.Warnings, " "), "everyone who can push to the repository can deploy") {
		t.Errorf("secrets and warnings: %v %v", w.Secrets, w.Warnings)
	}
	hookID := strings.TrimPrefix(g.path, "/api/v1/hooks/")
	for _, v := range []string{g.secret, strings.TrimPrefix(g.secret, "sdci_"), hookID, g.url} {
		if strings.Contains(w.Workflow, v) {
			t.Errorf("the workflow holds %q", v)
		}
	}
	var sealed sql.RawBytes
	rows, err := g.st.R.Query(`SELECT secret FROM image_hooks`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := rows.Scan(&sealed); err != nil || bytes.Contains(sealed, []byte(g.secret)) {
			t.Errorf("the secret is stored in clear: %v", err)
		}
	}
	rows.Close()
	// The processor: this server's by itself; an enrolled server's has to be said.
	if out, err := g.call("ci.workflow", `{"service":"shop/web","branch":"main","arch":"arm64"}`); err != nil || !strings.Contains(out.(deploy.WorkflowOut).Workflow, "runs-on: ubuntu-24.04-arm ") {
		t.Errorf("arm64: %v", err)
	}
	g.exec(`INSERT INTO servers(name, state, created_at, updated_at, cert_serial, cert_sha256) VALUES ('edge', 'enrolled', 'x', 'x', 's', 's')`)
	g.exec(`INSERT INTO projects(id, name, server_name, created_at) VALUES (2, 'far', 'edge', 'x')`)
	g.exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (2, 2, 'web', ?, 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, ciRepo+":first")
	if _, err := g.call("ci.workflow", `{"service":"far/web","branch":"main"}`); err == nil || !strings.Contains(err.Error(), "processor") {
		t.Errorf("an enrolled server without arch: %v", err)
	}
	if _, err := g.call("ci.workflow", `{"service":"far/web","branch":"main","arch":"amd64"}`); err != nil {
		t.Errorf("an enrolled server with arch: %v", err)
	}
	// What a CI job cannot deploy to.
	for name, q := range map[string]string{
		"another registry": `UPDATE services SET image_ref = 'nginx:1'`,
		"a git source":     `INSERT INTO git_sources(service_id, kind, repo_url, branch, created_at, updated_at) VALUES (1, 'git', 'https://git.example/a/b', 'main', 'x', 'x')`,
	} {
		g.exec(q)
		if _, err := g.call("ci.workflow", `{"service":"shop/web","branch":"main"}`); err == nil {
			t.Errorf("%s: a workflow was written", name)
		}
	}
	if _, err := g.call("image_hooks.create", `{"service":"shop/web"}`); err == nil {
		t.Error("a hook was made for a git service")
	}
}

// Made-up digests cannot push out the versions that ran: after a prune, one that was live is
// still refused. Sending it again and again runs it only so often: refused deliveries are
// given back and counted apart, 20 an hour per hook, and over that they stay remembered and
// take places in the ordinary quota.
func TestAFloodOfDigestsKeepsTheHistory(t *testing.T) {
	const refusedAnHour = 20 // webhook.refusalQuota
	g := newCIRig(t)
	a := ciRepo + "@" + digestA
	if out, err := g.run("run-0001", a); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	g.makeLive(1)
	if out, err := g.run("run-0002", ciRepo+"@"+digestB); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	g.makeLive(2)
	g.exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at)
		SELECT 1, 10 + i, 'deploy', '{}', 'superseded', 'webhook', 'x', 'x' FROM n`, deploy.KeepDeploys+1)
	if _, err := deploy.PruneDeploys(context.Background(), g.st, 1); err != nil {
		t.Fatal(err)
	}
	out, err := g.run("run-0003", a)
	if err == nil || !strings.Contains(out, "refused the deploy") {
		t.Fatalf("a version that was live came back: %v: %s", err, out)
	}

	source := "imagehook:" + strings.TrimPrefix(g.path, "/api/v1/hooks/")
	places := func() int {
		return g.count(`SELECT COUNT(*) FROM webhook_deliveries WHERE source = '` + source + `'`)
	}
	apart := func() int {
		return g.count(`SELECT COUNT(*) FROM webhook_deliveries WHERE source = 'refused:` + source + `'`)
	}
	history := func() int {
		return g.count(`SELECT COUNT(*) FROM deploys WHERE service_id = 1 AND snapshot_json LIKE '%` + digestA + `%'`)
	}
	if places() != 2 || apart() != 1 || history() != 1 {
		t.Fatalf("before the flood: %d places, %d refused, %d rows of the version that ran", places(), apart(), history())
	}

	// One delivery sent over and over.
	ran, repeats := 0, 0
	for range 2 * webhook.ImageHookQuota {
		code, body := g.postBody("delivery-again", `{"image":"`+a+`"}`)
		switch {
		case code == http.StatusAccepted && strings.Contains(body, `"error":`):
			ran++
		case code == http.StatusAccepted && strings.Contains(body, string(webhook.IgnoredRepeat)):
			repeats++
		default:
			t.Fatalf("%d %s", code, body)
		}
	}
	if ran != refusedAnHour || repeats != 2*webhook.ImageHookQuota-refusedAnHour {
		t.Errorf("the refusal ran %d times and %d were repeats", ran, repeats)
	}
	if places() != 3 || apart() != refusedAnHour || history() != 1 {
		t.Errorf("after the flood: %d places, %d refused, %d rows of the version that ran", places(), apart(), history())
	}
	// The ordinary quota is not used up: a new version is still taken.
	if code, body := g.postBody("delivery-new", `{"image":"`+ciRepo+`@sha256:`+strings.Repeat("e", 64)+`"}`); code != http.StatusAccepted || !strings.Contains(body, `"accepted":1`) {
		t.Fatalf("a new version after the flood: %d %s", code, body)
	}

	// Over the separate limit a new delivery id stays and takes a place, so these end in 429.
	free := webhook.ImageHookQuota - places()
	answered, busy := 0, 0
	for i := range free + 5 {
		switch code := g.post(fmt.Sprintf("delivery-%04d", i), `{"image":"`+a+`"}`); code {
		case http.StatusAccepted:
			answered++
		case http.StatusTooManyRequests:
			busy++
		default:
			t.Fatalf("%d", code)
		}
	}
	if answered != free || busy != 5 || apart() != refusedAnHour || history() != 1 {
		t.Errorf("%d answered of %d free, %d refused as too many, %d counted apart, %d rows", answered, free, busy, apart(), history())
	}
}

// A proxy in front of the panel that answers the first try with an error page: the retry is
// answered, and the job succeeds.
func TestTheStepSurvivesARetry(t *testing.T) {
	g := newCIRig(t)
	panel, err := url.Parse(g.url)
	if err != nil {
		t.Fatal(err)
	}
	var tries atomic.Int32
	forward := httputil.NewSingleHostReverseProxy(panel)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tries.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "<html><body>502 Bad Gateway</body></html>")
			return
		}
		r.Host = panel.Host
		forward.ServeHTTP(w, r)
	}))
	defer front.Close()
	g.url = front.URL
	out, err := g.run("run-0001", ciRepo+"@"+digestA)
	if err != nil || tries.Load() != 2 || !strings.Contains(out, `"status":"queued"`) {
		t.Fatalf("%v after %d tries: %s", err, tries.Load(), out)
	}
}

// The first run without its secrets says which one is missing.
func TestTheStepNamesAMissingSecret(t *testing.T) {
	g := newCIRig(t)
	g.url, g.path = "", ""
	out, err := g.run("run-0001", ciRepo+"@"+digestA)
	if err == nil || !strings.Contains(out, "add the secret SERVERDOCK_HOOK_URL to the environment serverdock-shop.web") {
		t.Fatalf("%v: %s", err, out)
	}
}

// Rules of the hook and of the workflow.
func TestImageHookRules(t *testing.T) {
	g := newCIRig(t)
	if info, ok := g.reg.Lookup("image_hooks.create"); !ok || !info.Sensitive {
		t.Error("creating a hook must need a fresh second factor")
	}
	refused := func(what, sqlSet, want string) {
		t.Helper()
		g.exec(sqlSet)
		for _, name := range []string{"image_hooks.create", "ci.workflow"} {
			in := `{"service":"shop/web"}`
			if name == "ci.workflow" {
				in = `{"service":"shop/web","branch":"main"}`
			}
			if _, err := g.call(name, in); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %s: %v", what, name, err)
			}
		}
		g.exec(`UPDATE services SET image_ref = '` + ciRepo + `:first'`)
		g.exec(`DELETE FROM databases`)
	}
	refused("built here", `UPDATE services SET image_ref = 'serverdock.invalid/s1:b1'`, "was built here")
	refused("a database", `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (1, 'postgres', 'd', 'u', 'x')`, "a database is not deployed by a CI job")
	// Another registry: the workflow has nowhere to push to.
	g.exec(`UPDATE services SET image_ref = 'docker.io/acme/shop-web:first'`)
	if _, err := g.call("ci.workflow", `{"service":"shop/web","branch":"main"}`); err == nil || !strings.Contains(err.Error(), "ghcr.io") {
		t.Errorf("another registry: %v", err)
	}
	g.exec(`UPDATE services SET image_ref = '` + ciRepo + `:first'`)

	// A stored entry without a password is no credential, and only then is one asked for.
	warnings := func() (bool, string) {
		t.Helper()
		out, err := g.call("ci.workflow", `{"service":"shop/web","branch":"main"}`)
		if err != nil {
			t.Fatal(err)
		}
		w := out.(deploy.WorkflowOut)
		return w.RegistryCredential, strings.Join(w.Warnings, " ")
	}
	g.exec(`INSERT INTO registries(host, username, secret, allow_private, created_at, updated_at) VALUES ('ghcr.io', NULL, NULL, 0, 'x', 'x')`)
	if has, text := warnings(); has || !strings.Contains(text, "needs a registry credential") || !strings.Contains(text, "old workflow again") {
		t.Errorf("without a password: %v %s", has, text)
	}
	g.exec(`UPDATE registries SET username = 'u', secret = x'00'`)
	if has, text := warnings(); !has || strings.Contains(text, "needs a registry credential") {
		t.Errorf("with a password: %v %s", has, text)
	}

	// A delivery is noted on the hook.
	if out, err := g.run("run-0001", ciRepo+"@"+digestA); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if n := g.count(`SELECT COUNT(*) FROM image_hooks WHERE last_used_at IS NOT NULL`); n != 1 {
		t.Error("last_used_at was not written")
	}
	// An image that went live by its tag is known by the digest it ran with.
	g.exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, repo_digest, status, committed_at, actor_kind, actor_id, created_at)
		VALUES (1, 90, 'deploy', json_object('image_ref', ?), ?, 'succeeded', 'x', 'user', '1', 'x')`, ciRepo+":first", ciRepo+"@"+digestB)
	if out, err := g.run("run-0002", ciRepo+"@"+digestB); err == nil || !strings.Contains(out, "refused the deploy") {
		t.Fatalf("an image that was live by tag: %v: %s", err, out)
	}
}

// What the page says beside the file.
func TestCIWorkflowWarnings(t *testing.T) {
	g := newCIRig(t)
	out, err := g.call("ci.workflow", `{"service":"shop/web","branch":"main"}`)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(out.(deploy.WorkflowOut).Warnings, " ")
	for _, want := range []string{"create the environment", `push to the branch "main" can still deploy and can read both secrets`,
		"the same program can have another digest", "runs with this app's variables, secrets and volumes"} {
		if !strings.Contains(all, want) {
			t.Errorf("no warning says %q: %s", want, all)
		}
	}
}

// A CI job's push to an app that a restore holds, or that was moved, queues nothing and is
// noted on the app.
func TestCIPushToAHeldAppIsNoted(t *testing.T) {
	for name, stop := range map[string]string{
		"held": `UPDATE services SET restore_hold = 1`,
		"moved": `INSERT INTO app_moves(mode, from_service_id, from_ref, to_ref, to_server, to_instance, to_cert_serial, state, choices_json, actor_kind, actor_id, created_at)
			SELECT 'move', id, 'shop/web', 'shop-2/web', 'web2', 'i', 's', 'switched', '{}', 'user', '1', 'x' FROM services`,
	} {
		t.Run(name, func(t *testing.T) {
			g := newCIRig(t)
			g.exec(stop)
			commit := strings.Repeat("c", 40)
			if got := g.post("push-held-1", `{"image":"`+ciRepo+"@"+digestA+`","commit":"`+commit+`"}`); got != 202 {
				t.Fatalf("%d", got)
			}
			if n := g.count(`SELECT count(*) FROM deploys WHERE status = 'queued'`); n != 0 {
				t.Fatalf("%d deploys queued", n)
			}
			if n := g.count(`SELECT count(*) FROM services WHERE refused_push_at IS NOT NULL AND refused_push_commit = '` + commit + `'`); n != 1 {
				t.Fatal("the refused push is not noted on the app")
			}
		})
	}
}
