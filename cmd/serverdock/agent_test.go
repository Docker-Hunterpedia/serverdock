package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentcmd"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub/hubtest"
)

func TestParseAgentFlags(t *testing.T) {
	var buf bytes.Buffer
	c, err := fullAgent().ParseFlags([]string{"--server", "ws://127.0.0.1:80/agent/connect", "--id", "n1"}, &buf)
	if err != nil || c.DockerSocket != "/var/run/docker.sock" || c.ID != "n1" {
		t.Fatalf("%+v %v", c, err)
	}
	fp := "sha256:" + strings.Repeat("ab", 32)
	c, err = fullAgent().ParseFlags([]string{"--server", "wss://hub.example:7443/agent/connect", "--ca-fingerprint", fp, "--id", "n1"}, &buf)
	if err != nil || c.CAFingerprint != fp {
		t.Fatalf("wss: %+v %v", c, err)
	}
	bad := [][]string{
		{},
		{"--server", "http://x/", "--id", "a"},
		{"--server", "ws://127.0.0.1/agent/connect", "--id", "a", "--http-listen", ":8080"},                                   // listen flags need --proxy
		{"--server", "ws://127.0.0.1/agent/connect", "--id", "a", "--proxy", "--http-listen", ":80", "--https-listen", ":80"}, // same address
		{"--server", "ws://127.0.0.1/agent/connect", "--id", "a", "--proxy", "--https-listen", "nowhere"},
		{"--server", "ws://127.0.0.1/agent/connect", "--id", "a", "--proxy-listen", ":80"}, // the preview flag is gone
		{"--server", "ws://127.0.0.1/agent/connect", "--id", "a", "extra"},
		{"--server", "ws://hub.example/agent/connect", "--id", "a"},                           // cleartext to a remote host
		{"--server", "wss://hub.example/agent/connect", "--id", "a"},                          // no fingerprint
		{"--server", "wss://hub.example/agent/connect", "--id", "a", "--ca-fingerprint", "x"}, // bad fingerprint
	}
	for _, a := range bad {
		if _, err := fullAgent().ParseFlags(a, &buf); err == nil {
			t.Errorf("%v should fail", a)
		}
	}
}

