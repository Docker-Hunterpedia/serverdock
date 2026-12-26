//go:build integration

package adopt

// Real Docker (plan 0044, D3): the whole job over a proxy that records every request, and the
// crash table's rows 1 to 6 as kills of the process that runs it. Everything made here is named
// sd-44d- and removed again.

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const runInstance = "44d10000000000000000000000000000"

// Random names, so that two runs on one Docker do not meet. The processes that are killed
// get the same ones through the environment.
var runProject, runData = func() (string, string) {
	p := os.Getenv("SD_ADOPT_PROJECT")
	if p == "" {
		p = "sd-44d-k-" + strings.ToLower(rand.Text()[:8])
		_ = os.Setenv("SD_ADOPT_PROJECT", p)
	}
	return p, p + "-data"
}()

// proxy stands between the agent and Docker, and writes down what was asked.
type proxy struct {
	mu   sync.Mutex
	seen []string
	// hook may answer a request itself; true: it did.
	hook func(w http.ResponseWriter, r *http.Request, forward http.Handler) bool
	sock string
}

var apiPrefix = regexp.MustCompile(`^/v[0-9.]+`)

func newProxy(t *testing.T) *proxy {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sd44p")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	p := &proxy{sock: filepath.Join(dir, "d.sock")}
	forward := &httputil.ReverseProxy{
		Director: func(r *http.Request) { r.URL.Scheme, r.URL.Host = "http", "docker" },
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", "/var/run/docker.sock")
		}},
		FlushInterval: -1,
		ErrorLog:      slog.NewLogLogger(slog.DiscardHandler, slog.LevelError),
	}
	l, err := net.Listen("unix", p.sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.seen = append(p.seen, r.Method+" "+apiPrefix.ReplaceAllString(r.URL.Path, ""))
		hook := p.hook
		p.mu.Unlock()
		if hook == nil || !hook(w, r, forward) {
			forward.ServeHTTP(w, r)
		}
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return p
}

