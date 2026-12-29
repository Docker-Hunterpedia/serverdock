package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// fakeEngine is a minimal dockerd on a unix socket: /_ping, an empty container
// list and a fixed network list.
type fakeEngine struct {
	mu       sync.Mutex
	networks string // JSON for GET /networks
	paths    []string
	// created holds the networks made through POST /networks/create, by name,
	// as the inspect JSON GET /networks/<name> then returns.
	created map[string]string
	// listFails makes GET /containers/json answer 500 (Docker "down" for Sync).
	listFails atomic.Bool
	// netsFail makes GET /networks answer 500 (the subnet cannot be chosen yet).
	netsFail atomic.Bool
	// pullMsg, when set, is the message of the 500 a POST /images/create answers with;
	// pulls counts those requests.
	pullMsg atomic.Value
	pulls   atomic.Int32
}

func startFakeEngine(t *testing.T, networks string) (string, *fakeEngine) {
	t.Helper()
	fe := &fakeEngine{networks: networks}
	dir, err := os.MkdirTemp("", "sdw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_ping" {
			w.Header().Set("API-Version", "1.45")
			io.WriteString(w, "OK")
			return
		}
		_, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v"), "/")
		fe.mu.Lock()
		fe.paths = append(fe.paths, r.Method+" /"+path)
		nets := fe.networks
		fe.mu.Unlock()
		switch {
		case r.Method == "GET" && path == "events":
			// The reconciler's stream (step 10): open, no events, until the client leaves.
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		case r.Method == "GET" && path == "containers/json":
			if fe.listFails.Load() {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			io.WriteString(w, `[]`)
		case r.Method == "POST" && path == "networks/create":
			var c struct {
				Name   string
				IPAM   struct{ Config []map[string]string }
				Labels map[string]string
				Option map[string]string `json:"Options"`
			}
			if err := json.NewDecoder(r.Body).Decode(&c); err != nil || len(c.IPAM.Config) != 1 {
				http.Error(w, "bad create", http.StatusBadRequest)
				return
			}
			lb, _ := json.Marshal(c.Labels)
			ob, _ := json.Marshal(c.Option)
			cfg, _ := json.Marshal(c.IPAM.Config)
			fe.mu.Lock()
			if fe.created == nil {
				fe.created = map[string]string{}
			}
			fe.created[c.Name] = `{"Id":"` + strings.Repeat("a", 64) + `","Name":"` + c.Name + `","Driver":"bridge","Options":` + string(ob) + `,"Labels":` + string(lb) + `,"IPAM":{"Config":` + string(cfg) + `},"Containers":{}}`
			fe.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"Id":"`+strings.Repeat("a", 64)+`"}`)
		case r.Method == "GET" && strings.HasPrefix(path, "networks/"):
			fe.mu.Lock()
			body, ok := fe.created[strings.TrimPrefix(path, "networks/")]
			fe.mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			io.WriteString(w, body)
		case r.Method == "GET" && path == "networks":
			if fe.netsFail.Load() {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			io.WriteString(w, nets)
		case r.Method == "GET" && path == "info":
			io.WriteString(w, `{"DockerRootDir":"/nonexistent-sd-test-root","MemTotal":1073741824,"NCPU":1,"ServerVersion":"25.0.3"}`)
		case r.Method == "POST" && strings.HasPrefix(path, "images/create"):
			fe.pulls.Add(1)
			msg, _ := fe.pullMsg.Load().(string)
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"message": msg})
		case r.Method == "GET" && path == "version":
			io.WriteString(w, `{"Version":"25.0.3","ApiVersion":"1.45"}`)
		default:
			http.NotFound(w, r)
		}
	})
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: h}}
	srv.Start()
	t.Cleanup(srv.Close)
	return sock, fe
}

func readMeta(t *testing.T, data, key string) (string, bool) {
	t.Helper()
	ro, err := store.OpenReadOnly(data, store.ReadOnlyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	var v string
	err = ro.DB.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	return v, err == nil
}

// The server picks the app subnet at first start (clear of Docker's networks),
// records it in meta, and a later start with another flag keeps it.
func TestServerRecordsTheAppSubnetAtFirstStartOnly(t *testing.T) {
	sock, _ := startFakeEngine(t, `[{"Name":"bridge","IPAM":{"Config":[{"Subnet":"172.17.0.0/16"}]}},{"Name":"other","IPAM":{"Config":[{"Subnet":"10.250.0.0/24"}]}}]`)
	data := newData(t)
	_, stop := startServer(t, serverConfig{Data: data, ControlSocket: shortSock(t), DockerSocket: sock})
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if v, ok := readMeta(t, data, "app_subnet"); !ok || v != "10.250.1.0/24" {
		t.Fatalf("meta.app_subnet = %q (%v), want 10.250.1.0/24", v, ok)
	}
	id, ok := readMeta(t, data, "install_id")
	if !ok || len(id) != 32 {
		t.Fatalf("meta.install_id %q", id)
	}
	// Second start with a different flag: the recorded subnet stays, the install id too.
	_, stop = startServer(t, serverConfig{Data: data, ControlSocket: shortSock(t), DockerSocket: sock, AppSubnet: "10.99.0.0/24"})
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if v, _ := readMeta(t, data, "app_subnet"); v != "10.250.1.0/24" {
		t.Errorf("app_subnet changed to %q on a later start", v)
	}
	if again, _ := readMeta(t, data, "install_id"); again != id {
		t.Errorf("install_id changed: %q -> %q", id, again)
	}
}

func TestServerAppSubnetFlagAtFirstStart(t *testing.T) {
	sock, fe := startFakeEngine(t, `[]`)
	data := newData(t)
	_, stop := startServer(t, serverConfig{Data: data, ControlSocket: shortSock(t), DockerSocket: sock, AppSubnet: "10.77.0.0/22"})
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if v, _ := readMeta(t, data, "app_subnet"); v != "10.77.0.0/22" {
		t.Errorf("meta.app_subnet = %q", v)
	}
	_ = fe
}

// An --app-subnet that overlaps a Docker network refuses to start and saves nothing.
func TestServerRefusesAnOverlappingAppSubnetFlag(t *testing.T) {
	sock, _ := startFakeEngine(t, `[{"Name":"vpn","IPAM":{"Config":[{"Subnet":"10.77.0.0/24"}]}}]`)
	data := newData(t)
	err := runServer(context.Background(), serverConfig{Data: data, ControlSocket: shortSock(t), DockerSocket: sock, AppSubnet: "10.77.0.0/22"}, quietLog(), nil)
	if err == nil || !strings.Contains(err.Error(), "vpn") || !strings.Contains(err.Error(), "--app-subnet") {
		t.Fatalf("runServer: %v", err)
	}
	if v, ok := readMeta(t, data, "app_subnet"); ok {
		t.Errorf("a refused subnet %q was saved", v)
	}
}

// Without Docker the server still starts: the subnet is chosen later.
func TestServerStartsWithoutDockerAndRecordsNoSubnet(t *testing.T) {
	data := newData(t)
	_, stop := startServer(t, serverConfig{Data: data, ControlSocket: shortSock(t), DockerSocket: filepath.Join(t.TempDir(), "none.sock")})
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if v, ok := readMeta(t, data, "app_subnet"); ok {
		t.Errorf("a subnet %q was recorded without Docker", v)
	}
}

func TestAppSubnetFlagIsValidatedBeforeAnythingStarts(t *testing.T) {
	var buf bytes.Buffer
	for _, bad := range []string{"10.0.0.0/25", "10.0.0.0/19", "10.0.0.5/24", "fd00::/64", "nonsense", "8.8.8.0/24"} {
		if _, err := parseServerFlags([]string{"--app-subnet", bad}, &buf); err == nil || !strings.Contains(err.Error(), "--app-subnet") {
			t.Errorf("%q: %v", bad, err)
		}
		data := newData(t)
		err := runServer(context.Background(), serverConfig{Data: data, ControlSocket: shortSock(t), AppSubnet: bad}, quietLog(), nil)
		if err == nil || !strings.Contains(err.Error(), "--app-subnet") {
			t.Errorf("runServer %q: %v", bad, err)
		}
		if ents, _ := os.ReadDir(data); len(ents) != 0 {
			t.Errorf("%q: runServer touched the data directory before validating the flag", bad)
		}
	}
	c, err := parseServerFlags([]string{"--app-subnet", "10.250.16.0/20"}, &buf)
	if err != nil || c.AppSubnet != "10.250.16.0/20" {
		t.Errorf("%+v %v", c, err)
	}
}

// The local agent serves the step-3 ops; a remote agent refuses every one of them.
func TestLocalAgentServesTheStep3OpsAndARemoteAgentRefusesThem(t *testing.T) {
	sock, _ := startFakeEngine(t, `[]`)
	addrs, stop := startServer(t, serverConfig{Data: newData(t), ControlSocket: shortSock(t), DockerSocket: sock,
		AgentListen: "127.0.0.1:0", AgentSANs: []string{"127.0.0.1"}})
	defer stop()

	local := waitSession(t, addrs.hub, hub.LocalID)
	res, err := agentops.NewClient(local).ContainerList(context.Background())
	if err != nil || len(res.Containers) != 0 {
		t.Fatalf("local container_list: %+v %v", res, err)
	}
	// The agent-side half (a remote agent process serves no local-only op even if
	// handed the handlers) is tested in internal/agent: TestOpsGivenToARemoteAgentAreNotServed
	// and TestRemoteAgentProcessServesOnlyRemoteOKOps. Here the hub's refusal.
	// A refused body proves the handler itself ran: create without a valid name
	// is answered by the handler, not by "unknown op".
	_, err = local.Call(context.Background(), agent.OpContainerStart, map[string]string{"id": "short"}, nil)
	var oe *agent.OpError
	if !errors.As(err, &oe) || oe.Code != agent.CodeInvalid {
		t.Fatalf("local container_start with a short id: %v", err)
	}

	remoteCert := enrollAgent(t, addrs, "remote1")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = agent.RunClient(ctx, agent.ClientConfig{URL: "wss://" + addrs.Agent + "/agent/connect", CAFingerprint: addrs.CAFingerprint,
			Cert: remoteCert, ID: "remote1", Logs: noLogs{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	}()
	defer func() { cancel(); <-done }()
	remote := waitSession(t, addrs.hub, "remote1")
	for _, sp := range agent.Specs() {
		if sp.RemoteOK || sp.Name == agent.OpLogs {
			continue
		}
		// An enrolled session passes an enrolled-scope op to the agent, and a remote agent
		// process serves none of the local-only ones: "unknown op" from the agent is a refusal too.
		var err error
		switch { // the streaming ops have calls of their own (the volume streams of plan 0042 B7 are enrolled ops)
		case sp.EnrolledOK && sp.Data:
			err = remote.CallData(context.Background(), sp.Name, struct{}{}, func(_ *bufio.Reader, result func() (json.RawMessage, error)) error {
				_, err := result()
				return err
			})
		case sp.EnrolledOK && sp.Input:
			_, err = remote.CallInput(context.Background(), sp.Name, struct{}{}, func(io.Writer) error { return nil })
		default:
			_, err = remote.Call(context.Background(), sp.Name, struct{}{}, nil)
		}
		var oe *agent.OpError
		if !errors.Is(err, hub.ErrLocalOnly) && !errors.Is(err, hub.ErrUnknownOp) && !(errors.As(err, &oe) && oe.Code == agent.CodeInvalid) {
			t.Errorf("remote %s: %v, want it refused", sp.Name, err)
		}
	}
	if _, err := agentops.NewClient(remote).ContainerList(context.Background()); err == nil {
		t.Error("a remote agent listed containers")
	}
}

func waitSession(t *testing.T, h *hub.Hub, id string) *hub.Session {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if s, ok := h.Get(id); ok {
			select {
			case <-s.HelloDone():
				return s
			case <-time.After(50 * time.Millisecond):
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no session %q", id)
	return nil
}

// --allow-loopback-registry is off by default and reaches the policy options;
// the loopback rule itself is tested in internal/policy.
func TestAllowLoopbackRegistryFlag(t *testing.T) {
	var buf strings.Builder
	c, err := parseServerFlags(nil, &buf)
	if err != nil || c.AllowLoopbackRegistry {
		t.Fatalf("default: %+v %v", c, err)
	}
	if _, err := policy.ValidateImageRef("127.0.0.1:5000/app:1", c.policyOptions()); err == nil {
		t.Error("a loopback registry was accepted by default")
	}
	c, err = parseServerFlags([]string{"--allow-loopback-registry"}, &buf)
	if err != nil || !c.AllowLoopbackRegistry {
		t.Fatalf("flag: %+v %v", c, err)
	}
	if _, err := policy.ValidateImageRef("127.0.0.1:5000/app:1", c.policyOptions()); err != nil {
		t.Errorf("a loopback registry was refused with the flag: %v", err)
	}
	if _, err := policy.ValidateImageRef("169.254.169.254/app", c.policyOptions()); err == nil {
		t.Error("a metadata registry was accepted with the flag")
	}
}

// ---- step 7: the boot order, the reserved ports and the registry ----

func (fe *fakeEngine) sawPaths() []string {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	return append([]string(nil), fe.paths...)
}

func indexOf(list []string, want string) int {
	for i, p := range list {
		if p == want {
			return i
		}
	}
	return -1
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Boot order (plan 0004 step 7, Revision 9): the panel alone first (the server is
// ready and serving), then network_ensure with the recorded subnet (the network
// is created with the app subnet and inter-container traffic off), and the first
// resync (the reconciler's, step 10: the event stream first, then the list), which
// opens the route gate.
func TestServerBootCreatesTheAppNetworkThenOpensTheRouteGate(t *testing.T) {
	sock, fe := startFakeEngine(t, `[]`)
	data := newData(t)
	addrs, stop := startServer(t, serverConfig{Data: data, ControlSocket: shortSock(t), DockerSocket: sock, Proxy: true,
		Listen: testbinFree(t), HTTPSListen: testbinFree(t), AppSubnet: "10.77.0.0/24"})
	defer func() {
		if err := stop(); err != nil {
			t.Error(err)
		}
	}()
	waitFor(t, "the route gate", func() bool { return addrs.routes.Ready() })
	// The gate does not wait for the network (see below), and the Booter notes its state once
	// Docker's answer is back.
	waitFor(t, "the network to be noted as ok", func() bool { return addrs.booter.NetworkStatus().State == deploy.NetOK })
	id, _ := readMeta(t, data, "install_id")
	name := agentops.NetworkName(id)
	paths := fe.sawPaths()
	// Since step 10 the reconciler owns the first list and the Booter owns network_ensure;
	// neither waits for the other (a deploy ensures the network itself before it
	// allocates an address), so the order of the two is not fixed: both must happen.
	create, list, events := indexOf(paths, "POST /networks/create"), indexOf(paths, "GET /containers/json"), indexOf(paths, "GET /events")
	if create < 0 || list < 0 || events < 0 || events > list {
		t.Fatalf("network_ensure (%d), the first container list (%d) and the event stream (%d, which must be open before the list): %v", create, list, events, paths)
	}
	fe.mu.Lock()
	body := fe.created[name]
	fe.mu.Unlock()
	if !strings.Contains(body, `"Subnet":"10.77.0.0/24"`) || !strings.Contains(body, `"com.docker.network.bridge.enable_icc":"false"`) ||
		!strings.Contains(body, `"serverdock.instance":"`+id+`"`) {
		t.Errorf("the network was created as %s", body)
	}
}

// With Docker failing at start the server still runs (the panel alone) and the
// gate stays closed; a service action then opens it lazily once Docker answers,
// and reports the port as applied only after that.
func TestServerKeepsTheGateClosedUntilDockerAnswers(t *testing.T) {
	sock, fe := startFakeEngine(t, `[]`)
	fe.listFails.Store(true)
	addrs, stop := startServer(t, serverConfig{Data: newData(t), ControlSocket: shortSock(t), Proxy: true,
		Listen: testbinFree(t), HTTPSListen: testbinFree(t), DockerSocket: sock})
	defer stop()
	waitFor(t, "the boot attempt", func() bool { return indexOf(fe.sawPaths(), "GET /containers/json") >= 0 })
	if addrs.routes.Ready() {
		t.Fatal("the gate opened although the container list failed")
	}
	admin := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	_, port, _ := net.SplitHostPort(testbinFree(t))
	in := json.RawMessage(`{"project":"p","name":"web","image_ref":"nginx","container_port":80,"public_port":` + port + `}`)
	res, err := addrs.reg.Invoke(context.Background(), admin, "services.create", in, actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if out := res.Out.(deploy.ServiceChangeOut); out.Applied || out.Service.RoutesReady || !strings.Contains(out.Notice, "not applied yet") {
		t.Fatalf("reported as applied with the gate closed: %+v", out)
	}
	// Docker answers again: "Try again" (retry_port) opens the gate and applies the port.
	fe.listFails.Store(false)
	res, err = addrs.reg.Invoke(context.Background(), admin, "services.retry_port", json.RawMessage(`{"service":"p/web"}`), actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if out := res.Out.(deploy.ServiceChangeOut); !out.Applied || !out.Service.RoutesReady || !addrs.routes.Ready() {
		t.Fatalf("%+v", out)
	}
}

// One list of ServerDock's own ports feeds both the agent's proxy_apply and the
// service actions: --agent-listen, --listen and --https-listen (80 and 443 are
// refused by policy itself).
func TestReservedPortsAreOneListForTheAgentAndTheServiceActions(t *testing.T) {
	c := serverConfig{AgentListen: "127.0.0.1:7443", Listen: ":8080", HTTPSListen: "0.0.0.0:8443"}
	if got := c.reservedPorts(); len(got) != 3 || got[0] != 7443 || got[1] != 8080 || got[2] != 8443 {
		t.Errorf("%v", got)
	}
	if got := (serverConfig{Listen: "bad", HTTPSListen: ":0", AgentListen: ""}).reservedPorts(); len(got) != 0 {
		t.Errorf("%v", got)
	}

	// A named port is resolved, not dropped; one that does not resolve is refused
	// at validation, so none can be left out of the list silently.
	if got := (serverConfig{Listen: ":http", HTTPSListen: "0.0.0.0:https"}).reservedPorts(); len(got) != 2 || got[0] != 80 || got[1] != 443 {
		t.Errorf("named ports: %v", got)
	}
	for _, c := range []serverConfig{{Listen: ":nosuchservice"}, {HTTPSListen: "0.0.0.0:nosuchservice"}, {AgentListen: "127.0.0.1:nosuchservice", AgentSANs: []string{"x"}}, {Listen: "noport"}} {
		if err := c.validate(); err == nil || !strings.Contains(err.Error(), "--") {
			t.Errorf("%+v: %v", c, err)
		}
	}

	sock, _ := startFakeEngine(t, `[]`)
	agentAddr, listen, https := testbinFree(t), testbinFree(t), testbinFree(t)
	addrs, stop := startServer(t, serverConfig{Data: newData(t), ControlSocket: shortSock(t), DockerSocket: sock, Proxy: true,
		Listen: listen, HTTPSListen: https, AgentListen: agentAddr, AgentSANs: []string{"127.0.0.1"}})
	defer stop()
	local := waitSession(t, addrs.hub, hub.LocalID)
	admin := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	for what, addr := range map[string]string{"agent-listen": agentAddr, "listen": listen, "https-listen": https} {
		_, p, _ := net.SplitHostPort(addr)
		port, _ := strconv.Atoi(p)
		// The service action refuses it ...
		in := `{"project":"p","name":"` + strings.ReplaceAll(what, "-", "") + `","image_ref":"nginx","container_port":80,"public_port":` + p + `}`
		if _, err := addrs.reg.Invoke(context.Background(), admin, "services.create", json.RawMessage(in), actions.Options{}); !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("%s (%d): services.create: %v", what, port, err)
		}
		// ... and so does the agent's proxy_apply, from the same list.
		_, err := local.Call(context.Background(), agent.OpProxyApply, agentops.ApplyArgs{Routes: []agentops.Route{{Port: port, Page: agentops.PageNotRunning}}}, nil)
		var oe *agent.OpError
		if !errors.As(err, &oe) || oe.Code != agent.CodeInvalid {
			t.Errorf("%s (%d): proxy_apply: %v", what, port, err)
		}
	}
}

// The server's registry carries the step 7 actions (and the sentinel suite, run
// unchanged, covers the rest of the server).
func TestServerRegistryHasTheServiceActions(t *testing.T) {
	sock, _ := startFakeEngine(t, `[]`)
	addrs, stop := startServer(t, serverConfig{Data: newData(t), ControlSocket: shortSock(t), DockerSocket: sock})
	defer stop()
	for _, n := range []string{"projects.list", "services.list", "services.get", "services.create", "services.update", "services.set_source",
		"services.set_public_port", "services.retry_port", "system.exposure", "system.checks", "system.host", "activity.recent", "services.delete", "services.restart", "services.redeploy", "services.rollback",
		"services.env_get", "services.env_set", "services.env_reveal", "projects.links", "services.files_get", "services.files_set", "services.file_reveal", "registries.list", "registries.set", "registries.delete", "deploys.log"} {
		if _, ok := addrs.reg.Lookup(n); !ok {
			t.Errorf("%s is not registered", n)
		}
	}
	if info, _ := addrs.reg.Lookup("services.delete"); info.Risk != actions.RiskDestructive {
		t.Errorf("services.delete: %+v", info)
	}
	// This server runs with --proxy=false: a public port is refused, clearly.
	admin := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	in := json.RawMessage(`{"project":"p","name":"web","image_ref":"nginx","container_port":80,"public_port":9000}`)
	if _, err := addrs.reg.Invoke(context.Background(), admin, "services.create", in, actions.Options{}); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "embedded proxy is off") {
		t.Errorf("public port with the proxy off: %v", err)
	}
}

func TestPanelAddrsReturnsTheBoundAddressOrEveryInterface(t *testing.T) {
	if got := panelAddrs(func() string { return "203.0.113.5:443" })(); len(got) != 1 || got[0].String() != "203.0.113.5" {
		t.Errorf("%v", got)
	}
	if got := panelAddrs(func() string { return ":443" })(); len(got) == 0 {
		t.Error("no interface addresses for a panel on every interface")
	}
	lo := false
	for _, a := range panelAddrs(func() string { return "0.0.0.0:443" })() {
		lo = lo || a.IsLoopback()
	}
	if !lo {
		t.Error("loopback is missing: an SSH tunnel reaches the panel there")
	}
}

// recordingApplier is the proxy_apply side of TestSubnetRecordedAfterBoot.
type recordingApplier struct {
	mu  sync.Mutex
	got [][]proxy.AppRoute
}

func (r *recordingApplier) Apply(_ context.Context, routes []proxy.AppRoute, _ bool) ([]int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, routes)
	return nil, nil
}

// meta.app_subnet is recorded lazily, after the agent starts: before it exists an
// upstream route is refused and static pages apply; after deploy.AppNet records
// it, with no restart, the same upstream applies (the getter reads on each call).
func TestSubnetRecordedAfterBoot(t *testing.T) {
	sock, fe := startFakeEngine(t, `[]`)
	fe.netsFail.Store(true) // Docker "down" for the subnet choice
	ctx := context.Background()
	st, err := store.Open(ctx, newData(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	docker := dockerapi.New(sock)
	defer docker.Close()
	instance := strings.Repeat("ab", 16)
	an, err := recordAppSubnet(ctx, st, docker, instance, "", quietLog())
	if err != nil {
		t.Fatal(err)
	}
	app := &recordingApplier{}
	ops, err := agentops.Handlers(agentops.Deps{Docker: docker, Instance: instance, CheckCreate: policy.CheckCreateAgent,
		Proxy: app, AppSubnet: an.Recorded, Log: quietLog()})
	if err != nil {
		t.Fatal(err)
	}
	apply := func(routes ...agentops.Route) error {
		raw, _ := json.Marshal(agentops.ApplyArgs{Routes: routes})
		_, err := ops[agent.OpProxyApply](ctx, raw, nil)
		return err
	}
	// Before the subnet is recorded any upstream address is refused, whatever it is.
	up := agentops.Route{Port: 9000, Upstream: "10.250.0.2:8080"}
	page := agentops.Route{Port: 9001, Page: agentops.PageMaintenance}
	if err := apply(up); !agentops.IsCode(err, agent.CodeNotFound) {
		t.Fatalf("an upstream before the subnet is recorded: %v", err)
	}
	if err := apply(page); err != nil {
		t.Fatalf("a static page before the subnet is recorded: %v", err)
	}
	if len(app.got) != 1 {
		t.Fatalf("%d applies reached the proxy, want only the static page", len(app.got))
	}
	// Docker answers again; the first Subnet call records it. No restart.
	fe.netsFail.Store(false)
	if _, err := an.Subnet(ctx); err != nil {
		t.Fatal(err)
	}
	// The choice avoids the host's own interfaces and routes, so which /24 it picks depends
	// on the machine (a Docker bridge or VPN in 10.250.0.0/16 moves it): read it back.
	v, _ := an.Recorded(ctx)
	pfx, err := netip.ParsePrefix(v)
	if err != nil || pfx.Bits() != 24 {
		t.Fatalf("recorded %q: %v", v, err)
	}
	b := pfx.Addr().As4()
	at := func(n byte) string { return netip.AddrFrom4([4]byte{b[0], b[1], b[2], n}).String() }
	up = agentops.Route{Port: 9000, Upstream: at(2) + ":8080"}
	if err := apply(up, page); err != nil {
		t.Fatalf("the same upstream after the subnet is recorded: %v", err)
	}
	if len(app.got) != 2 {
		t.Fatalf("%d applies reached the proxy", len(app.got))
	}
	// And the recorded range, not Docker, bounds it.
	if err := apply(agentops.Route{Port: 9000, Upstream: at(1) + ":80"}); !agentops.IsCode(err, agent.CodePolicy) {
		t.Fatalf("the gateway: %v", err)
	}
}

// A damaged or edited meta.app_subnet row never widens what an upstream may be:
// Recorded applies the --app-subnet rule, and proxy_apply then refuses every
// upstream ("could not be read") while static pages still apply.
func TestProxyApplyRefusesAMalformedOrOutOfPolicyRecordedSubnet(t *testing.T) {
	sock, _ := startFakeEngine(t, `[]`)
	ctx := context.Background()
	st, err := store.Open(ctx, newData(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	docker := dockerapi.New(sock)
	defer docker.Close()
	instance := strings.Repeat("cd", 16)
	an, err := deploy.NewAppNet(deploy.AppNetOptions{Store: st, Instance: instance, Docker: docker, Log: quietLog()})
	if err != nil {
		t.Fatal(err)
	}
	app := &recordingApplier{}
	ops, err := agentops.Handlers(agentops.Deps{Docker: docker, Instance: instance, CheckCreate: policy.CheckCreateAgent,
		Proxy: app, AppSubnet: an.Recorded, Log: quietLog()})
	if err != nil {
		t.Fatal(err)
	}
	apply := func(routes ...agentops.Route) error {
		raw, _ := json.Marshal(agentops.ApplyArgs{Routes: routes})
		_, err := ops[agent.OpProxyApply](ctx, raw, nil)
		return err
	}
	for _, bad := range []struct{ row, up string }{
		{"127.0.0.0/24", "127.0.0.2:80"}, {"172.17.0.0/16", "172.17.0.2:80"}, {"8.8.8.0/24", "8.8.8.8:80"},
		{"10.250.0.0/25", "10.250.0.2:80"}, {"10.250.0.5/24", "10.250.0.9:80"}, {"garbage", "10.250.0.2:80"}, {" 10.250.0.0/24", "10.250.0.2:80"},
	} {
		if _, err := st.W.ExecContext(ctx, `INSERT OR REPLACE INTO meta(key, value) VALUES ('app_subnet', ?)`, bad.row); err != nil {
			t.Fatal(err)
		}
		if err := apply(agentops.Route{Port: 9000, Upstream: bad.up}); !agentops.IsCode(err, agent.CodeConflict) {
			t.Errorf("row %q: %v, want the conflict refusal", bad.row, err)
		}
		if err := apply(agentops.Route{Port: 9001, Page: agentops.PageMaintenance}); err != nil {
			t.Errorf("row %q: a static page: %v", bad.row, err)
		}
	}
	if n := len(app.got); n != 7 { // only the static pages reached the proxy
		t.Fatalf("%d applies reached the proxy, want 7 (the static pages)", n)
	}
	if _, err := st.W.ExecContext(ctx, `INSERT OR REPLACE INTO meta(key, value) VALUES ('app_subnet', '10.250.0.0/24')`); err != nil {
		t.Fatal(err)
	}
	if err := apply(agentops.Route{Port: 9000, Upstream: "10.250.0.2:80"}); err != nil {
		t.Fatalf("a valid row: %v", err)
	}
}

// Bind mounts are off until a bind root exists (step 8), but the hook the agent
// runs is the policy's: it refuses every source, with its own reason.
func TestBindSourceCheckIsPluggedAndRefusesWithoutRoots(t *testing.T) {
	sock, _ := startFakeEngine(t, `[]`)
	docker := dockerapi.New(sock)
	defer docker.Close()
	data := t.TempDir()
	rules, err := policy.NewBindRules(bindConfigFor(nil, data, sock, "", "", docker))
	if err != nil || rules.On() {
		t.Fatalf("rules: %v %v", rules, err)
	}
	check := rules.Checker()
	for _, p := range []string{"/srv/data", data, "/", t.TempDir()} {
		err := check(p)
		if err == nil || !strings.Contains(err.Error(), "no bind root") {
			t.Errorf("%q: %v", p, err)
		}
	}
	// A root is judged when the rules are built: DATA itself and a directory other
	// users can write to are refused (the rules are in internal/policy).
	if _, err := policy.NewBindRules(bindConfigFor([]string{data}, data, sock, "", "", docker)); err == nil {
		t.Error("DATA accepted as a bind root")
	}
	open := t.TempDir()
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := policy.NewBindRules(bindConfigFor([]string{open}, data, sock, "", "", docker)); err == nil {
		t.Error("a world-writable bind root accepted")
	}
}

// The real configuration passes the roots and BOTH sockets into the bind rules, so
// the refusal of a socket directory (step 4) cannot be dropped by a wiring change.
func TestBindConfigCarriesTheRootsAndBothSockets(t *testing.T) {
	sock, _ := startFakeEngine(t, `[]`)
	docker := dockerapi.New(sock)
	defer docker.Close()
	cfg := serverConfig{Data: "/var/lib/sd", DockerSocket: sock, ControlSocket: "/run/sd/cp/c.sock", DebugSocket: "/run/sd/dbg/d.sock", BindRoots: []string{"/srv/a", "/srv/b"}}
	bc := bindConfig(cfg, docker)
	if bc.ControlSocket != cfg.ControlSocket || bc.DebugSocket != cfg.DebugSocket || bc.DockerSocket != sock || bc.Data != cfg.Data ||
		len(bc.Roots) != 2 || bc.Roots[0] != "/srv/a" || bc.Roots[1] != "/srv/b" || bc.DockerRootDir == nil {
		t.Fatalf("the bind config does not carry the server's configuration: %+v", bc)
	}
	// And in a real start: a root that holds the control socket's, or the debug
	// socket's, directory refuses the start.
	for name, mod := range map[string]func(c *serverConfig, dir string){
		"control socket": func(c *serverConfig, dir string) { c.ControlSocket = filepath.Join(dir, "cp", "c.sock") },
		"debug socket":   func(c *serverConfig, dir string) { c.DebugSocket = filepath.Join(dir, "dbg", "d.sock") },
	} {
		dir := sockDir(t)
		c := serverConfig{Data: newData(t), ControlSocket: shortSock(t), DockerSocket: sock, BindRoots: []string{dir}}
		mod(&c, dir)
		if err := os.MkdirAll(filepath.Join(dir, "cp"), 0o700); err != nil {
			t.Fatal(err)
		}
		err := runServer(context.Background(), c, quietLog(), func(serverAddrs) { t.Error("the server started with a root that holds a socket directory") })
		if err == nil || !strings.Contains(err.Error(), "bind root") {
			t.Errorf("%s: the start was not refused for the bind root: %v", name, err)
		}
	}
}

func TestBindRootFlagIsRepeatableAndAbsolute(t *testing.T) {
	c, err := parseServerFlags([]string{"--bind-root", "/srv/a", "--bind-root", "/srv/b"}, io.Discard)
	if err != nil || len(c.BindRoots) != 2 || c.BindRoots[0] != "/srv/a" || c.BindRoots[1] != "/srv/b" {
		t.Fatalf("%v %v", c.BindRoots, err)
	}
	if c, err = parseServerFlags(nil, io.Discard); err != nil || len(c.BindRoots) != 0 {
		t.Errorf("default: %v %v", c.BindRoots, err)
	}
	for _, bad := range []string{"srv/a", "", "./a"} {
		if _, err := parseServerFlags([]string{"--bind-root", bad}, io.Discard); err == nil {
			t.Errorf("--bind-root %q accepted", bad)
		}
	}
}

const mountinfoForWarnings = `28 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
41 28 8:2 / /srv/safe rw,nosuid,nodev,relatime shared:20 - ext4 /dev/sda2 rw
42 28 8:3 / /srv/nodev rw,nosuid,relatime shared:21 - ext4 /dev/sda3 rw
`

// A bind root must be on a nosuid,nodev mount, or the start says so; a group with
// other members is warned about too. Warnings, not refusals.
func TestBindRootMustBeNosuidNodevOrWarns(t *testing.T) {
	mi := func() io.Reader { return strings.NewReader(mountinfoForWarnings) }
	grp := func() io.Reader { return strings.NewReader("serverdock:x:1000:serverdock\nstaff:x:50:alice\n") }
	if w := bindRootWarnings([]string{"/srv/safe/bind"}, mi(), grp(), 1000, "serverdock", false); len(w) != 0 {
		t.Errorf("a nosuid,nodev root with a private group warned: %v", w)
	}
	w := bindRootWarnings([]string{"/srv/nodev/x", "/home/bind", "/srv/safe/y"}, mi(), grp(), 1000, "serverdock", false)
	if len(w) != 2 || !strings.Contains(w[0], "/srv/nodev/x") || !strings.Contains(w[0], "nodev") || strings.Contains(w[0], "nosuid and") ||
		!strings.Contains(w[1], "/home/bind") || !strings.Contains(w[1], "nosuid and nodev") {
		t.Errorf("warnings: %q", w)
	}
	// Another member in ServerDock's group is warned about; ServerDock's own name is not.
	w = bindRootWarnings([]string{"/srv/safe/bind"}, mi(), strings.NewReader("serverdock:x:1000:serverdock,mallory\n"), 1000, "serverdock", false)
	if len(w) != 1 || !strings.Contains(w[0], "mallory") || strings.Contains(w[0], "serverdock,") {
		t.Errorf("group warning: %q", w)
	}
	// What cannot be read is a warning, never a silent pass.
	w = bindRootWarnings([]string{"/srv/safe/bind"}, nil, nil, 1000, "serverdock", false)
	if len(w) != 2 || !strings.Contains(w[0], "mount table") || !strings.Contains(w[1], "group file") {
		t.Errorf("unreadable files: %q", w)
	}
	// With no roots, or running as group 0, there is nothing to say.
	if w := bindRootWarnings(nil, mi(), grp(), 1000, "x", false); len(w) != 0 {
		t.Errorf("no roots: %v", w)
	}
	// Running as group 0 has no "other members of our group" to say; root's group having
	// members other than root is said (the rules trust group 0 like root).
	w = bindRootWarnings([]string{"/srv/safe/bind"}, mi(), strings.NewReader("root:x:0:root,mallory\n"), 0, "x", false)
	if len(w) != 1 || !strings.Contains(w[0], "gid 0") || !strings.Contains(w[0], "mallory") || !strings.Contains(w[0], "(mallory)") {
		t.Errorf("group 0: %v", w)
	}
	if w := bindRootWarnings([]string{"/srv/safe/bind"}, mi(), strings.NewReader("root:x:0:root\nserverdock:x:1000:\n"), 1000, "serverdock", false); len(w) != 0 {
		t.Errorf("a clean root group warned: %v", w)
	}
}

// The env and registry actions are registered with the plan's permissions, and the
// redactor is wired: a deploy log kept before a secret was known to the log's writer
// is still shown without it, a service created with variables has them sealed in one
// transaction, and a read of the log is audited.
func TestServerRegistersEnvAndRegistryActionsAndWiresTheRedactor(t *testing.T) {
	sock, _ := startFakeEngine(t, `[]`)
	data := newData(t)
	addrs, stop := startServer(t, serverConfig{Data: data, ControlSocket: shortSock(t), DockerSocket: sock})
	defer stop()
	want := map[string]struct {
		risk      actions.Risk
		scope     actions.Scope
		sensitive bool
		auditRead bool
	}{
		"services.env_get":     {actions.RiskRead, actions.ScopeWrite, false, false},
		"projects.links":       {actions.RiskRead, actions.ScopeWrite, false, false},
		"services.env_set":     {actions.RiskMutate, actions.ScopeAdmin, false, false},
		"services.env_reveal":  {actions.RiskRead, actions.ScopeAdmin, true, false},
		"services.files_get":   {actions.RiskRead, actions.ScopeWrite, false, false},
		"services.files_set":   {actions.RiskMutate, actions.ScopeAdmin, false, false},
		"services.file_reveal": {actions.RiskRead, actions.ScopeAdmin, true, false},
		"registries.list":      {actions.RiskRead, actions.ScopeWrite, false, false},
		"registries.set":       {actions.RiskMutate, actions.ScopeAdmin, false, false},
		"registries.delete":    {actions.RiskMutate, actions.ScopeAdmin, false, false},
		"deploys.log":          {actions.RiskRead, actions.ScopeWrite, false, true},
	}
	for name, w := range want {
		info, ok := addrs.reg.Lookup(name)
		if !ok || info.Risk != w.risk || info.Scope != w.scope || info.Sensitive != w.sensitive || info.AuditRead != w.auditRead {
			t.Errorf("%s: %+v (registered %v)", name, info, ok)
		}
	}
	admin := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	call := func(a actions.Actor, name string, in any) (actions.Result, error) {
		raw, _ := json.Marshal(in)
		return addrs.reg.Invoke(context.Background(), a, name, raw, actions.Options{})
	}
	const secret = "WIRING-SECRET-value-4242"
	if _, err := call(admin, "services.create", map[string]any{"project": "p", "name": "web", "image_ref": "nginx:1",
		"env": []map[string]any{{"name": "TOKEN", "value": secret, "secret": true}}}); err != nil {
		t.Fatal(err)
	}
	res, err := call(actions.TokenActor("1", actions.RoleAdmin, actions.ScopeWrite), "services.env_get", map[string]any{"service": "p/web"})
	if err != nil || bytes.Contains(mustJSON(t, res.Out), []byte(secret)) {
		t.Fatalf("env_get: %v %s", err, mustJSON(t, res.Out))
	}
	// A deploy and a kept log that holds the secret in clear (as one written by an older
	// build would): the read redacts it, so the hook is the server's own.
	var svc int64
	if err := addrs.db.R.QueryRow(`SELECT id FROM services WHERE name = 'web'`).Scan(&svc); err != nil {
		t.Fatal(err)
	}
	snap, _ := deploy.Snapshot{V: 1, ImageRef: "nginx:1", ContainerPort: 80, Health: deploy.SnapHealth{Kind: "tcp", TimeoutS: 5, Passes: 1}, Strategy: "blue_green", DrainS: 10}.Marshal()
	var vid int64
	addrs.db.R.QueryRow(`SELECT env_version_id FROM services WHERE id = ?`, svc).Scan(&vid)
	if _, err := addrs.db.W.Exec(`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (1, ?, 1, 'deploy', ?, 'failed', 'user', '1', 'x')`, svc, string(snap)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(data, "deploy-logs", strconv.FormatInt(svc, 10))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte("boot\nTOKEN=" + secret + "\nready\n"))
	zw.Close()
	if err := os.WriteFile(filepath.Join(dir, "1.log.gz"), gz.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err = call(actions.TokenActor("1", actions.RoleAdmin, actions.ScopeWrite), "deploys.log", map[string]any{"service": "p/web", "number": 1})
	if err != nil {
		t.Fatal(err)
	}
	out := res.Out.(deploy.DeploysLogOut)
	if !out.Kept || strings.Contains(out.Text, secret) || !strings.Contains(out.Text, "[redacted]") || !strings.Contains(out.Text, "ready") {
		t.Errorf("deploys.log: %+v", out)
	}
	if !res.Audited {
		t.Error("the log read was not audited")
	}
	_ = vid
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The redaction and the registry hooks are the server's own: deleting one from the
// wiring must fail this test. A real deploy through the real server whose pull is refused
// with the app's secret in Docker's message ends with "[redacted]" in the deploy's reason
// and in jobs.error; and an image on an unknown host that is a private address is refused
// by the registry check, with a policy failure and no request to Docker.
func TestServerRedactsAndChecksRegistriesInARealDeploy(t *testing.T) {
	const secret = "WIRED-SECRET-token-31337"
	sock, fe := startFakeEngine(t, `[]`)
	addrs, stop := startServer(t, serverConfig{Data: newData(t), ControlSocket: shortSock(t), DockerSocket: sock, Proxy: true,
		Listen: testbinFree(t), HTTPSListen: testbinFree(t), AppSubnet: "10.78.0.0/24"})
	defer stop()
	waitFor(t, "the boot", func() bool { return indexOf(fe.sawPaths(), "GET /containers/json") >= 0 })
	if err := addrs.booter.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	seedSession(t, addrs, "sess-w")
	// A job runs as its user again at run time: the user needs a password and a confirmed authenticator.
	if _, err := addrs.db.W.Exec(`UPDATE users SET password_hash = 'x', totp_confirmed_at = 1, password_changed_at = 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	call := func(name string, in any) (actions.Result, error) {
		raw, _ := json.Marshal(in)
		return addrs.reg.Invoke(context.Background(), sessionActor("sess-w"), name, raw, actions.Options{})
	}
	if _, err := call("services.create", map[string]any{"project": "p", "name": "web", "image_ref": "nginx:1",
		"env": []map[string]any{{"name": "TOKEN", "value": secret, "secret": true}}}); err != nil {
		t.Fatal(err)
	}
	fe.pullMsg.Store("unauthorized: authentication required, token " + secret + " was refused")
	res, err := call("services.deploy", map[string]any{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	job := res.Out.(deploy.DeployOut).Job
	waitFor(t, "the deploy to end", func() bool { s := jobState(t, addrs, job); return s == jobs.StateFailed || s == jobs.StateSucceeded })
	var reason, code, jerr string
	if err := addrs.db.R.QueryRow(`SELECT COALESCE(d.reason, ''), COALESCE(d.reason_code, ''), COALESCE(j.error, '') FROM deploys d JOIN jobs j ON j.id = d.job_id WHERE j.id = ?`, job).Scan(&reason, &code, &jerr); err != nil {
		t.Fatal(err)
	}
	if code != "pull_failed" || fe.pulls.Load() != 1 {
		t.Fatalf("the deploy did not fail the way the test needs: %q %q (%d pulls)", code, reason, fe.pulls.Load())
	}
	for what, text := range map[string]string{"the reason": reason, "jobs.error": jerr} {
		if strings.Contains(text, secret) || strings.Contains(text, "WIRED-SECRET") || !strings.Contains(text, "[redacted]") {
			t.Errorf("%s is not redacted: %q", what, text)
		}
	}
	// An unknown registry on a private address: refused before any request to Docker.
	res, err = call("services.create", map[string]any{"project": "p", "name": "lan", "image_ref": "10.9.9.9:5000/app:1", "deploy": true})
	if err != nil {
		t.Fatal(err)
	}
	job = res.Out.(deploy.ServiceChangeOut).Deploy.Job
	waitFor(t, "the second deploy to end", func() bool { s := jobState(t, addrs, job); return s == jobs.StateFailed || s == jobs.StateSucceeded })
	if err := addrs.db.R.QueryRow(`SELECT COALESCE(d.reason, ''), COALESCE(d.reason_code, '') FROM deploys d WHERE d.job_id = ?`, job).Scan(&reason, &code); err != nil {
		t.Fatal(err)
	}
	if code != "policy" || !strings.Contains(reason, "allow_private") || fe.pulls.Load() != 1 {
		t.Errorf("the private registry: %q %q (%d pulls)", code, reason, fe.pulls.Load())
	}
}

// --project-pool is validated at start (a /16 to /25 in private space); the default is
// empty (the first free /25 of 10.250.0.0/16).
func TestProjectPoolFlagIsValidated(t *testing.T) {
	c, err := parseServerFlags([]string{"--project-pool", "10.99.0.0/16"}, io.Discard)
	if err != nil || c.ProjectPool != "10.99.0.0/16" {
		t.Fatalf("%q %v", c.ProjectPool, err)
	}
	if c, err = parseServerFlags(nil, io.Discard); err != nil || c.ProjectPool != "" {
		t.Errorf("default: %q %v", c.ProjectPool, err)
	}
	for _, bad := range []string{"10.99.0.0/8", "10.99.0.0/26", "8.8.0.0/16", "nonsense", "10.99.0.1/16"} {
		if _, err := parseServerFlags([]string{"--project-pool", bad}, io.Discard); err == nil {
			t.Errorf("--project-pool %q accepted", bad)
		}
	}
}

// The server registers the orphan-network action for the reconciler only: it is in the
// registry (the system invoker runs it), console-only, listed with its reason, and REST
// has no route for it.
func TestServerRegistersTheOrphanNetworkActionForTheSystemOnly(t *testing.T) {
	sock, _ := startFakeEngine(t, `[]`)
	addrs, stop := startServer(t, serverConfig{Data: newData(t), ControlSocket: shortSock(t), DockerSocket: sock})
	defer stop()
	info, ok := addrs.reg.Lookup(deploy.ActionRemoveNetwork)
	if !ok || !info.ConsoleOnly || info.System == "" || info.Risk != actions.RiskDestructive {
		t.Fatalf("%+v %v", info, ok)
	}
	for _, a := range []actions.Actor{actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour)), actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin), actions.MCPActor("1", actions.RoleAdmin)} {
		if _, err := addrs.reg.Invoke(context.Background(), a, deploy.ActionRemoveNetwork, []byte(`{"project":5}`), actions.Options{Confirm: "project:5"}); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%v: %v", a, err)
		}
	}
}
