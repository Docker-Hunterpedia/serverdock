//go:build integration

package main

import (
	"cmp"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
	"github.com/Docker-Hunterpedia/serverdock/internal/testpebble"
)

// The rig of the M10b remote integration tests (plan 0036 D4): a real hub (`serverdock server`) and real agents
// (`serverdock agent`), both the binary internal/testbin builds with -tags testhooks, real Docker, real Caddy
// on the agent and a real ACME CA (Pebble). One fresh rig per test, never t.Parallel(): each agent picks its
// subnets from netpolicy.DefaultPool (10.250.0.0/16), so two agents starting at once could collide.
//
// Secrets (the enrollment token, the admin password, the TOTP seed, the session cookie, the CSRF token) are
// kept in memory, or in a 0600 file until it is deleted. No log line, failure message or command line holds
// one: a failure shows status codes and key names, a log dump is redacted, and a scan at the end checks
// every log, the saved proxy state and the deploy logs for each secret.

var remoteSubnet atomic.Int32

// m10bRequired is true when a missing prerequisite must fail the test, never skip it (the CI jobs set it).
func m10bRequired() bool { return os.Getenv("SD_M10B_REQUIRED") == "1" }

func m10bSkipOrFail(t testing.TB, msg string) {
	t.Helper()
	if m10bRequired() {
		t.Fatalf("required by SD_M10B_REQUIRED=1, but: %s", msg)
	}
	t.Skip(msg)
}

// m10bNeed checks the prerequisites and returns the two image references.
func m10bNeed(t testing.TB) (localImage, remoteImage string) {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		m10bSkipOrFail(t, "no docker CLI")
	}
	if localImage = os.Getenv("SD_TEST_APP_IMAGE"); localImage == "" {
		m10bSkipOrFail(t, "SD_TEST_APP_IMAGE is not set")
	}
	if remoteImage = os.Getenv("SD_TEST_REMOTE_APP_IMAGE"); remoteImage == "" {
		m10bSkipOrFail(t, "SD_TEST_REMOTE_APP_IMAGE is not set (a TLS registry on the Docker bridge, see templates.yml)")
	}
	testpebble.Need(t)
	return localImage, remoteImage
}

type rigAgent struct {
	name, data string
	proxy      bool
	env        []string
	httpAddr   string // the proxy's HTTP and HTTPS listen addresses (a proxy agent only)
	httpsAddr  string
	url        string // dialled instead of the hub's own address (a relay)
	dockerSock string // used instead of the daemon's own socket (a relay)
	instance   string
	proc       *testbin.Proc
}

type remoteRig struct {
	t           *testing.T
	owner       *testing.T // the whole test: it owns the processes, which outlive a row's sub-test (t)
	dir         string     // 0700, short
	hubData     string
	sock        string
	hubListen   string
	hubHTTPS    string
	agentListen string
	edgeHTTP    string // the edge agent's proxy ports (Pebble validates against them)
	edgeHTTPS   string
	releaseHub  func()
	releaseEdge func()
	pebble      *testpebble.Pebble
	minica      string
	root        *x509.CertPool
	hubArgs     []string
	hubEnv      []string
	hub         *testbin.Proc
	admin       *adminSession
	fp          string
	localImage  string
	remoteImage string
	hubInstance string
	hookDir     string
	armed       []string
	agents      []*rigAgent
	via         string // the url of the agents added from now on (a relay); enrollment stays direct
	viaDocker   string // the Docker socket of the agents added from now on
	secMu       sync.Mutex
	secrets     map[string]string
}

type rigOpts struct {
	armed       bool          // the hub runs with the armed pause (the agent kill matrix)
	renewStable time.Duration // the hub's SERVERDOCK_TESTHOOK_RENEW_STABLE (0: the shipped 10 minutes)
	gitURL      string        // every build fetches this instead of the saved repository URL
}

