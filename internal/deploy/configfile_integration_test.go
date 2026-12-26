//go:build integration

package deploy

// A deploy from serverdock.toml, end to end (plan 0044, track A): a private Git source, the
// pinned BuildKit with a build secret in a RUN step, the real agent and real containers.
// Run by the integration-packages job of ci.yml:
//
//	SD_TEST_APP_IMAGE=127.0.0.1:5000/sd-testapp:1 go test -tags integration -run TestRealDeployFromAConfigFile ./internal/deploy
//
// No internet: the Git server is this process, and the image is FROM scratch with the test
// app image's file system as a tar in the repository.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/siteops"
)

const e2eGitToken = "sd-e2e-gittoken-Kp4vN8xT2mQ6"

// e2eGitHost is the Git server's name inside the build container. A build takes https
// addresses only, and none on a private address.
const e2eGitHost = "git.e2e.test"

// e2eBuilder is the real builder, pointed at this process's Git server. The running build
// container is told the server's name and to trust its certificate. The address check reads
// Host alone, which names a public address here: the server's own is a private one, which
// that check refuses (the existing BuildKit tests of a local repository leave it out too).
type e2eBuilder struct {
	*build.Builder
	t         *testing.T
	container string
	repo      *e2eRepo
}

func (b e2eBuilder) Run(ctx context.Context, req build.Request, log *build.LogBuffer, onStage func(string)) (build.Result, error) {
	req.Repo = build.Repo{URL: b.repo.url, Host: "1.1.1.1"}
	req.Username, req.Token = "x-access-token", e2eGitToken
	log.AddSecrets(req.Secrets())
	return b.Builder.Run(ctx, req, log, func(stage string) {
		if stage == build.StagePrecheck { // the container runs from here on
			cmd := exec.Command("docker", "exec", "-i", "-u", "0", b.container, "sh", "-c",
				`cat >>/etc/ssl/certs/ca-certificates.crt && { grep -q `+e2eGitHost+` /etc/hosts || echo "`+b.repo.addr+` `+e2eGitHost+`" >>/etc/hosts; }`)
			cmd.Stdin = bytes.NewReader(b.repo.cert)
			if out, err := cmd.CombinedOutput(); err != nil {
				b.t.Errorf("the build container could not be prepared: %v: %s", err, out)
			}
		}
		onStage(stage)
	})
}

// e2eSites adds the real site ops (the server's own agent has them) to the agent's client.
type e2eSites struct {
	*agentops.Client
	ops map[string]agent.Handler
}

func (s e2eSites) call(ctx context.Context, op string, in any) (any, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	return s.ops[op](ctx, raw, nil)
}

func (s e2eSites) SitePut(ctx context.Context, a agentops.SitePutArgs) (agentops.SitePutResult, error) {
	res, err := s.call(ctx, agent.OpSitePut, a)
	if err != nil {
		return agentops.SitePutResult{}, err
	}
	return res.(agentops.SitePutResult), nil
}

func (s e2eSites) SiteRemove(ctx context.Context, service, deploy int64) error {
	_, err := s.call(ctx, agent.OpSiteRemove, agentops.SiteRemoveArgs{Service: service, Deploy: deploy})
	return err
}

func (s e2eSites) SiteList(ctx context.Context) (agentops.SiteListResult, error) {
	res, err := s.call(ctx, agent.OpSiteList, agentops.Empty{})
	if err != nil {
		return agentops.SiteListResult{}, err
	}
	return res.(agentops.SiteListResult), nil
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// e2eRepo is a work tree and its bare copy, served over smart HTTP.
type e2eRepo struct {
	t          *testing.T
	work, bare string
	url        string
	addr       string // where the server listens, which e2eGitHost names
	cert       []byte // its certificate, PEM
}

func (r *e2eRepo) git(args ...string) {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.work, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func (r *e2eRepo) commit(files map[string]string) {
	r.t.Helper()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(r.work, name), []byte(body), 0o644); err != nil {
			r.t.Fatal(err)
		}
	}
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "c")
	r.git("push", "-q", r.bare, "main")
}

