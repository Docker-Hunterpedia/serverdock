package deploy

import (
	"context"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

// poolingProxy sends the routes to the real proxy of this process.
type poolingProxy struct{ ap *proxy.Applier }

func (p poolingProxy) ProxyApply(ctx context.Context, routes []agentops.Route, retry bool) (agentops.ApplyResult, error) {
	return p.ProxyApplyArgs(ctx, agentops.ApplyArgs{Routes: routes, RetryFailed: retry})
}

func (p poolingProxy) ProxyApplyArgs(ctx context.Context, a agentops.ApplyArgs) (agentops.ApplyResult, error) {
	var out []proxy.AppRoute
	for _, r := range a.Routes {
		route := proxy.AppRoute{Port: r.Port, Upstream: r.Upstream}
		if r.Upstream == "" {
			route.Static = proxy.NotRunning()
		}
		if r.Pool != nil {
			route.Pool = a.Pools[*r.Pool]
		}
		out = append(out, route)
	}
	failed, err := p.ap.Apply(ctx, out, a.RetryFailed)
	return agentops.ApplyResult{FailedPorts: failed}, err
}

// lowPort is a free port outside the kernel's range for outgoing connections, so nothing takes
// it between here and its use.
func lowPort(t *testing.T, hosts ...string) int {
	t.Helper()
next:
	for range 2000 {
		p := 20000 + rand.IntN(12768)
		for _, h := range hosts {
			ln, err := net.Listen("tcp", net.JoinHostPort(h, strconv.Itoa(p)))
			if err != nil {
				continue next
			}
			_ = ln.Close()
		}
		return p
	}
	t.Fatal("no free port")
	return 0
}

// copyServer is one copy of the app, which can be restarted: it closes, is gone for a while and
// listens again.
type copyServer struct {
	t    *testing.T
	addr string
	mu   sync.Mutex
	srv  *http.Server
}

func (c *copyServer) start() {
	ln, err := net.Listen("tcp", c.addr)
	if err != nil {
		c.t.Error(err)
		return
	}
	s := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, c.addr) })}
	c.mu.Lock()
	c.srv = s
	c.mu.Unlock()
	go func() { _ = s.Serve(ln) }()
}

func (c *copyServer) stop() {
	c.mu.Lock()
	s := c.srv
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = s.Shutdown(ctx)
}

// liveCopies is a live version with a web copy at each address, whose app listens on port.
func (g *rrig) liveCopies(hosts []string, port int) int64 {
	g.t.Helper()
	raw, err := Snapshot{ImageRef: "nginx:1", ContainerPort: port, Strategy: jobs.StrategyBlueGreen, DrainS: 10, StopGraceS: 10, Replicas: len(hosts),
		Health: SnapHealth{Kind: "running", TimeoutS: 30, Passes: 1}}.Marshal()
	if err != nil {
		g.t.Fatal(err)
	}
	d := addDeployWithSnap(g.t, g.st, g.svc, 1, "succeeded", hosts[0], string(raw))
	mustExec(g.t, g.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, g.svc)
	for i, ip := range hosts {
		mustExec(g.t, g.st, `INSERT INTO deploy_instances(deploy_id, k, process, replica, ip, live) VALUES (?, ?, '', ?, ?, 0)`, d, i+1, i+1, ip)
		id := strings.Repeat(string(rune('a'+i)), 8) + strings.Repeat("0", 56)
		g.ops.mu.Lock()
		g.ops.cs[id] = &fcont{id: id, name: instanceContainerName("p", "web", d, 1, i+1), ip: ip, image: testImageID, running: true, labels: map[string]string{
			agentops.LabelProject: "1", agentops.LabelService: strconv.FormatInt(g.svc, 10), agentops.LabelDeploy: strconv.FormatInt(d, 10), agentops.LabelAttempt: "1"}}
		g.ops.mu.Unlock()
		g.routes.Track(Container{ID: id, Service: g.svc, Deploy: d, State: StateRunning, IP: ip})
	}
	return d
}

// A restart of an app with several copies loses no request: each copy is taken out of the pool
// and drained before it is restarted, and put back after its check.
func TestARestartOfCopiesLosesNoRequest(t *testing.T) {
	g := newRRig(t, func(c *RunnerConfig) { c.DrainUnit = 10 * time.Millisecond })
	public := lowPort(t, "")
	dir := t.TempDir()
	leaf, err := pki.EnsurePanelLeaf(pki.PanelOptions{Dir: filepath.Join(dir, "pki")})
	if err != nil {
		t.Fatal(err)
	}
	ap := proxy.NewApplier(proxy.Config{DataDir: dir, Listen: "127.0.0.1:" + strconv.Itoa(lowPort(t, "127.0.0.1")),
		Upstream: "127.0.0.1:9",
		Panel:    &proxy.Panel{Listen: "127.0.0.1:" + strconv.Itoa(lowPort(t, "127.0.0.1")), CertFile: leaf.CertFile}})
	if err = ap.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ap.Stop() })
	g.routes.px = poolingProxy{ap}
	g.start(false)
	g.services()

	hosts := []string{"127.0.0.2", "127.0.0.3", "127.0.0.4"}
	port := lowPort(t, hosts...)
	d := g.liveCopies(hosts, port)
	mustExec(t, g.st, `UPDATE services SET public_port = ? WHERE id = ?`, public, g.svc)

	copies := map[string]*copyServer{}
	for _, h := range hosts {
		c := &copyServer{t: t, addr: net.JoinHostPort(h, strconv.Itoa(port))}
		c.start()
		t.Cleanup(c.stop)
		copies[h] = c
	}
	g.ops.restartFn = func(c *fcont, _ int) error {
		s := copies[c.ip]
		s.stop()
		time.Sleep(200 * time.Millisecond)
		s.start()
		return nil
	}
	if err := g.routes.ApplyRoutes(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	url := "http://127.0.0.1:" + strconv.Itoa(public) + "/"
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}
	var lost, served atomic.Int64
	done := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				resp, err := client.Get(url)
				if err != nil {
					lost.Add(1)
					continue
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					lost.Add(1)
				} else {
					served.Add(1)
				}
				time.Sleep(2 * time.Millisecond)
			}
		})
	}
	time.Sleep(100 * time.Millisecond)
	job := g.restartJob()
	state := g.wait(job)
	time.Sleep(100 * time.Millisecond)
	close(done)
	wg.Wait()
	if state != jobs.StateSucceeded {
		t.Fatal(state, g.jobError(job), d)
	}
	if lost.Load() != 0 || served.Load() < 50 {
		t.Fatalf("%d requests lost, %d served", lost.Load(), served.Load())
	}
	// Every copy is back in the pool.
	seen := map[string]bool{}
	for range 9 {
		resp, err := client.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		seen[strings.TrimSpace(string(b))] = true
	}
	if len(seen) != 3 {
		t.Error("asked after the restart:", seen)
	}
}