func newRemoteRig(t *testing.T, o rigOpts) *remoteRig {
	t.Helper()
	local, remote := m10bNeed(t)
	r := &remoteRig{t: t, owner: t, localImage: local, remoteImage: remote, secrets: map[string]string{}}
	r.dir = testbin.ShortDir(t)
	r.hubData = filepath.Join(r.dir, "hub")
	r.sock = filepath.Join(r.dir, "cp.sock")
	hubAddrs, relHub := testbin.ReserveAddrs(t, 3)
	r.hubListen, r.hubHTTPS, r.agentListen = hubAddrs[0], hubAddrs[1], hubAddrs[2]
	r.releaseHub = relHub
	edge, relEdge := testbin.ReserveAddrs(t, 2)
	r.edgeHTTP, r.edgeHTTPS = edge[0], edge[1]
	r.releaseEdge = relEdge
	_, hp, _ := net.SplitHostPort(r.edgeHTTP)
	_, sp, _ := net.SplitHostPort(r.edgeHTTPS)
	hport, _ := strconv.Atoi(hp)
	sport, _ := strconv.Atoi(sp)
	// Pebble's challenge DNS has no AAAA answer: it dials the first AAAA address and does not fall back to IPv4,
	// and the edge proxy listens on the IPv4 loopback only.
	r.pebble = testpebble.Start(t, testpebble.Opts{HTTPPort: hport, TLSPort: sport, NoIPv6: true})
	r.minica = r.pebble.Root
	r.root = r.pebble.IssuanceRoot()

	n := int(remoteSubnet.Add(1)) + 100
	r.hubArgs = []string{"server", "--data", r.hubData, "--control-socket", r.sock, "--listen", r.hubListen, "--https-listen", r.hubHTTPS,
		"--docker-socket", "/var/run/docker.sock", "--allow-loopback-registry",
		"--app-subnet", fmt.Sprintf("10.234.%d.0/24", n), "--project-pool", fmt.Sprintf("10.235.%d.0/24", n),
		"--agent-listen", r.agentListen, "--agent-san", "127.0.0.1",
		"--acme-directory", r.pebble.DirURL, "--acme-ca-root", r.minica}
	if o.armed {
		r.hookDir = filepath.Join(r.dir, "hooks")
		if err := os.MkdirAll(r.hookDir, 0o700); err != nil {
			t.Fatal(err)
		}
		// Only the hub's own environment: no hook variable is ever set on the test process.
		r.hubEnv = []string{"SERVERDOCK_TESTHOOK_ARMED=1", "SERVERDOCK_TESTHOOK_DIR=" + r.hookDir}
	}

	if o.gitURL != "" {
		r.hubEnv = append(r.hubEnv, "SERVERDOCK_TESTHOOK_GIT_URL="+o.gitURL)
	}
	if o.renewStable > 0 {
		r.hubEnv = append(r.hubEnv, "SERVERDOCK_TESTHOOK_RENEW_STABLE="+o.renewStable.String())
	}

	// Clean-up runs last to first: the secret scan last, then the containers, the agents, the hub (after it
	// releases every armed pause, so a paused hub never hangs it) and, first, the redacted log dump.
	t.Cleanup(r.scanSecrets)
	t.Cleanup(r.removeDockerObjects)
	t.Cleanup(r.stopAgents)
	t.Cleanup(r.stopHub)
	t.Cleanup(r.dumpOnFailure)

	r.startHub()
	r.admin = newAdminSession(t, r.hubHTTPS, r.hubData)
	for n, v := range r.admin.Secrets() {
		r.addSecret(n, v)
	}
	r.hubInstance = r.hubInstanceID()
	// The hub's own registry check (rule 10) must accept the remote image reference (a private address).
	host, _, _ := strings.Cut(remote, "/")
	r.admin.must("registries.set", map[string]any{"host": host, "allow_private": true})
	return r
}

func (r *remoteRig) addSecret(name, v string) {
	if v == "" {
		return
	}
	r.secMu.Lock()
	r.secrets[name] = v
	r.secMu.Unlock()
}

