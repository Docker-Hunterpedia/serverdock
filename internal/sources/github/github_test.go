package github

import (
	"bytes"
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/gitrefs"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

var testKey = sync.OnceValue(func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
})

func keyPEM() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(testKey())}))
}

// The JWT verifies with the app's public key and carries iat 60 s back, exp 9 min ahead.
func TestJWT(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tok, err := JWT(42, testKey(), now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatal(tok)
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&testKey().PublicKey, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatal(err)
	}
	var h struct{ Alg, Typ string }
	hb, _ := base64.RawURLEncoding.DecodeString(parts[0])
	_ = json.Unmarshal(hb, &h)
	var c struct {
		Iat, Exp int64
		Iss      string
	}
	cb, _ := base64.RawURLEncoding.DecodeString(parts[1])
	_ = json.Unmarshal(cb, &c)
	if h.Alg != "RS256" || c.Iss != "42" || c.Iat != now.Unix()-60 || c.Exp != now.Unix()+540 {
		t.Fatalf("%+v %+v", h, c)
	}
}

// fakeGH is a fake api.github.com.
type fakeGH struct {
	mu       sync.Mutex
	calls    []string
	auths    []string
	bodies   []string
	statuses []map[string]string
	// tokenNames puts the repository in the token answer; repoID answers GET /repos (plan 0066).
	tokenNames bool
	repoID     int
	// fail answers the token request with this status and these headers.
	fail       int
	failHeader map[string]string
}