func newE2ERepo(t *testing.T) *e2eRepo {
	t.Helper()
	root := t.TempDir()
	r := &e2eRepo{t: t, work: filepath.Join(root, "work"), bare: filepath.Join(root, "t", "repo.git")}
	if out, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", r.bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	if out, err := exec.Command("git", "init", "-q", "-b", "main", r.work).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.directory", "GIT_CONFIG_VALUE_0=*"},
	}
	// The default bridge's gateway: an address of this host that a container can reach.
	gw := strings.TrimSpace((itDocker(t, "network", "inspect", "bridge", "-f", "{{(index .IPAM.Config 0).Gateway}}")))
	l, err := net.Listen("tcp", net.JoinHostPort(gw, "0"))
	if err != nil {
		e2eSkip(t, "cannot listen on the bridge gateway: %v", err)
	}
	cert, pemCert := e2eCert(t)
	srv := &http.Server{TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if u, p, ok := q.BasicAuth(); !ok || u != "x-access-token" || p != e2eGitToken {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, q)
	})}
	go func() { _ = srv.ServeTLS(l, "", "") }()
	t.Cleanup(func() { _ = srv.Close() })
	_, port, err := net.SplitHostPort(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	r.addr, r.cert, r.url = gw, pemCert, "https://"+net.JoinHostPort(e2eGitHost, port)+"/t/repo.git"
	return r
}

// e2eCert is a self-signed certificate for e2eGitHost.
func e2eCert(t *testing.T) (tls.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: e2eGitHost}, DNSNames: []string{e2eGitHost},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// e2eSkip skips on a developer's machine and fails in CI, where this has to run.
func e2eSkip(t *testing.T, format string, args ...any) {
	t.Helper()
	if os.Getenv("CI") != "" {
		t.Fatalf(format, args...)
	}
	t.Skipf(format, args...)
}

func e2eFile(port int, memory, greeting string) string {
	return fmt.Sprintf(`version = 1
[app]
port = %[1]d
command = ["httpd", "-f", "-p", "%[1]d", "-h", "/www"]
memory = "%[2]s"
drain = "10s"
[env]
GREETING = "%[3]s"
[build]
secrets = ["BUILD_TOKEN"]
[deploy]
before = { command = ["sh", "-c", "test \"$GREETING\" = %[3]s && test -f /www/secret.sha"] }
`, port, memory, greeting)
}

// The RUN step prints the secret too: the build log has to remove it.
const e2eDockerfile = `FROM scratch
ADD rootfs.tar /
COPY version /www/version
RUN --mount=type=secret,id=BUILD_TOKEN if [ -f /run/secrets/BUILD_TOKEN ]; then cat /run/secrets/BUILD_TOKEN; echo; sha256sum < /run/secrets/BUILD_TOKEN | cut -c1-64 > /www/secret.sha; else echo none > /www/secret.sha; fi
CMD ["httpd", "-f", "-p", "8080", "-h", "/www"]
`