// redact replaces every known secret in s.
func (r *remoteRig) redact(s string) string {
	r.secMu.Lock()
	defer r.secMu.Unlock()
	for n, v := range r.secrets {
		s = strings.ReplaceAll(s, v, "[redacted:"+n+"]")
	}
	return s
}

// ---- the hub ----

func (r *remoteRig) startHub() {
	r.t.Helper()
	r.startHubTry(0)
}

func (r *remoteRig) startHubTry(try int) {
	r.t.Helper()
	r.releaseHub()
	umaskMu.Lock()
	old := syscall.Umask(0)
	p := testbin.Start(r.owner, testbin.Options{Args: r.hubArgs, Env: r.hubEnv})
	syscall.Umask(old)
	umaskMu.Unlock()
	r.hub = p
	for _, w := range []string{"control plane listening", "proxy listening"} {
		if err := p.WaitLog(w, 60*time.Second); err != nil {
			// The ports are reserved and let go: while the hub is down an outgoing connection can
			// take one as its own port. The same again is tried, as for an agent's proxy.
			if try < 4 && strings.Contains(p.Logs(), "address already in use") {
				p.Stop()
				time.Sleep(time.Second)
				r.startHubTry(try + 1)
				return
			}
			r.t.Fatalf("the hub did not start: %v", fmt.Errorf("%s", r.redact(err.Error())))
		}
	}
}

// stopHub releases every armed pause, then stops the hub (SIGTERM, SIGKILL after 10 s).
func (r *remoteRig) stopHub() {
	for _, n := range r.armed {
		_ = os.WriteFile(filepath.Join(r.hookDir, "release-"+strings.ReplaceAll(n, ":", "-")), []byte("1"), 0o600)
	}
	if r.hub != nil {
		r.hub.Stop()
	}
}

// restartHub stops the hub cleanly and starts it again on the same data directory and ports.
func (r *remoteRig) restartHub() {
	r.t.Helper()
	r.hub.Stop()
	r.startHub()
}

// withHubDB stops the hub, runs fn on its database and starts it again. The agents reconnect on
// their own: a test waits for the one it needs.
func (r *remoteRig) withHubDB(fn func(*sql.DB)) {
	r.t.Helper()
	r.stopHub()
	st, err := store.Open(context.Background(), r.hubData)
	if err != nil {
		r.t.Fatal(err)
	}
	func() {
		defer st.Close()
		fn(st.W)
	}()
	r.startHub()
}

func (r *remoteRig) hubInstanceID() string {
	var id string
	if !r.scan(`SELECT value FROM meta WHERE key = 'install_id'`, nil, &id) {
		r.t.Fatal("no install_id in the hub's database")
	}
	return id
}