// enrolledAgentData enrolls an agent named name against a real hub and returns its data
// directory and certificate, and the hub environment (whose CA the agent pins).
func enrolledAgentData(t *testing.T, name string) (data string, cert *tls.Certificate, env *hubtest.Env) {
	t.Helper()
	env = hubtest.New(t)
	add, err := env.Reg.Add(context.Background(), name, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	data = t.TempDir()
	if _, err := agent.Enroll(context.Background(), agent.EnrollConfig{URL: env.URL, CAFingerprint: env.FP, Token: add.Token, Data: data, Euid: os.Geteuid()}); err != nil {
		t.Fatal(err)
	}
	cert, _, err = agent.LoadIdentity(data, os.Geteuid(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return data, cert, env
}

// TestAgentWithoutIdentityExits78: an agent with no DATA/identity says how to enroll and
// exits with the configuration code (a restart cannot fix it), whatever else it was given:
// the shared token, SD_AGENT_TOKEN and --id no longer make a connection (plan 0031 D13).
func TestAgentWithoutIdentityExits78(t *testing.T) {
	t.Setenv("SD_AGENT_TOKEN", "an-old-token-that-must-not-matter-1234567890")
	for _, args := range [][]string{
		{"--server", "ws://127.0.0.1:1/agent/connect", "--data", t.TempDir()},
		{"--server", "ws://127.0.0.1:1/agent/connect", "--id", "a", "--data", t.TempDir()},
		{"--server", "ws://127.0.0.1:1/agent/connect", "--id", "a", "--data", t.TempDir(), "--proxy"},
	} {
		var errb bytes.Buffer
		code := agentMain(args, &errb)
		if code != exitConfig || exitConfig != 78 {
			t.Fatalf("%v: code %d %q", args, code, errb.String())
		}
		for _, want := range []string{"this server is not enrolled", "serverdock agent enroll", "the shared token was removed in " + version} {
			if !strings.Contains(errb.String(), want) {
				t.Errorf("%v: the message lacks %q: %s", args, want, errb.String())
			}
		}
		if strings.Contains(errb.String(), "an-old-token") {
			t.Error("the token was echoed")
		}
	}
	// The agent's own token flag is gone.
	var errb bytes.Buffer
	if code := agentMain([]string{"--server", "ws://127.0.0.1:1/agent/connect", "--agent-token-file", "/x"}, &errb); code != 2 {
		t.Errorf("--agent-token-file: code %d", code)
	}
}

// lockedLog is a buffer that is read while something may still write to it.
type lockedLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestRunAgentStopsOnCancelAndLogsNoSecret(t *testing.T) {
	data, cert, env := enrolledAgentData(t, "web1")
	var logs lockedLog // the clean-up of a builder may still write when Run has returned
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- fullAgent().Run(ctx, agentcmd.Config{Server: "wss://127.0.0.1:1/agent/connect", CAFingerprint: env.FP, ID: "web1", Cert: cert, DockerSocket: "/nonexistent", Data: data},
			slog.New(slog.NewTextHandler(&logs, nil)))
	}()
	time.Sleep(300 * time.Millisecond) // at least one failed dial gets logged
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runAgent did not stop")
	}
	if strings.Contains(logs.String(), "PRIVATE KEY") {
		t.Fatalf("a key leaked into logs: %s", logs.String())
	}
}

// TestRemoteDepsAreLeastPrivilege pins the wiring of an enrolled agent (plan 0031 D3): the
// remote rules on, no bind check, no S3 dialer, no loopback registry, no proxy applier and no
// uploads manager of its own at this step, and handlers that build.
func TestRemoteDepsAreLeastPrivilege(t *testing.T) {
	docker := dockerapi.New("/nonexistent")
	defer docker.Close()
	d := agentcmd.RemoteDeps(docker, "0123456789abcdef0123456789abcdef", "", version, slog.New(slog.DiscardHandler), nil)
	if !d.Remote {
		t.Error("Remote is off")
	}
	if d.BindCheck != nil || d.CheckBindSource != nil {
		t.Error("a bind check is wired: bind mounts must be off on a remote server")
	}
	if d.S3Dial != nil {
		t.Error("an S3 dialer is wired: backups are local-only")
	}
	if d.AllowLoopbackRegistry {
		t.Error("the loopback registry is allowed")
	}
	if d.PanelOps != nil {
		t.Error("the panel's own ops are wired: they are local-only")
	}
	if d.CheckCreate == nil {
		t.Error("no create policy")
	}
	ops, err := agentcmd.RemoteOps(docker, "0123456789abcdef0123456789abcdef", "", version, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) == 0 {
		t.Error("no handlers")
	}
}

func TestParseAgentProxyFlags(t *testing.T) {
	var buf bytes.Buffer
	base := []string{"--server", "ws://127.0.0.1/agent/connect", "--id", "a"}
	c, err := fullAgent().ParseFlags(base, &buf)
	if err != nil || c.Proxy {
		t.Fatalf("default: %+v %v", c, err)
	}
	c, err = fullAgent().ParseFlags(append(base, "--proxy"), &buf)
	if err != nil || !c.Proxy || c.HTTPListen != ":80" || c.HTTPSListen != ":443" {
		t.Fatalf("--proxy: %+v %v", c, err)
	}
	c, err = fullAgent().ParseFlags(append(base, "--proxy", "--http-listen", "127.0.0.1:8080", "--https-listen", ":8443"), &buf)
	if err != nil || c.HTTPListen != "127.0.0.1:8080" || c.HTTPSListen != ":8443" {
		t.Fatalf("listen flags: %+v %v", c, err)
	}
	// The token path never runs an edge proxy.
	var errb bytes.Buffer
	if code := agentMain(append(append([]string{}, base...), "--proxy", "--data", t.TempDir()), &errb); code != exitConfig || !strings.Contains(errb.String(), "not enrolled") {
		t.Errorf("--proxy without an identity: %d %q", code, errb.String())
	}
}

// The footprint split of plan 0031 D7: 20 MiB without --proxy, 80 MiB with it.
func TestAgentMemLimitByMode(t *testing.T) {
	if agentcmd.MemLimitFor(false) != 20<<20 || agentcmd.MemLimitFor(true) != 80<<20 {
		t.Errorf("limits %d %d", agentcmd.MemLimitFor(false), agentcmd.MemLimitFor(true))
	}
}

func TestRemoteDepsWireTheProxyOnlyWithProxy(t *testing.T) {
	docker := dockerapi.New("/nonexistent")
	defer docker.Close()
	inst := "0123456789abcdef0123456789abcdef"
	d := agentcmd.RemoteDeps(docker, inst, t.TempDir(), version, slog.New(slog.DiscardHandler), nil)
	if d.Proxy != nil || d.ProxyFacts.On || d.ProxyStore != nil {
		t.Error("the proxy is wired without --proxy")
	}
	if d.AppSubnet == nil {
		t.Error("no own app subnet reader")
	}
	edge := &agentcmd.Edge{Applier: proxy.NewApplier(proxy.Config{DataDir: t.TempDir(), Listen: ":80", Edge: &proxy.Edge{HTTPSListen: ":443"}}),
		HTTP: ":80", HTTPS: ":443", Store: agentops.NewProxyStateStore(t.TempDir())}
	d = agentcmd.RemoteDeps(docker, inst, t.TempDir(), version, slog.New(slog.DiscardHandler), edge)
	if d.Proxy == nil || !d.ProxyFacts.On || d.ProxyFacts.HTTP != ":80" || d.ProxyStore == nil || !d.Remote {
		t.Errorf("edge wiring: %+v", d)
	}
	if d.S3Dial != nil || d.BindCheck != nil || d.AllowLoopbackRegistry {
		t.Error("--proxy widened the wiring")
	}
	if _, err := agentops.Handlers(d); err != nil {
		t.Fatal(err)
	}
}

func freeLocalAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// TestProxyStateSavedAndAppliedBeforeDial: an enrolled agent started with --proxy serves its
// saved route list while the hub is unreachable, because the list is applied before the first
// dial (plan 0031 D7).
func TestProxyStateSavedAndAppliedBeforeDial(t *testing.T) {
	// A real enrolled identity (the agent reloads its certificate before each dial); the hub
	// it enrolled with is then unreachable.
	data, cert, env := enrolledAgentData(t, "web1")
	state := `{"v":1,"applied_at":"2026-12-13T10:00:00Z","args":{"domains":[{"host":"off.example.com","page":"not_running","paused":true}]}}`
	if err := os.WriteFile(filepath.Join(data, agentops.ProxyStateFile), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	httpAddr, httpsAddr := freeLocalAddr(t), freeLocalAddr(t)
	var logs lockedBuf // the agent writes while the test reads
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- fullAgent().Run(ctx, agentcmd.Config{
			Server: "wss://127.0.0.1:1/agent/connect", CAFingerprint: env.FP, ID: "web1", Cert: cert,
			DockerSocket: "/nonexistent", Data: data, Proxy: true, HTTPListen: httpAddr, HTTPSListen: httpsAddr,
		}, slog.New(slog.NewTextHandler(&logs, nil)))
	}()
	status := func(host string) int {
		for i := 0; i < 50; i++ {
			req, _ := http.NewRequest("GET", "http://"+httpAddr+"/", nil)
			req.Host = host
			resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
			if err == nil {
				resp.Body.Close()
				return resp.StatusCode
			}
			time.Sleep(100 * time.Millisecond)
		}
		return 0
	}
	// The listeners open a moment before the saved routes are applied, and until then every name
	// is 421: ask once the agent says that it applied them.
	for i := 0; i < 100 && !strings.Contains(logs.String(), "applied the saved proxy routes"); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	// The saved domain is known (503 "being set up": no certificate yet); any other name is 421.
	if got := status("off.example.com"); got != 503 {
		t.Errorf("a saved domain answers %d, want 503 (logs: %s)", got, logs.String())
	}
	if got := status("other.example.com"); got != 421 {
		t.Errorf("an unknown name answers %d, want 421", got)
	}
	if !strings.Contains(logs.String(), "applied the saved proxy routes") {
		t.Errorf("logs: %s", logs.String())
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("runAgent did not stop")
	}
}