func TestRealDeployFromAConfigFile(t *testing.T) {
	data := t.TempDir() // the published sites are here
	proxy.SetSiteRoot(filepath.Join(data, "sites"))
	t.Cleanup(func() { proxy.SetSiteRoot("") })
	g, ref := newSwitchRigWith(t, func(d *agentops.Deps) { d.Data = data })
	box, err := secretbox.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	siteDocker := dockerapi.New(cmp.Or(os.Getenv("DOCKER_SOCK"), dockerapi.DefaultSocket))
	t.Cleanup(siteDocker.Close)
	sites := siteops.New(siteops.Deps{Docker: siteDocker, Instance: g.inst, Data: data})
	x := newITRunner(t, g, func(c *RunnerConfig) {
		c.Ops = e2eSites{c.Ops.(*agentops.Client), sites.Handlers()}
		secrets := &Secrets{DB: c.DB, Box: box}
		c.Box, c.Log = box, logger
		c.Host = &fakeFacts{facts: dockerapi.HostFacts{Version: "29.9.3", MemTotal: 2 << 30, NCPU: 4}} // the limits are checked against it
		c.Secrets, c.ServiceSecrets, c.Registries = secrets.For, secrets.ForService, &RegistryResolver{DB: c.DB, Box: box, AllowLoopback: true}
	})

	docker := dockerapi.New(dockerapi.DefaultSocket)
	if s := os.Getenv("DOCKER_SOCK"); s != "" {
		docker = dockerapi.New(s)
	}
	t.Cleanup(docker.Close)
	set := build.Defaults()
	set.CacheMB, set.MemoryMB = 1024, 512
	builder := build.New(build.Config{Docker: docker, Unpack: build.UnpackLayer, Instance: g.inst,
		Settings: func(context.Context) (build.Settings, error) { return set, nil },
		Policy:   func(context.Context) (netpolicy.Policy, bool, error) { return netpolicy.Policy{}, true, nil }})
	// The builder's container, network and cache volume, whose names end in the install's id.
	t.Cleanup(func() {
		short := g.inst[:12]
		_ = exec.Command("docker", "rm", "-f", "-v", "serverdock-buildkit-"+short).Run()
		_ = exec.Command("docker", "network", "rm", "serverdock-build-"+short).Run()
		_ = exec.Command("docker", "volume", "rm", "-f", build.CacheVolumeName(g.inst)).Run()
	})

	repo := newE2ERepo(t)
	// The test app image's file system, so that the image needs nothing from a registry.
	cid := strings.TrimSpace((itDocker(t, "create", ref)))
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", cid).Run() })
	itDocker(t, "export", "-o", filepath.Join(repo.work, "rootfs.tar"), cid)
	repo.commit(map[string]string{"Dockerfile": e2eDockerfile, "version": "v1", "serverdock.toml": e2eFile(3000, "64MB", "one")})

	// Services, builds and the queued jobs of this install.
	sched, err := jobs.NewScheduler(jobs.Config{Store: x.js, Run: func(context.Context, jobs.Job) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	e := &BuildEngine{DB: x.st, Box: box, Jobs: sched, Builder: e2eBuilder{builder, t, "serverdock-buildkit-" + g.inst[:12], repo}, Refresh: &fakeRefresh{}, Log: logger}
	RegisterServiceActions(x.reg, ServiceDeps{DB: x.st, Jobs: sched, Builds: e, Box: box, Routes: x.rt, Log: logger})
	e.Inv = x.r.cfg.Inv
	mustExec(t, x.st, `UPDATE sqlite_sequence SET seq = ? WHERE name = 'services'`, 900000+int(g.inst[0]))
	rig := &svcRig{t: t, st: x.st, reg: x.reg}
	call := func(action string, in m) {
		t.Helper()
		if _, err := callAs[any](rig, adminActor(), action, in); err != nil {
			t.Fatal(action, err)
		}
	}
	call("services.create", m{"project": "p", "name": "app", "container_port": 8080, "git": m{"repo_url": "https://github.com/acme/app.git", "branch": "main"}})
	var svc int64
	if err := x.st.R.QueryRow(`SELECT id FROM services WHERE name = 'app'`).Scan(&svc); err != nil {
		t.Fatal(err)
	}
	mustExec(t, x.st, `UPDATE services SET memory_mb = 256, drain_s = 10, stop_grace_s = 1 WHERE id = ?`, svc)
	rb := make([]byte, 24)
	_, _ = rand.Read(rb)
	secret := "e2e-build-secret-" + hex.EncodeToString(rb)
	c := &cfgRig{rrig: &rrig{t: t, st: x.st}, box: box}
	c.svc = svc
	c.pointAt(c.envVersion(1, envDocVar{Name: "BUILD_TOKEN", Value: secret, Secret: true}))
	t.Cleanup(func() {
		for n := 1; n <= 8; n++ {
			_ = exec.Command("docker", "rmi", "-f", build.ImageTag(svc, n)).Run()
		}
	})

	// work runs every queued job, as the scheduler would: a build, then the deploy it queued.
	work := func() {
		t.Helper()
		for {
			j, ok, err := x.js.Pick(context.Background(), "it-boot")
			if err != nil {
				t.Fatal(err)
			}
			if !ok {
				return
			}
			if j.Kind == jobs.KindDeploy {
				_, err = x.r.runDeploy(g.ctx, actions.Call{}, j.ID)
			} else {
				err = e.Run(g.ctx, j)
			}
			state, text := jobs.StateSucceeded, ""
			if err != nil {
				state, text = jobs.StateFailed, err.Error()
			}
			if ferr := x.js.Finish(context.Background(), j.ID, state, text); ferr != nil {
				t.Fatal(ferr)
			}
			if err != nil {
				var b, d string
				_ = x.st.R.QueryRow(`SELECT ifnull(group_concat(log), '') FROM build_logs`).Scan(&b)
				_ = x.st.R.QueryRow(`SELECT ifnull(reason_code, '') || ' ' || ifnull(reason, '') FROM deploys ORDER BY id DESC LIMIT 1`).Scan(&d)
				t.Fatalf("%s: %v\ndeploy: %s\n%s", j.Kind, err, d, b)
			}
		}
	}

	type want struct {
		number             int
		port               int
		memoryMB           int64
		greeting           string // "" : the variable is not set
		version, secretSHA string
		command            []string
		before             bool
	}
	sum := sha256.Sum256([]byte(secret))
	sha := hex.EncodeToString(sum[:])
	get := func(url string) string {
		t.Helper()
		res, err := (&http.Client{Timeout: 3 * time.Second}).Get(url)
		if err != nil {
			e2eSkip(t, "the host cannot reach the app: %v", err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return strings.TrimSpace(string(body))
	}
	check := func(what string, w want) {
		t.Helper()
		var id int64
		var status string
		var ran bool
		if err := x.st.R.QueryRow(`SELECT id, status, release_ran FROM deploys WHERE service_id = ? AND number = ?`, svc, w.number).Scan(&id, &status, &ran); err != nil {
			t.Fatal(what, err)
		}
		if status != StatusSucceeded || ran != w.before {
			t.Fatalf("%s: %s, command before the deploy ran: %v", what, status, ran)
		}
		ids := strings.Fields((itDocker(t, "ps", "-q", "--filter", "label=serverdock.instance="+g.inst, "--filter", fmt.Sprintf("label=serverdock.deploy=%d", id))))
		if len(ids) != 1 {
			t.Fatalf("%s: containers %v", what, ids)
		}
		var info []struct {
			Path       string
			Args       []string
			HostConfig struct{ Memory int64 }
			Config     struct {
				Env    []string
				Cmd    []string
				Labels map[string]string
			}
			NetworkSettings struct {
				Networks map[string]struct{ IPAddress string }
			}
		}
		raw := []byte(itDocker(t, "inspect", ids[0]))
		if err := json.Unmarshal(raw, &info); err != nil {
			t.Fatal(err)
		}
		c := info[0]
		if got := append([]string{c.Path}, c.Args...); !slices.Equal(got, w.command) {
			t.Errorf("%s: command %v", what, got)
		}
		if c.HostConfig.Memory != w.memoryMB<<20 {
			t.Errorf("%s: memory limit %d", what, c.HostConfig.Memory)
		}
		base := fmt.Sprintf("http://%s:%d", c.NetworkSettings.Networks[g.netName].IPAddress, w.port)
		if got := get(base + "/version"); got != w.version {
			t.Errorf("%s: version %q", what, got)
		}
		if got := get(base + "/secret.sha"); got != w.secretSHA {
			t.Errorf("%s: what the RUN step saw of the secret: %q", what, got)
		}
		if got := get(base + "/cgi-bin/env?name=GREETING"); got != w.greeting {
			t.Errorf("%s: GREETING %q", what, got)
		}
		// The secret is a variable of the app, so the container has it as one, and nowhere else.
		c.Config.Env = slices.DeleteFunc(c.Config.Env, func(v string) bool { return v == "BUILD_TOKEN="+secret })
		rest, _ := json.Marshal(c)
		if strings.Contains(string(rest), secret) || strings.Contains((itDocker(t, "logs", ids[0])), secret) {
			t.Errorf("%s: the secret is in the container's settings or output", what)
		}
	}

	// The file decides the port, the command, a memory limit under the panel's and a variable.
	call("builds.start", m{"service": "p/app"})
	work()
	v1 := want{number: 1, port: 3000, memoryMB: 64, greeting: "one", version: "v1", secretSHA: sha,
		command: []string{"httpd", "-f", "-p", "3000", "-h", "/www"}, before: true}
	check("the first build", v1)

	repo.commit(map[string]string{"version": "v2", "serverdock.toml": e2eFile(3001, "96MB", "two")})
	call("builds.start", m{"service": "p/app"})
	work()
	check("a changed file", want{number: 2, port: 3001, memoryMB: 96, greeting: "two", version: "v2", secretSHA: sha,
		command: []string{"httpd", "-f", "-p", "3001", "-h", "/www"}, before: true})

	call("services.rollback", m{"service": "p/app", "to": 1})
	work()
	back := v1
	back.number, back.before = 3, false
	check("a rollback", back)

	call("services.set_config_file", m{"service": "p/app", "enabled": false, "path": ""})
	// A new version, so that BuildKit runs the RUN step again: a secret is no part of its cache key.
	repo.commit(map[string]string{"version": "v3"})
	call("builds.start", m{"service": "p/app"})
	work()
	check("switched off", want{number: 4, port: 8080, memoryMB: 256, version: "v3", secretSHA: "none",
		command: []string{"httpd", "-f", "-p", "8080", "-h", "/www"}})

	// A static site built from a folder of the repository: its file names another folder than
	// the panel, and that one is published.
	call("services.create", m{"project": "p", "name": "site", "git": m{"repo_url": "https://github.com/acme/app.git", "branch": "main"}, "static": m{"dir": "dist"}})
	var site int64
	if err := x.st.R.QueryRow(`SELECT id FROM services WHERE name = 'site'`).Scan(&site); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rmi", "-f", build.ImageTag(site, 1)).Run() })
	for _, dir := range []string{"dist", "public"} {
		if err := os.MkdirAll(filepath.Join(repo.work, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	repo.commit(map[string]string{"dist/index.html": "the panel's folder", "public/index.html": "the file's folder", "site.toml": "version = 1\n[static]\ndir = \"public\"\n"})
	call("services.set_config_file", m{"service": "p/site", "enabled": true, "path": "site.toml"})
	// A site is served through the routes, which the server has synced by now.
	if err := x.rt.Sync(g.ctx, x.cl); err != nil {
		t.Fatal(err)
	}
	call("builds.start", m{"service": "p/site"})
	work()
	var deploy int64
	var status, recorded string
	if err := x.st.R.QueryRow(`SELECT d.id, d.status, b.source_dir FROM deploys d JOIN builds b ON b.service_id = d.service_id WHERE d.service_id = ?`, site).Scan(&deploy, &status, &recorded); err != nil {
		t.Fatal(err)
	}
	if got := snapOf(t, x.st.R, "site", 1).Static; status != StatusSucceeded || recorded != "public" || got == nil || got.Dir != "public" {
		t.Fatalf("static site: %s, built from %q, publishes %+v", status, recorded, got)
	}
	page, err := os.ReadFile(filepath.Join(data, "sites", "s"+strconv.FormatInt(site, 10), "d"+strconv.FormatInt(deploy, 10), "index.html"))
	if err != nil || string(page) != "the file's folder" {
		t.Fatalf("static site: published %q: %v", page, err)
	}

	// Neither the images, the build logs, the database nor the server's log hold the secret
	// or the Git token. The variables are sealed in the database.
	leak := func(where, text string) {
		t.Helper()
		for _, s := range []string{secret, e2eGitToken} {
			if strings.Contains(text, s) {
				t.Errorf("a secret is in %s", where)
			}
		}
	}
	for n := 1; n <= 3; n++ { // build numbers
		tag := build.ImageTag(svc, n)
		leak(tag+"'s history", (itDocker(t, "history", "--no-trunc", tag)))
		leak(tag+"'s inspect", (itDocker(t, "image", "inspect", tag)))
		// The files as they are: a saved image's layers may be compressed.
		fs := itDocker(t, "create", tag)
		leak(tag+"'s files", itDocker(t, "export", fs))
		itDocker(t, "rm", fs)
	}
	var buildLogs string
	if err := x.st.R.QueryRow(`SELECT group_concat(log, '') FROM build_logs`).Scan(&buildLogs); err != nil || !strings.Contains(buildLogs, "secret.sha") {
		t.Fatal("no build log of the RUN step", err)
	}
	leak("a build log", buildLogs)
	leak("the server's log", logs.String())
	tables, err := x.st.R.Query(`SELECT m.name, c.name FROM sqlite_schema m JOIN pragma_table_info(m.name) c WHERE m.type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	var columns [][2]string
	for tables.Next() {
		var col [2]string
		if err := tables.Scan(&col[0], &col[1]); err != nil {
			t.Fatal(err)
		}
		columns = append(columns, col)
	}
	tables.Close()
	for _, col := range columns {
		var text string
		if err := x.st.R.QueryRow(fmt.Sprintf(`SELECT ifnull(group_concat(CAST(%q AS TEXT), ' '), '') FROM %q`, col[1], col[0])).Scan(&text); err != nil {
			t.Fatal(col, err)
		}
		leak("the column "+col[0]+"."+col[1], text)
	}
}
