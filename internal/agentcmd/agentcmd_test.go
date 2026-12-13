package agentcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub/hubtest"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
)

func slim() Agent { return Agent{Prog: "serverdock-agent", Version: "9.9.9"} }

// noEdge stands for the full binary's edge starter, which this package never links.
func noEdge(Config, *slog.Logger) (*Edge, func(), error) {
	return nil, nil, errors.New("no edge in tests")
}

func edgeCapable() Agent {
	return Agent{Prog: "serverdock agent", Version: "9.9.9", StartEdge: noEdge}
}

// TestServerdockAgentMatchesServerdockAgentRun: `serverdock-agent run ARGS` and
// `serverdock-agent ARGS` are the same command, and the slim parser reads the shared flags
// exactly as the full one does (plan 0032 D1: one command code, two mains).
func TestServerdockAgentMatchesServerdockAgentRun(t *testing.T) {
	fp := "sha256:" + strings.Repeat("ab", 32)
	cases := [][]string{
		{"--server", "ws://127.0.0.1:1/agent/connect", "--data", t.TempDir()},
		{"--server", "wss://hub.example:7443/agent/connect", "--ca-fingerprint", fp, "--data", t.TempDir()},
		{"--server", "http://x/"},
		{},
	}
	for _, args := range cases {
		var a, b bytes.Buffer
		ca := slim().Main(args, &a)
		cb := slim().Main(append([]string{"run"}, args...), &b)
		if ca != cb || a.String() != b.String() {
			t.Errorf("%v: %d %q vs %d %q", args, ca, a.String(), cb, b.String())
		}
		pa, ea := slim().ParseFlags(args, &a)
		pb, eb := edgeCapable().ParseFlags(args, &b)
		pb.HTTPListen, pb.HTTPSListen = "", "" // the edge's defaults; the shared flags are what must agree
		if !reflect.DeepEqual(pa, pb) || (ea == nil) != (eb == nil) {
			t.Errorf("%v: parsers differ: %+v %v vs %+v %v", args, pa, ea, pb, eb)
		}
	}
}

// TestSlimAgentHasNoProxyFlags: the worker agent has no --proxy and no listen flags, and
// refuses them.
func TestSlimAgentHasNoProxyFlags(t *testing.T) {
	var buf bytes.Buffer
	for _, f := range []string{"--proxy", "--http-listen=:80", "--https-listen=:443"} {
		if _, err := slim().ParseFlags([]string{"--server", "ws://127.0.0.1/agent/connect", f}, &buf); err == nil {
			t.Errorf("%s accepted by the worker agent", f)
		}
	}
	// And Run refuses an edge it cannot start.
	err := slim().Run(context.Background(), Config{Proxy: true, Data: t.TempDir()}, slog.New(slog.DiscardHandler))
	if err == nil {
		t.Error("Run started an edge without StartEdge")
	}
}

// TestSlimAgentHasNoProxyCap: an agent with no edge lists no proxy capability and serves no
// proxy or certificate op: those answer "the proxy is not running on this server".
func TestSlimAgentHasNoProxyCap(t *testing.T) {
	docker := dockerapi.New("/nonexistent")
	defer docker.Close()
	d := RemoteDeps(docker, "0123456789abcdef0123456789abcdef", "", "9.9.9", slog.New(slog.DiscardHandler), nil)
	if d.Proxy != nil || d.ProxyFacts.On || d.ProxyStore != nil {
		t.Fatalf("an edge is wired: %+v", d)
	}
	ops, err := RemoteOps(docker, "0123456789abcdef0123456789abcdef", "", "9.9.9", slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{agent.OpTLSCertPut, agent.OpTLSCertDrop, agent.OpTLSCertList, agent.OpCertStatus, agent.OpProxyApply} {
		h := ops[op]
		if h == nil {
			continue // not served at all is as good
		}
		var args any = map[string]any{}
		if op == agent.OpTLSCertDrop {
			args = map[string]string{"host": "a.example.com"}
		}
		raw, _ := json.Marshal(args)
		_, err := h(context.Background(), raw, nil)
		if err == nil || !strings.Contains(err.Error(), "proxy is not running") {
			t.Errorf("%s on a worker agent: %v", op, err)
		}
	}
}

// The enrollment token shape here is the control plane's (servers.ValidTokenFormat); this
// package may not import it outside tests, so this test keeps the two the same.
func TestEnrollTokenShapeMatchesTheControlPlane(t *testing.T) {
	good := "sde_" + strings.Repeat("a", 43)
	for _, tok := range []string{good, good + "x", good[:len(good)-1], "sde_" + strings.Repeat("-", 43), "sde_" + strings.Repeat("_", 43), "xde_" + strings.Repeat("a", 43), "sde_" + strings.Repeat("+", 43), "sde_" + strings.Repeat("a", 42) + "\n", ""} {
		if (ValidEnrollToken(tok) == nil) != servers.ValidTokenFormat(tok) {
			t.Errorf("%q: agentcmd and servers disagree", tok)
		}
	}
}

func TestMemLimitByMode(t *testing.T) {
	if MemLimitFor(false) != 20<<20 || MemLimitFor(true) != 80<<20 {
		t.Errorf("limits %d %d", MemLimitFor(false), MemLimitFor(true))
	}
}

func TestWorkerWithoutIdentityExits78AndNamesItself(t *testing.T) {
	var errb bytes.Buffer
	code := slim().Main([]string{"--server", "ws://127.0.0.1:1/agent/connect", "--data", t.TempDir()}, &errb)
	if code != ExitConfig || ExitConfig != 78 || !strings.Contains(errb.String(), "serverdock-agent enroll") {
		t.Fatalf("%d %q", code, errb.String())
	}
}

// TestAgentLogsConnectedToHub: the line the installer waits for appears once the agent has
// connected to a real hub with its enrolled certificate, names the server, and holds no
// secret (plan 0032 D3 item 2).
func TestAgentLogsConnectedToHub(t *testing.T) {
	env := hubtest.New(t)
	add, err := env.Reg.Add(context.Background(), "web1", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	if _, err := agent.Enroll(context.Background(), agent.EnrollConfig{URL: env.URL, CAFingerprint: env.FP, Token: add.Token, Data: data, Euid: os.Geteuid()}); err != nil {
		t.Fatal(err)
	}
	cert, name, err := agent.LoadIdentity(data, os.Geteuid(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var logs lockedBuffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- slim().Run(ctx, Config{Server: env.URL, CAFingerprint: env.FP, ID: name, Cert: cert, DockerSocket: "/nonexistent", Data: data},
			slog.New(slog.NewTextHandler(&logs, nil)))
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(logs.String(), agent.LogConnected) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	got := logs.String()
	if !strings.Contains(got, `msg="connected to hub" server=web1`) {
		t.Fatalf("no connected line: %s", got)
	}
	if strings.Contains(got, "PRIVATE KEY") || strings.Contains(got, add.Token) {
		t.Fatal("a secret is in the log")
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// V13: the worker agent says where --proxy lives instead of "flag provided but not defined".
func TestSlimAgentProxyFlagSaysWhereItLives(t *testing.T) {
	var buf bytes.Buffer
	if code := slim().Main([]string{"--proxy"}, &buf); code == 0 || !strings.Contains(buf.String(), "serverdock agent --proxy") {
		t.Errorf("%d %s", code, buf.String())
	}
}