func (f *fakeGH) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	f.auths = append(f.auths, r.Header.Get("Authorization"))
	f.bodies = append(f.bodies, string(b))
	f.mu.Unlock()
	switch {
	case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/app-manifests/"):
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 77, "slug": "serverdock-abc", "html_url": "https://github.com/apps/serverdock-abc",
			"client_id": "Iv1.x", "client_secret": "CLIENTSECRET-SENTINEL", "webhook_secret": "WEBHOOKSECRET-SENTINEL", "pem": keyPEM()})
	case r.Method == "GET" && r.URL.Path == "/repos/acme/app/installation":
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 9001})
	case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/installation"):
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
	case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/app/installations/") && f.fail != 0:
		for k, v := range f.failHeader {
			w.Header().Set(k, v)
		}
		w.WriteHeader(f.fail)
	case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/app/installations/"):
		w.WriteHeader(201)
		out := map[string]any{"token": "ghs_INSTALLTOKEN_SENTINEL"}
		if f.tokenNames {
			out["repositories"] = []map[string]any{{"id": 555, "full_name": "Acme/App"}}
		}
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == "GET" && r.URL.Path == "/repos/acme/app" && f.repoID != 0:
		_ = json.NewEncoder(w).Encode(map[string]any{"id": f.repoID, "full_name": "Acme/App"})
	case r.Method == "POST" && strings.Contains(r.URL.Path, "/statuses/"):
		var m map[string]string
		_ = json.Unmarshal(b, &m)
		f.mu.Lock()
		f.statuses = append(f.statuses, m)
		f.mu.Unlock()
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{}`))
	default:
		w.WriteHeader(500)
	}
}

func newApp(t *testing.T) (*App, *fakeGH, *store.Store) {
	t.Helper()
	st := storetest.Open(t)
	box, _ := secretbox.New(bytes.Repeat([]byte{5}, 32))
	f := &fakeGH{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	a := &App{DB: st, Box: box, Cache: webhook.DBReplay{DB: st}, client: srv.Client(), apiBase: srv.URL, webBase: "https://github.com"}
	return a, f, st
}

func connect(t *testing.T, a *App) {
	t.Helper()
	state, err := a.BeginManifest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Complete(context.Background(), "code-1234567", state); err != nil {
		t.Fatal(err)
	}
}

// The manifest flow: the state must match once; the app's secrets are sealed and
// never in clear in the database or the status.
func TestManifestFlowSealsTheSecrets(t *testing.T) {
	a, f, st := newApp(t)
	ctx := context.Background()
	m := NewManifest("panel.example.com", "abc")
	if m.HookAttributes["url"] != "https://panel.example.com/api/v1/hooks/github" || m.DefaultPermissions["contents"] != "read" ||
		m.DefaultPermissions["statuses"] != "write" || m.DefaultPermissions["pull_requests"] != "read" || len(m.DefaultPermissions) != 4 ||
		strings.Join(m.DefaultEvents, " ") != "push pull_request" || m.Public {
		t.Fatalf("%+v", m)
	}
	state, err := a.BeginManifest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Complete(ctx, "code-1234567", strings.Repeat("0", 48)); err == nil {
		t.Fatal("a wrong state was accepted")
	}
	s, err := a.Complete(ctx, "code-1234567", state)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Connected || s.AppID != 77 || s.InstallURL != "https://github.com/apps/serverdock-abc/installations/new" {
		t.Fatalf("%+v", s)
	}
	// The state is single-use.
	if _, err := a.Complete(ctx, "code-1234567", state); err == nil {
		t.Fatal("completed twice")
	}
	var dump string
	_ = st.R.QueryRow(`SELECT CAST(private_key AS TEXT) || CAST(webhook_secret AS TEXT) || CAST(client_secret AS TEXT) FROM github_app`).Scan(&dump)
	for _, sentinel := range []string{"CLIENTSECRET-SENTINEL", "WEBHOOKSECRET-SENTINEL", "PRIVATE KEY"} {
		if strings.Contains(dump, sentinel) {
			t.Fatalf("%s stored in clear", sentinel)
		}
	}
	raw, _ := json.Marshal(s)
	if strings.Contains(string(raw), "SENTINEL") {
		t.Fatal("the status leaks a secret")
	}
	if f.calls[0] != "POST /app-manifests/code-1234567/conversions" || f.auths[0] != "" {
		t.Fatalf("%v %v", f.calls, f.auths)
	}
}

func TestInstallationTokenAndStatus(t *testing.T) {
	a, f, _ := newApp(t)
	ctx := context.Background()
	if _, err := a.Token(ctx, 1, "acme/app"); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("not connected: %v", err)
	}
	connect(t, a)
	inst, err := a.InstallationFor(ctx, "Acme/App")
	if err != nil || inst != 9001 {
		t.Fatalf("%d %v", inst, err)
	}
	if _, err := a.InstallationFor(ctx, "acme/other"); err == nil {
		t.Fatal("found an installation that does not exist")
	}
	tok, err := a.Token(ctx, inst, "acme/app")
	if err != nil || tok != "ghs_INSTALLTOKEN_SENTINEL" {
		t.Fatalf("%q %v", tok, err)
	}
	sha := strings.Repeat("d", 40)
	if err := a.SetStatus(ctx, inst, "acme/app", sha, "success", "Deployed (#3)", ""); err != nil {
		t.Fatal(err)
	}
	if len(f.statuses) != 1 || f.statuses[0]["state"] != "success" || f.statuses[0]["context"] != "ServerDock" {
		t.Fatalf("%+v", f.statuses)
	}
	// The build token asks for contents:read only; the status token for statuses:write only.
	var sawRead, sawWrite bool
	for i, c := range f.calls {
		if strings.HasPrefix(c, "POST /app/installations/") {
			if !strings.HasPrefix(f.auths[i], "Bearer ") {
				t.Fatal("an installation token was asked for without the app's JWT")
			}
			sawRead = sawRead || f.bodies[i] == `{"permissions":{"contents":"read"},"repositories":["app"]}`
			sawWrite = sawWrite || f.bodies[i] == `{"permissions":{"statuses":"write"},"repositories":["app"]}`
		}
		if strings.Contains(c, "/statuses/") && f.auths[i] != "token ghs_INSTALLTOKEN_SENTINEL" {
			t.Fatal("the status was not sent with the installation token")
		}
	}
	if !sawRead || !sawWrite {
		t.Fatalf("token permissions: %v", f.bodies)
	}
	for _, bad := range []struct{ repo, sha, state string }{{"acme/app", "abc", "success"}, {"acme/app", sha, "done"}, {"../x", sha, "success"}} {
		if a.SetStatus(ctx, inst, bad.repo, bad.sha, bad.state, "", "") == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func ghSign(secret, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// Push events: signature first, replays refused, only the pushed branch of services
// that build that repository from GitHub with automatic builds on.
func TestPushTurnsIntoBuildsOfMatchingServices(t *testing.T) {
	a, _, st := newApp(t)
	ctx := context.Background()
	connect(t, a)
	exec := func(q string, args ...any) {
		if _, err := st.W.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	for i, name := range []string{"web", "worker", "other", "off"} {
		exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (?, 1, ?, 'serverdock.invalid/pending:none', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, i+1, name)
	}
	src := `INSERT INTO git_sources(service_id, kind, repo_url, branch, github_installation, github_repo, auto_deploy, created_at, updated_at) VALUES (?, 'github', 'https://github.com/acme/app', ?, 9001, ?, ?, 'x', 'x')`
	exec(src, 1, "main", "acme/app", 1)
	exec(src, 2, "main", "acme/app", 1)
	exec(src, 3, "dev", "acme/app", 1)
	exec(src, 4, "main", "acme/app", 0)
	sha := strings.Repeat("e", 40)
	body := []byte(`{"ref":"refs/heads/main","after":"` + sha + `","repository":{"full_name":"Acme/App"},"installation":{"id":9001}}`)
	hdr := func(delivery, sig, event string) http.Header {
		h := http.Header{}
		h.Set("X-Hub-Signature-256", sig)
		h.Set("X-GitHub-Delivery", delivery)
		h.Set("X-GitHub-Event", event)
		return h
	}
	secret := []byte("WEBHOOKSECRET-SENTINEL")
	calls, err := a.Push(ctx, hdr("11111111-aaaa", ghSign(secret, body), "push"), body)
	if err != nil || len(calls) != 2 {
		t.Fatalf("%v %v", calls, err)
	}
	for _, c := range calls {
		var in struct{ Service, Commit string }
		_ = json.Unmarshal(c.Input, &in)
		if c.ActorID != "github:77" || c.Action != "builds.start" || in.Commit != sha || in.Service != c.Target || (c.Target != "p/web" && c.Target != "p/worker") {
			t.Fatalf("%+v", c)
		}
	}
	if _, err := a.Push(ctx, hdr("11111111-aaaa", ghSign(secret, body), "push"), body); !errors.Is(err, webhook.ErrUnauthorized) {
		t.Fatalf("replay: %v", err)
	}
	if _, err := a.Push(ctx, hdr("22222222-bbbb", ghSign([]byte("wrong"), body), "push"), body); !errors.Is(err, webhook.ErrUnauthorized) {
		t.Fatalf("bad signature: %v", err)
	}
	// Other events, tags, deletions and other installations build nothing.
	for i, b := range []string{
		`{"ref":"refs/tags/v1","after":"` + sha + `","repository":{"full_name":"acme/app"},"installation":{"id":9001}}`,
		`{"ref":"refs/heads/main","after":"0000000000000000000000000000000000000000","deleted":true,"repository":{"full_name":"acme/app"},"installation":{"id":9001}}`,
		`{"ref":"refs/heads/main","after":"` + sha + `","repository":{"full_name":"acme/app"},"installation":{"id":1}}`,
		`{"ref":"refs/heads/--upload-pack","after":"` + sha + `","repository":{"full_name":"acme/app"},"installation":{"id":9001}}`,
	} {
		calls, err := a.Push(ctx, hdr("33333333-000"+string(rune('a'+i)), ghSign(secret, []byte(b)), "push"), []byte(b))
		if err != nil || len(calls) != 0 {
			t.Errorf("case %d: %v %v", i, calls, err)
		}
	}
	ping := []byte(`{"zen":"ping"}`) // a body that was not received yet
	calls, err = a.Push(ctx, hdr("44444444-cccc", ghSign(secret, ping), "ping"), ping)
	if err != nil || len(calls) != 0 {
		t.Fatalf("ping: %v %v", calls, err)
	}
	// With no app connected every delivery is refused the same way.
	if err := a.Disconnect(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Push(ctx, hdr("55555555-dddd", ghSign(secret, body), "push"), body); !errors.Is(err, webhook.ErrUnauthorized) {
		t.Fatalf("no app: %v", err)
	}
}

// Plan 0066 P0: one delivery builds at most 20 apps, and says how many it left out.
func TestPushSaysHowManyAppsAreLeftOut(t *testing.T) {
	a, _, st := newApp(t)
	connect(t, a)
	exec := func(q string, args ...any) {
		if _, err := st.W.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	add := func(i int) {
		exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (?, 1, ?, 'serverdock.invalid/pending:none', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, i, fmt.Sprintf("app%02d", i))
		exec(`INSERT INTO git_sources(service_id, kind, repo_url, branch, github_installation, github_repo, auto_deploy, created_at, updated_at) VALUES (?, 'github', 'https://github.com/acme/app', 'main', 9001, 'acme/app', 1, 'x', 'x')`, i)
	}
	body := []byte(`{"ref":"refs/heads/main","after":"` + strings.Repeat("e", 40) + `","repository":{"full_name":"acme/app"},"installation":{"id":9001}}`)
	push := func(delivery string) []webhook.Call {
		// Another push has another body; white space keeps it the same JSON.
		body := append(body[:len(body):len(body)], strings.Repeat(" ", int(delivery[0]-'0'))...)
		h := http.Header{}
		h.Set("X-Hub-Signature-256", ghSign([]byte("WEBHOOKSECRET-SENTINEL"), body))
		h.Set("X-GitHub-Delivery", delivery)
		h.Set("X-GitHub-Event", "push")
		calls, err := a.Push(context.Background(), h, body)
		if err != nil {
			t.Fatal(err)
		}
		return calls
	}
	for i := 1; i <= 20; i++ {
		add(i)
	}
	if calls := push("11111111-aaaa"); len(calls) != 20 || calls[0].LeftOut != 0 {
		t.Fatalf("20 apps: %d calls, %d left out", len(calls), calls[0].LeftOut)
	}
	var log strings.Builder
	a.Log = slog.New(slog.NewTextHandler(&log, nil))
	for i := 21; i <= 23; i++ {
		add(i)
	}
	if calls := push("22222222-bbbb"); len(calls) != 20 || calls[0].LeftOut != 3 || !strings.Contains(log.String(), "left_out=3") {
		t.Fatalf("23 apps: %d calls, %d left out, log %q", len(calls), calls[0].LeftOut, log.String())
	}
}

// Plan 0066 D3: a verified push teaches the repository's id to the apps of that repository.
func TestAPushTeachesTheRepositorysID(t *testing.T) {
	a, _, st := newApp(t)
	connect(t, a)
	exec := func(q string) {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	for i, repo := range []string{"acme/app", "acme/other"} {
		exec(fmt.Sprintf(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (%d, 1, 'a%d', 'serverdock.invalid/pending:none', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, i+1, i))
		exec(fmt.Sprintf(`INSERT INTO git_sources(service_id, kind, repo_url, branch, github_installation, github_repo, auto_deploy, repo_warning, created_at, updated_at) VALUES (%d, 'github', 'https://github.com/%s', 'main', 9001, '%s', 0, 'other', 'x', 'x')`, i+1, repo, repo))
	}
	body := []byte(`{"ref":"refs/tags/v1","after":"` + strings.Repeat("e", 40) + `","repository":{"id":555,"full_name":"Acme/App"},"installation":{"id":9001}}`)
	h := http.Header{}
	h.Set("X-Hub-Signature-256", ghSign([]byte("WEBHOOKSECRET-SENTINEL"), body))
	h.Set("X-GitHub-Delivery", "11111111-aaaa")
	h.Set("X-GitHub-Event", "push")
	if _, err := a.Push(context.Background(), h, body); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := st.R.QueryRow(`SELECT group_concat(COALESCE(repo_id, '-') || ' ' || COALESCE(repo_warning, '-'), ', ') FROM (SELECT * FROM git_sources ORDER BY service_id)`).Scan(&got); err != nil || got != "555 -, - other" {
		t.Fatalf("%q %v", got, err)
	}
}

// Plan 0066 D3: the token's repository id comes from the token answer, else one GET; what
// cannot be read is unknown, not an error.
func TestTokenRepo(t *testing.T) {
	for name, c := range map[string]struct {
		tokenNames bool
		repoID     int
		id         int64
		full       string
		asked      bool
	}{
		"in the token answer": {tokenNames: true, id: 555, full: "Acme/App"},
		"asked once":          {repoID: 77, id: 77, full: "Acme/App", asked: true},
		"not readable":        {asked: true},
	} {
		a, gh, _ := newApp(t)
		connect(t, a)
		gh.mu.Lock()
		gh.tokenNames, gh.repoID, gh.calls = c.tokenNames, c.repoID, nil
		gh.mu.Unlock()
		token, id, full, err := a.TokenRepo(context.Background(), 9001, "acme/app")
		if err != nil || token != "ghs_INSTALLTOKEN_SENTINEL" || id != c.id || full != c.full {
			t.Errorf("%s: %d %q %v", name, id, full, err)
		}
		gh.mu.Lock()
		asked := slices.Contains(gh.calls, "GET /repos/acme/app")
		gh.mu.Unlock()
		if asked != c.asked {
			t.Errorf("%s: asked %v", name, asked)
		}
	}
}

// GitHub failing or limiting is not a refused token.
func TestGitHubFailingIsNotARefusal(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		header map[string]string
		want   error
	}{
		"its error":       {502, nil, gitrefs.ErrNoAnswer},
		"too many":        {429, nil, gitrefs.ErrBusy},
		"the rate limit":  {403, map[string]string{"X-RateLimit-Remaining": "0"}, gitrefs.ErrBusy},
		"wait":            {403, map[string]string{"Retry-After": "60"}, gitrefs.ErrBusy},
		"a real refusal":  {403, nil, nil},
		"no installation": {404, nil, nil},
	} {
		a, gh, _ := newApp(t)
		connect(t, a)
		gh.mu.Lock()
		gh.fail, gh.failHeader = c.status, c.header
		gh.mu.Unlock()
		_, _, _, err := a.TokenRepo(context.Background(), 9001, "acme/app")
		switch {
		case err == nil:
			t.Errorf("%s: no error", name)
		case c.want == nil && gitrefs.HostDown(err):
			t.Errorf("%s: %v", name, err)
		case c.want != nil && !errors.Is(err, c.want):
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

// github.manifest needs the panel on a domain name: an IP address or no host is refused.
func TestManifestRefusedWithoutADomain(t *testing.T) {
	a, _, st := newApp(t)
	al, err := audit.New(st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, slog.New(slog.DiscardHandler))
	RegisterActions(reg, a)
	for _, host := range []string{"", "203.0.113.5", "[2001:db8::1]", "localhost"} {
		actor := actions.UserSessionActor("1", "s", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour)).WithHost(host)
		if _, err := reg.Invoke(context.Background(), actor, "github.manifest", json.RawMessage(`{}`), actions.Options{}); err == nil {
			t.Errorf("host %q: accepted", host)
		}
	}
	actor := actions.UserSessionActor("1", "s", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour)).WithHost("panel.example.com")
	res, err := reg.Invoke(context.Background(), actor, "github.manifest", json.RawMessage(`{}`), actions.Options{})
	if err != nil || !strings.Contains(res.Out.(ManifestOut).Manifest, "https://panel.example.com/api/v1/hooks/github") {
		t.Fatalf("%v %v", res.Out, err)
	}
}

// Plan 0066 E1: a verified push of the branch proves that pushes reach its apps, also one
// that asks for no build, which is then handled. The body is remembered as well as the
// delivery id, which the signature does not cover.
func TestAPushProvesItsBranchAndIsRememberedByItsBody(t *testing.T) {
	a, _, st := newApp(t)
	connect(t, a)
	exec := func(q string) {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	for i, branch := range []string{"main", "next"} {
		exec(fmt.Sprintf(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (%d, 1, 'a%d', 'serverdock.invalid/pending:none', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, i+1, i))
		exec(fmt.Sprintf(`INSERT INTO git_sources(service_id, kind, repo_url, branch, github_installation, github_repo, auto_deploy, created_at, updated_at) VALUES (%d, 'github', 'https://github.com/acme/app', '%s', 9001, 'acme/app', 1, 'x', 'x')`, i+1, branch))
	}
	send := func(delivery, message string) ([]webhook.Call, error) {
		body := []byte(`{"ref":"refs/heads/main","after":"` + strings.Repeat("e", 40) + `","head_commit":{"message":"` + message + `"},"repository":{"full_name":"acme/app"},"installation":{"id":9001}}`)
		h := http.Header{}
		h.Set("X-Hub-Signature-256", ghSign([]byte("WEBHOOKSECRET-SENTINEL"), body))
		h.Set("X-GitHub-Delivery", delivery)
		h.Set("X-GitHub-Event", "push")
		return a.Push(context.Background(), h, body)
	}
	state := func() (got string) {
		if err := st.R.QueryRow(`SELECT group_concat((push_proven_at IS NOT NULL) || ' ' || COALESCE(seen_sha, '-'), ', ') FROM (SELECT * FROM git_sources ORDER BY service_id)`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if calls, err := send("11111111-aaaa", "docs [skip ci]"); err != nil || len(calls) != 0 {
		t.Fatalf("%v %v", calls, err)
	}
	if got := state(); got != "1 "+strings.Repeat("e", 40)+", 0 -" {
		t.Fatalf("skipped: %s", got)
	}
	if calls, err := send("22222222-bbbb", "fix"); err != nil || len(calls) != 1 {
		t.Fatalf("%v %v", calls, err)
	}
	if _, err := send("33333333-cccc", "fix"); !errors.Is(err, webhook.ErrUnauthorized) {
		t.Fatalf("the same body under another id: %v", err)
	}
}