// realAgent is an agent, as it is just after it started, that talks to Docker through sock.
func realAgent(t *testing.T, sock string) *agentops.Client {
	t.Helper()
	d := dockerapi.New(sock)
	t.Cleanup(d.Close)
	rules, err := policy.NewBindRules(policy.BindConfig{DockerSocket: "/var/run/docker.sock", DockerRootDir: func() string {
		dir, _ := d.DataRoot(context.Background())
		return dir
	}})
	if err != nil {
		t.Fatal(err)
	}
	table, err := agentops.Handlers(agentops.Deps{Docker: d, Instance: runInstance, CheckCreate: policy.CheckCreateAgent, PanelOps: agentops.PanelOps,
		AllowLoopbackRegistry: true, AdoptFolder: rules.Copyable, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	for k, h := range agentops.AdoptHandlers(agentops.AdoptDeps{Docker: d, Folder: rules.Copyable}) {
		table[k] = h
	}
	return agentops.NewClient(inProcess(table))
}

// runner is the adoption over a real agent that talks to Docker through sock.
func runner(t *testing.T, st *store.Store, sock, data string) (*actions.Registry, *Runner, *jobs.Store) {
	t.Helper()
	ops := realAgent(t, sock)
	al, err := audit.New(st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, slog.New(slog.DiscardHandler))
	queue := jobs.NewStore(st, nil)
	deps := Deps{DB: st, Ops: ops, Policy: policy.Options{AllowLoopbackRegistry: true},
		Auth: func(context.Context, string) (string, bool, error) { return "", true, nil },
		Free: func(context.Context) (uint64, error) { return 1 << 40, nil },
		Box:  box, Jobs: queue, Refresh: sameActor{}, Instance: runInstance, Data: data}
	Register(reg, deps)
	x := RegisterStart(reg, deps)
	x.settle = 2 * time.Second // the shipped ten: TestIntegrationAdoptEndToEnd
	x.SetInvoker(reg.SystemInvoker())
	x.SetApps(noDeploys{})
	return reg, x, queue
}

// noDeploys ends the job after the copy: the deploys are proven with the runner's own tests,
// and here nothing new ever starts.
type noDeploys struct{}

func (noDeploys) QueueStep(context.Context, actions.Actor, int64, string, string, string) (int64, error) {
	return 0, ErrNotBuilt
}
func (noDeploys) Clear(context.Context, []int64, func(string, string, error), func() error) ([]string, error) {
	return nil, nil
}
func (noDeploys) Runs(context.Context, int64) (bool, error) { return false, nil }
func (noDeploys) Resync(int64)                              {}

// TestAdoptKillChild runs the queued job in a process of its own, for the parent to kill.
func TestAdoptKillChild(t *testing.T) {
	data, sock := os.Getenv("SD_ADOPT_DATA"), os.Getenv("SD_ADOPT_SOCK")
	if data == "" {
		t.Skip("only as a child of the kill test")
	}
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	_, x, queue := runner(t, st, sock, data)
	j, ok, err := queue.Pick(context.Background(), "child")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	t.Log(x.Run(context.Background(), j))
}

// oldApp is two containers as Compose would make them, with data in a volume, a folder and a
// single file.
type oldApp struct {
	t            *testing.T
	web, db      string
	folder, conf string
	image        string
}

func (a *oldApp) remove() {
	for _, args := range [][]string{
		{"ps", "-aq", "--filter", "label=com.docker.compose.project=" + runProject},
		{"ps", "-aq", "--filter", "label=" + agentops.LabelInstance + "=" + runInstance},
	} {
		out, _ := exec.Command("docker", args...).Output()
		for _, id := range strings.Fields(string(out)) {
			_ = exec.Command("docker", "rm", "-f", "-v", id).Run()
		}
	}
	out, _ := exec.Command("docker", "volume", "ls", "-q", "--filter", "label="+agentops.LabelInstance+"="+runInstance).Output()
	for _, v := range append(strings.Fields(string(out)), runData) {
		_ = exec.Command("docker", "volume", "rm", v).Run()
	}
}

func newOldApp(t *testing.T, image string) *oldApp {
	t.Helper()
	var base string
	for _, parent := range []string{"/srv", "/var/lib"} {
		dir, err := os.MkdirTemp(parent, "sd-44d-")
		if err == nil {
			base = dir
			break
		}
	}
	if base == "" {
		t.Fatal("no folder to test in")
	}
	a := &oldApp{t: t, folder: filepath.Join(base, "files"), conf: filepath.Join(base, "app.conf"), image: image}
	a.remove()
	t.Cleanup(func() { a.remove(); os.RemoveAll(base) })
	for _, err := range []error{os.Chmod(base, 0o755), os.Mkdir(a.folder, 0o755),
		os.WriteFile(filepath.Join(a.folder, "f"), []byte("in the folder"), 0o644), os.WriteFile(a.conf, []byte("secret="+marker+"\n"), 0o644)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	docker(t, "volume", "create", runData)
	docker(t, "run", "--rm", "--network", "none", "-v", runData+":/d", "alpine", "dd", "if=/dev/urandom", "of=/d/big", "bs=1M", "count=24")
	run := func(service string, args ...string) string {
		all := append([]string{"run", "-d", "--name", runProject + "-" + service + "-1", "--stop-timeout", "5",
			"--label", "com.docker.compose.project=" + runProject, "--label", "com.docker.compose.service=" + service}, args...)
		return docker(t, append(all, image, "sh", "-c", "trap '' TERM; while :; do sleep 1; done")...)
	}
	a.db = run("db", "--restart", "always", "-e", "DB_PASSWORD="+marker, "-v", runData+":/data")
	a.web = run("web", "--restart", "unless-stopped", "--label", "com.docker.compose.depends_on=db:service_started:false",
		"-v", a.folder+":/files", "-v", a.conf+":/etc/app.conf:ro")
	return a
}

// sums is what the old app's data holds.
func (a *oldApp) sums() string {
	return docker(a.t, "run", "--rm", "--network", "none", "-v", runData+":/d:ro", "-v", a.folder+":/f:ro", "-v", a.conf+":/c:ro",
		"alpine", "sh", "-c", "sha256sum /d/big /f/f /c")
}

func (a *oldApp) state(id string) string {
	return docker(a.t, "inspect", "-f", "{{.State.Status}} {{.HostConfig.RestartPolicy.Name}}", id)
}

// queued asks for the plan and starts the adoption, without running its job.
func (a *oldApp) queued(t *testing.T, reg *actions.Registry) int64 {
	t.Helper()
	call := func(name string, in any, confirm string) any {
		raw, _ := json.Marshal(in)
		res, err := reg.Invoke(context.Background(), fresh(), name, raw, actions.Options{Confirm: confirm})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res.Out
	}
	plan := PlanIn{Containers: []string{a.web}, Project: "adopted"}
	p := call("adopt.plan", plan, "").(PlanOut)
	if !p.Ready {
		t.Fatalf("not ready:\n%s", reasons(p))
	}
	in := StartIn{PlanIn: plan, Digest: p.Digest}
	for _, s := range p.Services {
		for _, c := range s.Commands {
			in.NoSecret = append(in.NoSecret, NoSecret{s.ContainerID, c.Field})
		}
		for _, d := range s.Confirm {
			in.Confirm = append(in.Confirm, Tick{s.ContainerID, d.Key, d.Target})
		}
	}
	return call("adopt.start", in, "adopted").(StartOut).Adoption
}

func TestIntegrationAdoptRunAndKills(t *testing.T) {
	image := os.Getenv("SD_TEST_APP_IMAGE")
	if image == "" {
		t.Skip("SD_TEST_APP_IMAGE is not set")
	}
	// kill says whether this request is the moment; during: the request still reaches Docker.
	type moment struct {
		kill            func(n int, method, path string) bool
		during, partway bool
		state           string
		// rows: policy_touched and stop_touched of db, then of web.
		rows    string
		web, db string
	}
	on := func(method, suffix string, which int) func(int, string, string) bool {
		seen := 0
		return func(_ int, m, p string) bool {
			if m != method || !strings.HasSuffix(p, suffix) {
				return false
			}
			seen++
			return seen == which
		}
	}
	const up, upNo, down = "running ", "running no", "exited no"
	for name, c := range map[string]*moment{
		"0 the whole run":          {state: "starting", rows: "1 1,1 1", web: down, db: down},
		"1 rows made":              {kill: on("POST", "/volumes/create", 1), state: "creating", rows: "0 0,0 0", web: up + "unless-stopped", db: up + "always"},
		"2 policy row written":     {kill: on("POST", "/update", 1), state: "stopping", rows: "0 0,1 0", web: up + "unless-stopped", db: up + "always"},
		"3 policy no, not stopped": {kill: on("POST", "/stop", 1), state: "stopping", rows: "0 0,1 1", web: upNo, db: up + "always"},
		"4 during a long stop":     {kill: on("POST", "/stop", 1), during: true, state: "stopping", rows: "0 0,1 1", web: down, db: up + "always"},
		"5 first of two stopped":   {kill: on("POST", "/stop", 2), state: "stopping", rows: "1 1,1 1", web: down, db: upNo},
		"6 half a volume copied":   {kill: on("PUT", "/archive", 1), partway: true, state: "copying", rows: "1 1,1 1", web: down, db: down},
	} {
		t.Run(name, func(t *testing.T) {
			app := newOldApp(t, image)
			sums := app.sums()
			px := newProxy(t)
			data := t.TempDir()
			st, err := store.Open(context.Background(), data)
			if err != nil {
				t.Fatal(err)
			}
			reg, x, queue := runner(t, st, px.sock, data)
			adoption := app.queued(t, reg)

			if c.kill == nil {
				px.mu.Lock()
				px.seen = nil
				px.mu.Unlock()
				j, ok, err := queue.Pick(context.Background(), "boot")
				if err != nil || !ok {
					t.Fatal(ok, err)
				}
				if err := x.Run(context.Background(), j); !errors.Is(err, ErrNotBuilt) {
					t.Fatalf("run: %v", err)
				}
				px.mu.Lock()
				seen := slices.Clone(px.seen)
				px.mu.Unlock()
				onlyStopsAndSets(t, seen, app)
			} else {
				child := exec.Command(os.Args[0], "-test.run=^TestAdoptKillChild$", "-test.v")
				child.Env = append(os.Environ(), "SD_ADOPT_DATA="+data, "SD_ADOPT_SOCK="+px.sock)
				var out strings.Builder
				child.Stdout, child.Stderr = &out, &out
				started := make(chan struct{})
				killed := make(chan struct{})
				var once sync.Once
				kill := func() {
					once.Do(func() { <-started; close(killed); _ = child.Process.Kill() })
				}
				hook := func(w http.ResponseWriter, r *http.Request, forward http.Handler) bool {
					if !c.kill(0, r.Method, r.URL.Path) {
						return false
					}
					switch {
					case c.partway:
						r.Body = &killAfter{ReadCloser: r.Body, left: 4 << 20, kill: kill}
						return false
					case c.during:
						done := r.Clone(context.Background())
						go forward.ServeHTTP(discard{http.Header{}}, done)
						time.Sleep(time.Second)
						kill()
					default:
						kill()
					}
					w.WriteHeader(http.StatusInternalServerError)
					return true
				}
				px.mu.Lock()
				px.hook = hook
				px.mu.Unlock()
				// One process at a time has the database.
				if err := st.Close(); err != nil {
					t.Fatal(err)
				}
				if err := child.Start(); err != nil {
					t.Fatal(err)
				}
				close(started)
				_ = child.Wait()
				select {
				case <-killed:
				default:
					t.Fatalf("the moment never came:\n%s", out.String())
				}
				if c.during {
					time.Sleep(7 * time.Second) // Docker goes on with the stop
				}
				if st, err = store.Open(context.Background(), data); err != nil {
					t.Fatal(err)
				}
				// What D4 finds in Docker: the new volumes, and after a cut copy its helper.
				mine := "label=" + agentops.LabelInstance + "=" + runInstance
				volumes, helpers := 2, 0
				if name == "1 rows made" {
					volumes = 0
				}
				if c.partway {
					helpers = 1
				}
				if got := len(strings.Fields(docker(t, "volume", "ls", "-q", "--filter", mine))); got != volumes {
					t.Errorf("%d new volumes, want %d", got, volumes)
				}
				if got := len(strings.Fields(docker(t, "ps", "-aq", "--filter", mine, "--filter", "label="+policy.LabelVolumeCopy))); got != helpers {
					t.Errorf("%d helpers, want %d", got, helpers)
				}
				// The next start's first container list removes the helper a killed copy left.
				if _, err := realAgent(t, "/var/run/docker.sock").ContainerList(context.Background()); err != nil {
					t.Fatal(err)
				}
				if left := docker(t, "ps", "-aq", "--filter", mine, "--filter", "label="+policy.LabelVolumeCopy); left != "" {
					t.Errorf("after a start, a helper is left: %s", left)
				}
			}

			if got := column(t, st, `SELECT state FROM adoptions`); got != c.state {
				t.Errorf("state %s, want %s", got, c.state)
			}
			if got := column(t, st, `SELECT policy_touched || ' ' || stop_touched FROM adoption_containers ORDER BY position`); got != c.rows {
				t.Errorf("rows %s, want %s", got, c.rows)
			}
			// What D4 starts from: the old policy, that it ran, and since when.
			if got := column(t, st, `SELECT restart_name || ' ' || was_running FROM adoption_containers ORDER BY position`); got != "always 1,unless-stopped 1" {
				t.Errorf("what was there: %s", got)
			}
			if got := app.state(app.web); got != c.web {
				t.Errorf("web is %q, want %q", got, c.web)
			}
			if got := app.state(app.db); got != c.db {
				t.Errorf("db is %q, want %q", got, c.db)
			}
			if got := app.sums(); got != sums {
				t.Errorf("the old data changed: %s", got)
			}
			if name == "6 half a volume copied" {
				if got := column(t, st, `SELECT state FROM adoption_mounts WHERE target = '/data'`); got != "copying" {
					t.Errorf("mount %s", got)
				}
			}
			// The commands of the file bring the old app back by hand (rows 0 and 3); the
			// others are brought back by the return, after what a start does.
			byHand := c.kill == nil || strings.HasPrefix(name, "3")
			if !byHand {
				returnAfterStart(t, st, px.sock, data)
				if got := column(t, st, `SELECT state FROM adoptions`); got != "returned" {
					t.Errorf("after the return: %s, %s", got, column(t, st, `SELECT coalesce(reason, '') FROM adoptions`))
				}
				if app.state(app.web) != up+"unless-stopped" || app.state(app.db) != up+"always" || app.sums() != sums {
					t.Errorf("returned: web %q db %q", app.state(app.web), app.state(app.db))
				}
				if left := docker(t, "volume", "ls", "-q", "--filter", "label="+agentops.LabelInstance+"="+runInstance); left != "" {
					t.Errorf("new volumes are left though nothing new started: %s", left)
				}
			}
			if byHand {
				b, err := os.ReadFile(byHandPath(data, adoption))
				if err != nil || strings.Contains(string(b), marker) {
					t.Fatalf("by hand: %v", err)
				}
				for _, line := range strings.Split(string(b), "\n") {
					if f := strings.Fields(line); len(f) > 2 && f[0] == "docker" {
						docker(t, f[1:]...)
					}
				}
				if app.state(app.web) != up+"unless-stopped" || app.state(app.db) != up+"always" {
					t.Errorf("by hand: web %q db %q", app.state(app.web), app.state(app.db))
				}
			}
			_ = st.Close()
		})
	}
}

// returnAfterStart is what the server does when it starts again: the boot pass ends the
// killed job and queues the return, and the scheduler runs it.
func returnAfterStart(t *testing.T, st *store.Store, sock, data string) {
	t.Helper()
	ctx := context.Background()
	al, err := audit.New(st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := deploy.ResolveInterrupted(ctx, st, "parent", time.Now(), al); err != nil {
		t.Fatal(err)
	}
	_, x, queue := runner(t, st, sock, data)
	j, ok, err := queue.Pick(ctx, "parent")
	if err != nil || !ok || j.Kind != jobs.KindAdoptReturn {
		t.Fatal(j.Kind, ok, err)
	}
	if err := x.Run(ctx, j); err != nil {
		t.Errorf("the return: %v", err)
	}
}

// onlyStopsAndSets is D3-3 over every request of a run: the old containers are read, stopped
// and have their policy set; nothing is removed or renamed but what the run made itself.
func onlyStopsAndSets(t *testing.T, seen []string, app *oldApp) {
	t.Helper()
	var changes []string
	for _, line := range seen {
		method, path, _ := strings.Cut(line, " ")
		if method == http.MethodGet || method == http.MethodHead {
			continue
		}
		changes = append(changes, line)
		old := strings.Contains(path, app.web) || strings.Contains(path, app.db) || strings.Contains(path, runData) || strings.Contains(path, runProject)
		switch {
		case old && !(method == http.MethodPost && (strings.HasSuffix(path, "/update") || strings.HasSuffix(path, "/stop"))):
			t.Errorf("an old thing was touched: %s", line)
		case method == http.MethodDelete && !strings.HasPrefix(path, "/containers/"): // only the helpers go
			t.Errorf("something was removed: %s", line)
		case strings.Contains(path, "rename") || strings.Contains(path, "prune"):
			t.Errorf("%s", line)
		}
	}
	stops := len(slices.DeleteFunc(slices.Clone(changes), func(s string) bool { return !strings.HasSuffix(s, "/stop") }))
	if stops < 2 || !slices.Contains(changes, "POST /volumes/create") {
		t.Errorf("the run was not recorded: %v", changes)
	}
	if left := docker(t, "ps", "-aq", "--filter", "label="+policy.LabelVolumeCopy, "--filter", "label="+agentops.LabelInstance+"="+runInstance); left != "" {
		t.Errorf("a helper is left: %s", left)
	}
}

func column(t *testing.T, st *store.Store, query string) string {
	t.Helper()
	rows, err := st.R.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return strings.Join(out, ",")
}

// killAfter kills once left bytes of a body have passed.
type killAfter struct {
	io.ReadCloser
	left int
	kill func()
}

func (k *killAfter) Read(p []byte) (int, error) {
	if k.left <= 0 {
		k.kill()
		return 0, io.ErrUnexpectedEOF
	}
	n, err := k.ReadCloser.Read(p[:min(len(p), k.left)])
	k.left -= n
	return n, err
}

// discard is a response nobody waits for.
type discard struct{ h http.Header }

func (d discard) Header() http.Header         { return d.h }
func (d discard) Write(p []byte) (int, error) { return len(p), nil }
func (d discard) WriteHeader(int)             {}