// scan reads the hub's database read-only while it runs.
// The hub writes while this reads, and a read-only connection does not wait for a lock: a
// read that fails is tried again, so that it is never taken for an empty answer.
func (r *remoteRig) scan(q string, args []any, dst ...any) bool {
	deadline := time.Now().Add(10 * time.Second)
	for {
		ro, err := store.OpenReadOnly(r.hubData, store.ReadOnlyOptions{})
		if err == nil {
			err = ro.DB.QueryRow(q, args...).Scan(dst...)
			ro.Close()
		}
		switch {
		case err == nil:
			return true
		case errors.Is(err, sql.ErrNoRows):
			return false
		case time.Now().After(deadline):
			r.t.Logf("reading the hub's database: %v", err)
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// ---- the agents ----

// addAgent enrolls a server called name and starts its agent. The token goes into a 0600 file made with
// O_EXCL, is passed by file name only and is deleted right after enrollment (the agent does not delete it).
func (r *remoteRig) addAgent(name string, proxy bool, env ...string) *rigAgent {
	r.t.Helper()
	data := r.admin.must("servers.add", map[string]any{"name": name})
	if r.fp == "" {
		r.fp, _ = data["ca_fingerprint"].(string)
	}
	tok, _ := data["token"].(string)
	if tok == "" || r.fp == "" {
		r.t.Fatalf("servers.add gave no token or fingerprint (keys: %v)", keysOf(data))
	}
	r.addSecret("enrollment token "+name, tok)
	a := &rigAgent{name: name, data: filepath.Join(r.dir, "agent-"+name), proxy: proxy, env: env, url: r.via, dockerSock: r.viaDocker}
	tokFile := filepath.Join(r.dir, "token-"+name)
	f, err := os.OpenFile(tokFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	_, werr := f.WriteString(tok)
	if cerr := f.Close(); werr != nil || cerr != nil {
		r.t.Fatalf("writing the token file: %v %v", werr, cerr)
	}
	res := testbin.Run(r.t, testbin.Options{Args: []string{"agent", "enroll", "--data", a.data, "--server", r.agentURL(), "--ca-fingerprint", r.fp, "--enroll-token-file", tokFile}})
	if err := os.Remove(tokFile); err != nil {
		r.t.Fatalf("the token file was not left for the rig to delete: %v", err)
	}
	if _, err := os.Stat(tokFile); err == nil {
		r.t.Fatal("the token file is still there")
	}
	if res.Code != 0 {
		r.t.Fatalf("agent enroll exited %d:\n%s%s", res.Code, r.redact(res.Stdout), r.redact(res.Stderr))
	}
	if proxy {
		a.httpAddr, a.httpsAddr = r.edgeHTTP, r.edgeHTTPS
	}
	r.agents = append(r.agents, a)
	r.startAgent(a)
	return a
}

func (r *remoteRig) agentURL() string { return "wss://" + r.agentListen + agent.ConnectPath }

func (r *remoteRig) agentArgs(a *rigAgent) []string {
	url := r.agentURL()
	if a.url != "" {
		url = a.url
	}
	args := []string{"agent", "--data", a.data, "--server", url, "--ca-fingerprint", r.fp, "--docker-socket", cmp.Or(a.dockerSock, "/var/run/docker.sock")}
	if a.proxy {
		args = append(args, "--proxy", "--http-listen", a.httpAddr, "--https-listen", a.httpsAddr)
	}
	return args
}

// startAgent starts (or restarts) the agent on its data directory. A port the previous process held may
// need a moment to be free again: the start is tried again a few times.
func (r *remoteRig) startAgent(a *rigAgent) {
	r.t.Helper()
	if a.proxy {
		r.releaseEdge()
	}
	env := append([]string(nil), a.env...)
	if a.proxy {
		env = append(env, "SSL_CERT_FILE="+r.minica, "SERVERDOCK_TESTHOOK_ACME_DIRECTORY="+r.pebble.DirURL)
	}
	for try := 0; ; try++ {
		p := testbin.Start(r.owner, testbin.Options{Args: r.agentArgs(a), Env: env})
		a.proc = p
		if a.proxy {
			if err := p.WaitLog("edge proxy listening", 30*time.Second); err == nil {
				break
			}
		} else if err := p.WaitLog("docker engine", 30*time.Second); err == nil || strings.Contains(p.Logs(), "docker not usable") {
			break
		}
		if try >= 4 || !strings.Contains(p.Logs(), "address already in use") {
			r.t.Fatalf("the agent %s did not start:\n%s", a.name, r.redact(p.Logs()))
		}
		time.Sleep(time.Second)
	}
	if b, err := os.ReadFile(filepath.Join(a.data, agent.InstanceFile)); err == nil {
		a.instance = strings.TrimSpace(string(b))
	}
}

// killAgent ends the agent with SIGKILL and waits for it.
func (r *remoteRig) killAgent(a *rigAgent) {
	r.t.Helper()
	if err := a.proc.Cmd.Process.Signal(syscall.SIGKILL); err != nil {
		r.t.Fatal(err)
	}
	if _, err := a.proc.Wait(10 * time.Second); err != nil {
		r.t.Fatal(err)
	}
}

func (r *remoteRig) stopAgents() {
	for _, a := range r.agents {
		if a.proc != nil {
			a.proc.Stop()
		}
	}
}

// serverGet is servers.get for name.
func (r *remoteRig) serverGet(name string) map[string]any {
	r.t.Helper()
	return r.admin.must("servers.get", map[string]any{"name": name})
}

// waitSynced waits until the server reports connected (its current session's sync finished).
func (r *remoteRig) waitSynced(name string, limit time.Duration) {
	r.t.Helper()
	deadline := time.Now().Add(limit)
	last := ""
	for time.Now().Before(deadline) {
		code, d := r.admin.action("servers.get", map[string]any{"name": name})
		if code == 200 {
			last, _ = d["status"].(string)
			if last == "connected" {
				return
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	r.t.Fatalf("server %s was not synced within %s (last status %q)", name, limit, last)
}

// waitDisconnected waits until the hub reports the server not connected (30 s at most).
func (r *remoteRig) waitDisconnected(name string) {
	r.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if code, d := r.admin.action("servers.get", map[string]any{"name": name}); code == 200 {
			if c, _ := d["connected"].(bool); !c {
				return
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	r.t.Fatalf("server %s still connected after 30 s", name)
}

// ---- deploys ----

type dstate struct {
	ID                                   int64
	Status, Code, Reason, AppSafe, Stage string
	JobState                             string
}

func splitRef(ref string) (project, service string) {
	project, service, _ = strings.Cut(ref, "/")
	return
}

func (r *remoteRig) deployState(ref string, number int) dstate {
	project, service := splitRef(ref)
	var d dstate
	var code, reason, safe, stage, job sql.NullString
	if !r.scan(`SELECT d.id, d.status, d.reason_code, d.reason, d.app_safe, d.stage, j.state
		FROM deploys d JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id LEFT JOIN jobs j ON j.id = d.job_id
		WHERE p.name = ? AND s.name = ? AND d.number = ?`, []any{project, service, number}, &d.ID, &d.Status, &code, &reason, &safe, &stage, &job) {
		return dstate{}
	}
	d.Code, d.Reason, d.AppSafe, d.Stage, d.JobState = code.String, reason.String, safe.String, stage.String, job.String
	return d
}

func (r *remoteRig) serviceID(ref string) int64 {
	project, service := splitRef(ref)
	var id int64
	r.scan(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, []any{project, service}, &id)
	return id
}

func terminalDeploy(s string) bool {
	return s == "succeeded" || s == "failed" || s == "cancelled" || s == "superseded"
}

// waitDeploy polls deploy number of ref until pred holds.
func (r *remoteRig) waitDeploy(ref string, number int, limit time.Duration, what string, pred func(dstate) bool) dstate {
	r.t.Helper()
	deadline := time.Now().Add(limit)
	var d dstate
	for time.Now().Before(deadline) {
		if d = r.deployState(ref, number); d.ID != 0 && pred(d) {
			return d
		}
		time.Sleep(200 * time.Millisecond)
	}
	r.t.Fatalf("%s: deploy %d of %s did not get there within %s (status %q, stage %q, code %q)", what, number, ref, limit, d.Status, d.Stage, d.Code)
	return d
}

// waitSucceeded waits for a deploy to succeed and fails at once if it fails.
func (r *remoteRig) waitSucceeded(ref string, number int, limit time.Duration) dstate {
	r.t.Helper()
	d := r.waitDeploy(ref, number, limit, "succeeding", func(d dstate) bool { return terminalDeploy(d.Status) })
	if d.Status != "succeeded" {
		r.t.Fatalf("deploy %d of %s ended %s: %s: %s", number, ref, d.Status, d.Code, d.Reason)
	}
	return d
}

// ---- Docker ----

func (r *remoteRig) docker(args ...string) string {
	out, _ := exec.Command("docker", args...).Output()
	return strings.TrimSpace(string(out))
}

type ctr struct{ ID, Deploy, Service, State string }

// containers lists the containers one install owns (all states), optionally of one service.
func (r *remoteRig) containers(instance string, serviceID int64) []ctr {
	args := []string{"ps", "-a", "--no-trunc", "--filter", "label=" + agentops.LabelInstance + "=" + instance}
	if serviceID != 0 {
		args = append(args, "--filter", "label="+agentops.LabelService+"="+strconv.FormatInt(serviceID, 10))
	}
	args = append(args, "--format", `{{.ID}} {{.Label "`+agentops.LabelDeploy+`"}} {{.Label "`+agentops.LabelService+`"}} {{.State}}`)
	list, err := exec.Command("docker", args...).Output()
	if err != nil {
		r.t.Fatalf("docker ps: %v (a list that could not be read is not an empty list)", err)
	}
	var out []ctr
	for _, l := range strings.Split(strings.TrimSpace(string(list)), "\n") {
		if f := strings.Fields(l); len(f) >= 4 {
			out = append(out, ctr{f[0], f[1], f[2], f[3]})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (r *remoteRig) runningOf(instance string, serviceID int64) []ctr {
	var out []ctr
	for _, c := range r.containers(instance, serviceID) {
		if c.State == "running" {
			out = append(out, c)
		}
	}
	return out
}

// containerOfDeploy is the id of the instance's container of one deploy ("" if none).
func (r *remoteRig) containerOfDeploy(instance string, deployID int64) string {
	for _, c := range r.containers(instance, 0) {
		if c.Deploy == strconv.FormatInt(deployID, 10) {
			return c.ID
		}
	}
	return ""
}

func (r *remoteRig) inspectField(id, format string) string {
	return r.docker("inspect", "-f", format, id)
}

// removeDockerObjects removes every container, network and volume of the hub's and the agents' installs.
func (r *remoteRig) removeDockerObjects() {
	insts := []string{r.hubInstance}
	for _, a := range r.agents {
		insts = append(insts, a.instance)
	}
	for _, in := range insts {
		if in == "" {
			continue
		}
		f := "label=" + agentops.LabelInstance + "=" + in
		for _, id := range strings.Fields(r.docker("ps", "-aq", "--filter", f)) {
			_ = exec.Command("docker", "rm", "-f", "-v", id).Run()
		}
		for _, n := range strings.Fields(r.docker("network", "ls", "-q", "--filter", f)) {
			_ = exec.Command("docker", "network", "rm", n).Run()
		}
		for _, v := range strings.Fields(r.docker("volume", "ls", "-q", "--filter", f)) {
			_ = exec.Command("docker", "volume", "rm", "-f", v).Run()
		}
	}
}

// ---- HTTPS from the edge agent ----

func (r *remoteRig) edgeClient(host string, keepAlive bool) *http.Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", r.edgeHTTPS)
		},
		TLSClientConfig:   &tls.Config{ServerName: host, RootCAs: r.root},
		DisableKeepAlives: !keepAlive,
	}
	return &http.Client{Transport: tr, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// httpsAnswer asks the edge agent's HTTPS port for host's /cgi-bin/id, trusting only Pebble's issuance root.
// It returns the status, the trimmed body ("app-<hostname>") and the certificate the server presented.
func (r *remoteRig) httpsAnswer(host string) (int, string, *x509.Certificate, error) {
	cl := r.edgeClient(host, false)
	defer cl.CloseIdleConnections()
	resp, err := cl.Get("https://" + host + "/cgi-bin/id")
	if err != nil {
		return 0, "", nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	var leaf *x509.Certificate
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		leaf = resp.TLS.PeerCertificates[0]
	}
	return resp.StatusCode, strings.TrimSpace(string(b)), leaf, nil
}

// waitAnswer polls until host answers 2xx and returns the body and certificate.
func (r *remoteRig) waitAnswer(host string, limit time.Duration, want func(string) bool) (string, *x509.Certificate) {
	r.t.Helper()
	deadline := time.Now().Add(limit)
	last := ""
	for time.Now().Before(deadline) {
		code, body, leaf, err := r.httpsAnswer(host)
		switch {
		case err != nil:
			last = err.Error()
		case code/100 == 2 && (want == nil || want(body)):
			return body, leaf
		default:
			last = fmt.Sprintf("HTTP %d %q", code, body)
		}
		time.Sleep(250 * time.Millisecond)
	}
	r.t.Fatalf("%s did not answer as wanted within %s (last: %s)", host, limit, last)
	return "", nil
}

func appOf(id string) string { return "app-" + id[:12] }

type sample struct {
	at     time.Time
	status int
	body   string
	err    error
}

type loadResult struct{ perG [][]sample }

// startLoader runs n goroutines of keep-alive HTTPS requests at host; stop ends them and prints the totals.
func (r *remoteRig) startLoader(host string, n int) (stop func() loadResult) {
	stopCh := make(chan struct{})
	res := make([][]sample, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cl := r.edgeClient(host, true)
			defer cl.CloseIdleConnections()
			for {
				select {
				case <-stopCh:
					return
				default:
				}
				s := sample{at: time.Now()}
				resp, err := cl.Get("https://" + host + "/cgi-bin/id")
				if err != nil {
					s.err = err
				} else {
					b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
					resp.Body.Close()
					s.status, s.body = resp.StatusCode, strings.TrimSpace(string(b))
				}
				res[i] = append(res[i], s)
				time.Sleep(5 * time.Millisecond)
			}
		}(i)
	}
	var once sync.Once
	var out loadResult
	return func() loadResult {
		once.Do(func() {
			close(stopCh)
			wg.Wait()
			out = loadResult{perG: res}
			reqs, bad, errs := out.totals()
			fmt.Printf("M10B LOAD requests=%d non2xx=%d errors=%d\n", reqs, bad, errs)
		})
		return out
	}
}

func (l loadResult) totals() (reqs, non2xx, errs int) {
	for _, g := range l.perG {
		for _, s := range g {
			reqs++
			switch {
			case s.err != nil:
				errs++
			case s.status/100 != 2:
				non2xx++
			}
		}
	}
	return
}

// neverBack checks, per goroutine, that once an answer was newer(...) no later request of that goroutine got
// an answer that is older(...): completion order across goroutines proves nothing.
func (l loadResult) neverBack(newer, older func(body string) bool) (sawNewer bool, err error) {
	for i, g := range l.perG {
		seen := false
		for _, s := range g {
			if s.err != nil || s.status/100 != 2 {
				continue
			}
			if newer(s.body) {
				seen, sawNewer = true, true
			} else if seen && older(s.body) {
				return sawNewer, fmt.Errorf("goroutine %d: an older version answered after a newer one (%s)", i, s.body)
			}
		}
	}
	return sawNewer, nil
}

// ---- the armed pause (the agent kill matrix) ----

func hookName(point string) string { return strings.ReplaceAll(point, ":", "-") }

func (r *remoteRig) arm(point string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.hookDir, "arm-"+hookName(point)), []byte("1"), 0o600); err != nil {
		r.t.Fatal(err)
	}
	r.armed = append(r.armed, point)
}

func (r *remoteRig) waitPaused(point string, limit time.Duration) {
	r.t.Helper()
	p := filepath.Join(r.hookDir, "paused-"+hookName(point))
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(p); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.t.Fatalf("the hub did not pause at %s within %s", point, limit)
}

func (r *remoteRig) release(point string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.hookDir, "release-"+hookName(point)), []byte("1"), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// hookFilesLeft lists the arm-, paused- and release- files that are still there.
func (r *remoteRig) hookFilesLeft() []string {
	ents, _ := os.ReadDir(r.hookDir)
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// ---- the secret scan and the log dump ----

// logs are every log the rig can read: the hub's, each agent's, the saved proxy state and the deploy logs.
func (r *remoteRig) logs() map[string]string {
	out := map[string]string{}
	if r.hub != nil {
		out["hub log"] = r.hub.Logs()
	}
	for _, a := range r.agents {
		if a.proc != nil {
			out["agent "+a.name+" log"] = a.proc.Logs()
		}
		if b, err := os.ReadFile(filepath.Join(a.data, "proxy-state.json")); err == nil {
			out["agent "+a.name+" proxy-state.json"] = string(b)
		}
	}
	root := filepath.Join(r.hubData, "deploy-logs")
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".log.gz") {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		zr, err := gzip.NewReader(f)
		if err != nil {
			return nil
		}
		b, _ := io.ReadAll(io.LimitReader(zr, 2<<20))
		rel, _ := filepath.Rel(root, p)
		out["deploy log "+rel] = string(b)
		return nil
	})
	return out
}

// scanSecrets fails the test when a log, the saved state or a deploy log holds a secret. It names the secret
// and the file, never the text around it.
func (r *remoteRig) scanSecrets() {
	r.secMu.Lock()
	secrets := map[string]string{}
	for n, v := range r.secrets {
		secrets[n] = v
	}
	r.secMu.Unlock()
	for where, text := range r.logs() {
		for n, v := range secrets {
			if strings.Contains(text, v) {
				r.t.Errorf("the secret %q is in the %s", n, where)
			}
		}
	}
}

func (r *remoteRig) dumpOnFailure() {
	if !r.t.Failed() {
		return
	}
	for where, text := range r.logs() {
		if strings.HasSuffix(where, "proxy-state.json") {
			continue
		}
		if len(text) > 60000 {
			text = "...\n" + text[len(text)-60000:]
		}
		r.t.Logf("%s:\n%s", where, r.redact(text))
	}
}

// answerBodyHas reports whether b is an app answer.
func appAnswer(b string) bool { return strings.HasPrefix(b, "app-") }

// deployWithDomain creates project/service ref on server with the remote test image (blue-green, a TCP health
// check, a drain of 10 s: the shortest services.create takes), waits for deploy 1 and for the domain's
// certificate, and returns deploy 1 and its container. extra overrides fields of the services.create input.
func (r *remoteRig) deployWithDomain(ref, server, host string, extra map[string]any) (dstate, string) {
	r.t.Helper()
	project, name := splitRef(ref)
	in := map[string]any{"project": project, "name": name, "server": server, "image_ref": r.remoteImage, "container_port": 8080, "deploy": true,
		"health": map[string]any{"kind": "tcp", "timeout_s": 30, "passes": 1}, "drain_s": 10, "stop_grace_s": 2}
	for k, v := range extra {
		in[k] = v
	}
	r.admin.must("services.create", in)
	d := r.waitSucceeded(ref, 1, 180*time.Second)
	var inst string
	for _, a := range r.agents {
		if a.name == server {
			inst = a.instance
		}
	}
	c := r.containerOfDeploy(inst, d.ID)
	if c == "" {
		r.t.Fatalf("deploy 1 of %s has no container", ref)
	}
	r.admin.must("domains.add", map[string]any{"service": ref, "name": host})
	if body, _ := r.waitAnswer(host, 90*time.Second, appAnswer); body != appOf(c) {
		r.t.Fatalf("%s answers %q, want %q", host, body, appOf(c))
	}
	return d, c
}

// objectsOf lists the ids of an install's containers (with their state), networks and volumes, sorted: two
// calls that return equal text mean nothing of the install changed.
func (r *remoteRig) objectsOf(instance string) string {
	f := "label=" + agentops.LabelInstance + "=" + instance
	var b strings.Builder
	for _, c := range r.containers(instance, 0) {
		b.WriteString("c " + c.ID + " " + c.State + "\n")
	}
	for _, kind := range []string{"network", "volume"} {
		ids := strings.Fields(r.docker(kind, "ls", "-q", "--filter", f))
		sort.Strings(ids)
		b.WriteString(kind + " " + strings.Join(ids, " ") + "\n")
	}
	return b.String()
}
