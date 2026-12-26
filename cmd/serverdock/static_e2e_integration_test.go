//go:build integration

package main

// The end to end run of a static site built from a folder of a repository (plan 0043, C):
// the real binary with the test hooks, the real Docker and the real BuildKit. A repository
// without a Dockerfile is built, published and read through the proxy; then a new version,
// then a rollback.
//
//	go test -tags integration -run StaticSiteFromARepository ./cmd/serverdock
//
// No internet: the Git server is this process (git http-backend) on the gateway of Docker's
// default bridge. The repository URL saved is an https one on github.com;
// SERVERDOCK_TESTHOOK_GIT_URL makes the builder fetch from here instead. It needs git and the
// BuildKit image.

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

// e2eRepo is a repository served by git http-backend; publish commits the files of site/ to
// its main branch.
type e2eRepo struct {
	t    *testing.T
	root string
	url  string
}

func (r *e2eRepo) git(args ...string) {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", filepath.Join(r.root, "work"), "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func (r *e2eRepo) publish(files map[string]string) {
	r.t.Helper()
	for name, body := range files {
		p := filepath.Join(r.root, "work", name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			r.t.Fatal(err)
		}
	}
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "version")
	r.git("push", "-q", filepath.Join(r.root, "repo.git"), "main")
}

func newE2ERepo(t *testing.T) *e2eRepo {
	t.Helper()
	gw, err := exec.Command("docker", "network", "inspect", "bridge", "-f", "{{(index .IPAM.Config 0).Gateway}}").Output()
	if err != nil {
		t.Skipf("no default bridge network: %v", err)
	}
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skipf("no git: %v", err)
	}
	r := &e2eRepo{t: t, root: t.TempDir()}
	for _, args := range [][]string{{"init", "-q", "--bare", "-b", "main", filepath.Join(r.root, "repo.git")}, {"init", "-q", "-b", "main", filepath.Join(r.root, "work")}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	l, err := net.Listen("tcp", net.JoinHostPort(strings.TrimSpace(string(gw)), "0"))
	if err != nil {
		t.Skipf("cannot listen on the bridge's gateway (Docker is not on this host?): %v", err)
	}
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + r.root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.directory", "GIT_CONFIG_VALUE_0=*"},
	}}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	r.url = "http://" + l.Addr().String() + "/repo.git"
	return r
}

// removeNewBuiltImages removes, when the test is over, the images that ServerDock built and
// that were not there when it was called. Their names carry no install id and every install
// counts from 1, so another install's on this daemon must stay. Call it before the rig that
// builds: it then runs after that rig's containers are gone, and no image stays without a name.
func removeNewBuiltImages(t *testing.T) {
	t.Helper()
	list := func() []string {
		out, err := exec.Command("docker", "images", "--filter", "reference=serverdock.invalid/*", "--format", "{{.Repository}}:{{.Tag}}").Output()
		if err != nil {
			t.Errorf("the built images could not be listed: %v", err)
		}
		return strings.Fields(string(out))
	}
	before := list()
	t.Cleanup(func() {
		for _, ref := range list() {
			if !slices.Contains(before, ref) {
				_ = exec.Command("docker", "image", "rm", "-f", ref).Run()
			}
		}
	})
}

