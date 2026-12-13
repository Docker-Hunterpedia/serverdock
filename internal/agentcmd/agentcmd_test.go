package agentcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
)

func slim() Agent { return Agent{Prog: "serverdock-agent", Version: "9.9.9"} }

func edgeCapable() Agent {
	return Agent{Prog: "serverdock agent", Version: "9.9.9", StartEdge: nil}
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
