// Package hubtest builds a real hub, with a real registry, CA and agent listener, and runs
// in-process fake enrolled agents against it (plan 0031 step 8; step 13 moves the tests that
// used the shared token here). It is test support: nothing in the server imports it.
package hubtest

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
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
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Quiet is a logger that drops everything.
var Quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// Env is a hub with enrolled-server support listening on a loopback TLS port.
type Env struct {
	Hub *hub.Hub
	Reg *servers.Registry
	DB  *store.Store
	PKI *pki.Manager
	URL string // wss://127.0.0.1:port/agent/connect
	FP  string // the CA fingerprint agents pin

	mu   sync.Mutex
	data map[string]string // name (lower case) to the agent's data directory
}

// New starts the environment; it is closed with the test.
func New(t testing.TB, opts ...hub.Option) *Env { return NewWithClock(t, nil, opts...) }

// NewWithClock is New with the hub CA and the registry on now (nil: the real clock). A test that
// moves a certificate close to its expiry moves now after the agents have connected: the hub's
// certificate for the agents is made at the real time, the agents' own at now.
func NewWithClock(t testing.TB, now func() time.Time, opts ...hub.Option) *Env {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	mgr, err := pki.Open(pki.Options{Dir: filepath.Join(t.TempDir(), "pki"), SANs: []string{"127.0.0.1"}, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reg := &servers.Registry{DB: st, Signer: mgr, Now: now}
	e := &Env{Reg: reg, DB: st, PKI: mgr, FP: mgr.CAFingerprint(), data: map[string]string{}}
	e.Hub = hub.New(ctx, Quiet, append([]hub.Option{hub.WithRegistry(reg, mgr)}, opts...)...)
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET "+agent.ConnectPath, e.Hub)
	mux.Handle("POST "+hub.EnrollPath, e.Hub.EnrollHandler())
	srv := &http.Server{Handler: mux}
	done := make(chan struct{})
	go func() { defer close(done); _ = srv.Serve(tls.NewListener(raw, mgr.ServerTLSConfig())) }()
	e.URL = "wss://" + raw.Addr().String() + agent.ConnectPath
	t.Cleanup(func() { cancel(); srv.Close(); <-done; st.Close() })
	return e
}

// Agent is one running fake enrolled agent.
type Agent struct {
	Name string
	Data string
	stop func()
}

// Stop ends the agent's client and waits for it.
func (a *Agent) Stop() { a.stop() }

// EnrolledAgent adds name to the registry, enrolls an agent with a real token and
// certificate, and runs its client with ops as the EnrolledOK handlers (it connects at
// once). mut may change the client's config.
func (e *Env) EnrolledAgent(t testing.TB, name string, ops map[string]agent.Handler, mut func(*agent.ClientConfig)) *Agent {
	t.Helper()
	add, err := e.Reg.Add(context.Background(), name, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	return e.enrollAndRun(t, name, add.Token, ops, mut)
}

// Reenroll gives name a new certificate (the old session is closed) and starts a new agent.
func (e *Env) Reenroll(t testing.TB, name string, ops map[string]agent.Handler, mut func(*agent.ClientConfig)) *Agent {
	t.Helper()
	add, err := e.Reg.Add(context.Background(), name, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	return e.enrollAndRun(t, name, add.Token, ops, mut)
}

func (e *Env) enrollAndRun(t testing.TB, name, tok string, ops map[string]agent.Handler, mut func(*agent.ClientConfig)) *Agent {
	t.Helper()
	data := t.TempDir()
	if _, err := agent.Enroll(context.Background(), agent.EnrollConfig{URL: e.URL, CAFingerprint: e.FP, Token: tok, Data: data, Euid: os.Geteuid()}); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.data[strings.ToLower(name)] = data
	e.mu.Unlock()
	cert, _, err := agent.LoadIdentity(data, os.Geteuid(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cfg := agent.ClientConfig{URL: e.URL, CAFingerprint: e.FP, Cert: cert, ID: name, Log: Quiet, Ops: ops,
		Backoff: agent.Backoff{Min: 10 * time.Millisecond, Max: 50 * time.Millisecond}}
	if mut != nil {
		mut(&cfg)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = agent.RunClient(ctx, cfg) }()
	a := &Agent{Name: name, Data: data}
	a.stop = func() { cancel(); <-done }
	t.Cleanup(a.stop)
	return a
}

// WaitSession waits for name's session to be one other than notSeq.
func (e *Env) WaitSession(t testing.TB, name string, notSeq uint64) *hub.Session {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second) // only a failure waits this long; a loaded CI runner needed more than 10 s
	for time.Now().Before(deadline) {
		if s, ok := e.Hub.Get(name); ok && s.Seq != notSeq {
			return s
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("agent %q did not connect", name)
	return nil
}

// Instance is the instance id the fake agents report unless a test sets another.
var Instance = strings.Repeat("a", 32)

// InfoHandler answers server_info with the given instance and capabilities.
func InfoHandler(instance string, caps ...string) agent.Handler {
	return func(context.Context, json.RawMessage, *agent.Out) (any, error) {
		var r agent.ServerInfoResult
		r.Instance, r.Caps, r.NowMS = instance, caps, time.Now().UnixMilli()
		r.Agent, r.DockerRootFreeBytes = "test", agent.FreeUnknown
		r.ProxyState.Saved = true
		return r, nil
	}
}

// Reconnect starts another client for an enrolled server with the certificate of its first
// enrollment (an agent restarting on the same machine).
func (e *Env) Reconnect(t testing.TB, name string, ops map[string]agent.Handler) *Agent {
	t.Helper()
	dir := e.dataOf(name)
	cert, _, err := agent.LoadIdentity(dir, os.Geteuid(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cfg := agent.ClientConfig{URL: e.URL, CAFingerprint: e.FP, Cert: cert, ID: name, Log: Quiet, Ops: ops,
		Backoff: agent.Backoff{Min: 10 * time.Millisecond, Max: 50 * time.Millisecond}}
	done := make(chan struct{})
	go func() { defer close(done); _ = agent.RunClient(ctx, cfg) }()
	a := &Agent{Name: name, Data: dir}
	a.stop = func() { cancel(); <-done }
	t.Cleanup(a.stop)
	return a
}

// DataOf is the data directory of the agent enrolled as name ("" for none).
func (e *Env) DataOf(name string) string { return e.dataOf(name) }

func (e *Env) dataOf(name string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.data[strings.ToLower(name)]
}