func TestStaticSiteFromARepository(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("no docker CLI")
	}
	removeNewBuiltImages(t)
	repo := newE2ERepo(t)
	repo.publish(map[string]string{"dist/index.html": "home v1", "dist/docs/a.txt": "file v1", "outside.txt": "not published"})

	k := &killRig{t: t, svc: 1}
	base := testbin.ShortDir(t)
	k.data, k.sock = filepath.Join(base, "data"), filepath.Join(base, "cp.sock")
	srv, relSrv := testbin.ReserveAddrs(t, 2)
	site, relSite := testbin.ReserveAddrs(t, 1)
	k.listen, k.https = srv[0], srv[1]
	_, p, _ := net.SplitHostPort(site[0])
	k.port, _ = strconv.Atoi(p)
	k.releaseServer, k.releaseApp = relSrv, relSite
	n := int(killSubnet.Add(1))
	k.args = []string{"server", "--data", k.data, "--control-socket", k.sock, "--listen", k.listen, "--https-listen", k.https,
		"--docker-socket", "/var/run/docker.sock", "--app-subnet", "10.231." + strconv.Itoa(n) + ".0/24", "--project-pool", "10.232." + strconv.Itoa(n) + ".0/24"}
	token := seedAdminToken(t, k)
	t.Cleanup(func() {
		k.cleanup()
		label := "label=" + build.LabelBuilder + "=" + k.instance
		for _, id := range strings.Fields(k.docker("ps", "-aq", "--filter", label)) {
			_ = exec.Command("docker", "rm", "-f", "-v", id).Run()
		}
		for _, id := range strings.Fields(k.docker("network", "ls", "-q", "--filter", label)) {
			_ = exec.Command("docker", "network", "rm", id).Run()
		}
		for _, id := range strings.Fields(k.docker("volume", "ls", "-q", "--filter", label)) {
			_ = exec.Command("docker", "volume", "rm", "-f", id).Run()
		}
	})
	proc := k.server("SERVERDOCK_TESTHOOK_GIT_URL=" + repo.url)

	// The panel's certificate is the one this new server made for itself.
	panel := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	act := func(name string, in any) map[string]any {
		t.Helper()
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		var resp *http.Response
		var last error
		for deadline := time.Now().Add(30 * time.Second); resp == nil; time.Sleep(100 * time.Millisecond) {
			req, err := http.NewRequest("POST", "https://"+k.https+"/api/v1/actions/"+name, bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			if resp, last = panel.Do(req); resp == nil && time.Now().After(deadline) {
				t.Fatalf("%s: %v", name, last)
			}
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %d %s", name, resp.StatusCode, body)
		}
		var out map[string]any
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("%s: %v: %s", name, err, body)
		}
		return out
	}
	// finished waits for the deploy with this number, and shows the logs when it cannot.
	finished := func(number int) {
		t.Helper()
		defer func() {
			if t.Failed() {
				var row string
				k.scan(`SELECT status || ' stage=' || COALESCE(stage, '') || ' ' || COALESCE(reason, '') || char(10) || COALESCE((SELECT CAST(log AS TEXT) FROM build_logs ORDER BY build_id DESC LIMIT 1), '') FROM builds ORDER BY id DESC LIMIT 1`, nil, &row)
				t.Logf("the last build: %s\ndocker: %s", row, k.docker("ps", "-a", "--filter", "label="+build.LabelBuilder+"="+k.instance, "--format", "{{.Names}} {{.Status}}"))
			}
		}()
		k.waitFor("deploy "+strconv.Itoa(number)+" to succeed", 4*time.Minute, func() bool {
			var status, reason, log string
			if k.scan(`SELECT status, COALESCE(reason, ''), COALESCE((SELECT CAST(log AS TEXT) FROM build_logs ORDER BY build_id DESC LIMIT 1), '') FROM builds ORDER BY id DESC LIMIT 1`, nil, &status, &reason, &log) && status == "failed" {
				t.Fatalf("the build failed: %s\n%s\n%s", reason, log, proc.Logs())
			}
			if k.deployStatus(number) == "failed" {
				code, why := k.deployReason(number)
				t.Fatalf("deploy %d failed: %s: %s", number, code, why)
			}
			return k.deployStatus(number) == "succeeded"
		})
	}
	get := func(path string) (int, string) {
		t.Helper()
		cl := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
		resp, err := cl.Get("http://127.0.0.1:" + strconv.Itoa(k.port) + path)
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	serves := func(path string, code int, body string) {
		t.Helper()
		if c, b := get(path); c != code || body != "" && b != body {
			t.Errorf("GET %s: %d %q, want %d %q", path, c, b, code, body)
		}
	}

	act("services.create", map[string]any{"project": "e2e", "name": "site", "public_port": k.port, "deploy": true,
		"git":    map[string]any{"repo_url": "https://github.com/acme/site.git", "branch": "main"},
		"static": map[string]any{"dir": "dist", "spa": true}})
	finished(1)
	serves("/", 200, "home v1")
	serves("/docs/a.txt", 200, "file v1")
	serves("/missing.js", 404, "")
	serves("/some/route", 200, "home v1") // spa
	serves("/outside.txt", 404, "")

	repo.publish(map[string]string{"dist/index.html": "home v2", "dist/docs/a.txt": "file v2"})
	act("builds.start", map[string]any{"service": "e2e/site"})
	finished(2)
	serves("/", 200, "home v2")
	serves("/docs/a.txt", 200, "file v2")

	act("services.rollback", map[string]any{"service": "e2e/site", "to": 1})
	finished(3)
	serves("/", 200, "home v1")
	serves("/docs/a.txt", 200, "file v1")

	state := act("services.get", map[string]any{"service": "e2e/site"})
	if raw, _ := json.Marshal(state); !bytes.Contains(raw, []byte(`"published"`)) {
		t.Errorf("state: %s", raw)
	}
	if out := k.docker("ps", "-aq", "--filter", "label=serverdock.instance="+k.instance); out != "" {
		t.Errorf("containers are left: %s", out)
	}
}

// seedAdminToken makes an administrator and an admin token before the server's first start.
func seedAdminToken(t *testing.T, k *killRig) string {
	t.Helper()
	ctx := context.Background()
	if err := os.MkdirAll(k.data, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, k.data)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.W.ExecContext(ctx, `INSERT INTO users(id, username, scope, created_at, password_hash, password_changed_at, totp_confirmed_at) VALUES (1, 'admin', 'admin', 1, 'x', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if err := s.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'install_id'`).Scan(&k.instance); err != nil {
		t.Fatal(err)
	}
	token, _, err := auth.NewStore(s, nil, nil, auth.Options{}).CreateToken(ctx, 1, "e2e", "admin", 1, false)
	if err != nil {
		t.Fatal(err)
	}
	return token
}
