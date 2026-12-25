//go:build integration

package main

// Adoption from end to end (plan 0044, D4 and the crash table): the real binary, the real
// Docker and the local registry. The server's Docker socket is a proxy of this test, which
// kills the server with SIGKILL at a chosen request, and before every start of a container
// looks whether the old and the new app would run together (D4-14).
//
// Needs Docker and SD_TEST_APP_IMAGE.

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

// moment is what the proxy does with one request: nothing, kill the server instead of
// passing it on, pass it on and then kill, or answer that Docker is not there.
type moment int

const (
	pass moment = iota
	killInstead
	killAfterwards
	away
	holdIt // until e.release is closed, then as pass
)

type adoptE2E struct {
	t                   *testing.T
	data, proxy, folder string
	args                []string
	proc                *testbin.Proc
	admin               *adminSession
	image, instance     string
	web, db             string // the old containers' ids

	mu      sync.Mutex
	hook    func(method, path string) moment
	dead    chan struct{}
	release chan struct{} // closed when the hook killed the server
}

// Names of this run alone: the test removes what it finds under them, and another run on the
// same machine must not lose its containers to it.
var (
	e2eRun = func() []byte {
		b := make([]byte, 4)
		_, _ = rand.Read(b)
		return b
	}()
	e2eCompose = "sd-44d-e2e-" + hex.EncodeToString(e2eRun)
	e2eProject = "e2e" + hex.EncodeToString(e2eRun)
	e2eVolume  = e2eCompose + "-data"
)

func (e *adoptE2E) docker(args ...string) string {
	e.t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		e.t.Fatalf("docker %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// upContainers lists the running containers of one side: the old app's or the install's.
func upContainers(label string) []string {
	out, _ := exec.Command("docker", "ps", "-q", "--no-trunc", "--filter", "label="+label).Output()
	return strings.Fields(string(out))
}

func (e *adoptE2E) newOnes() string { return "serverdock.instance=" + e.instance }
func oldOnes() string               { return "com.docker.compose.project=" + e2eCompose }

func (e *adoptE2E) remove() {
	for _, label := range []string{oldOnes(), e.newOnes()} {
		out, _ := exec.Command("docker", "ps", "-aq", "--filter", "label="+label).Output()
		for _, id := range strings.Fields(string(out)) {
			_ = exec.Command("docker", "rm", "-f", "-v", id).Run()
		}
	}
	// A run that was cut off left the new app behind: its project's name says whose it is.
	left, _ := exec.Command("docker", "ps", "-aq", "--filter", "name=^sd-"+e2eProject+"-").Output()
	for _, id := range strings.Fields(string(left)) {
		_ = exec.Command("docker", "rm", "-f", "-v", id).Run()
	}
	if e.instance != "" {
		for _, kind := range []string{"volume", "network"} {
			out, _ := exec.Command("docker", kind, "ls", "-q", "--filter", "label="+e.newOnes()).Output()
			for _, id := range strings.Fields(string(out)) {
				_ = exec.Command("docker", kind, "rm", id).Run()
			}
		}
	}
	_ = exec.Command("docker", "volume", "rm", e2eVolume).Run()
	_ = exec.Command("docker", "network", "rm", e2eCompose).Run()
}

// serveProxy is the server's Docker socket.
func (e *adoptE2E) serveProxy() {
	l, err := net.Listen("unix", e.proxy)
	if err != nil {
		e.t.Fatal(err)
	}
	forward := &httputil.ReverseProxy{FlushInterval: -1,
		Rewrite: func(r *httputil.ProxyRequest) { r.Out.URL.Scheme, r.Out.URL.Host = "http", "docker" },
		Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", "/var/run/docker.sock")
		}},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) { w.WriteHeader(http.StatusBadGateway) },
	}
	version := regexp.MustCompile(`^/v[0-9.]+`)
	start := regexp.MustCompile(`^/containers/([^/]+)/start$`)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := version.ReplaceAllString(r.URL.Path, "")
		e.mu.Lock()
		what := pass
		release := e.release
		if e.hook != nil {
			what = e.hook(r.Method, p)
		}
		dead := e.dead
		if what == holdIt {
			release = e.release
		}
		if what == killInstead || what == killAfterwards || what == holdIt {
			e.hook = nil
		}
		e.mu.Unlock()
		kill := func() {
			_ = e.proc.Cmd.Process.Kill()
			close(dead)
		}
		switch what {
		case killInstead:
			kill()
			w.WriteHeader(http.StatusInternalServerError)
			return
		case holdIt:
			close(dead)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		case away:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if m := start.FindStringSubmatch(p); m != nil && r.Method == http.MethodPost {
			other := e.newOnes()
			if m[1] != e.web && m[1] != e.db {
				other = oldOnes()
			}
			if up := upContainers(other); len(up) > 0 {
				e.t.Errorf("old and new would run together: %s is started while %d of the other side run", m[1][:12], len(up))
			}
		}
		forward.ServeHTTP(w, r)
		if what == killAfterwards {
			kill()
		}
	})}
	go func() { _ = srv.Serve(l) }()
	e.t.Cleanup(func() { _ = srv.Close() })
}

// arm sets the moment and returns what says that it came.
func (e *adoptE2E) arm(hook func(method, path string) moment) chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.hook, e.dead = hook, make(chan struct{})
	return e.dead
}

func (e *adoptE2E) start() {
	e.t.Helper()
	e.proc = testbin.Start(e.t, testbin.Options{Args: e.args})
	if err := e.proc.WaitLog("control plane listening", 30*time.Second); err != nil {
		e.t.Fatal(err)
	}
}

// died waits for the armed kill and starts the server again.
func (e *adoptE2E) died(dead chan struct{}) {
	e.t.Helper()
	select {
	case <-dead:
	case <-time.After(90 * time.Second):
		e.t.Fatalf("the moment never came; adoption: %s", e.query(`SELECT state || ' ' || ifnull(reason, '') FROM adoptions`))
	}
	_, _ = e.proc.Wait(10 * time.Second)
}

func (e *adoptE2E) query(q string) string {
	e.t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(e.data, "serverdock.db")+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		e.t.Fatal(err)
	}
	defer db.Close()
	var s string
	if err := db.QueryRow(q).Scan(&s); err != nil {
		return err.Error()
	}
	return s
}

func (e *adoptE2E) settles(want string) {
	e.t.Helper()
	deadline := time.Now().Add(120 * time.Second)
	for {
		got := e.query(`SELECT state FROM adoptions`)
		if got == want {
			return
		}
		if got == "attention" || time.Now().After(deadline) {
			e.t.Fatalf("the adoption is %s (%s), want %s", got, e.query(`SELECT ifnull(reason, '') FROM adoptions`), want)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func newAdoptE2E(t *testing.T) *adoptE2E {
	t.Helper()
	image := os.Getenv("SD_TEST_APP_IMAGE")
	if image == "" {
		t.Skip("SD_TEST_APP_IMAGE is not set")
	}
	base := testbin.ShortDir(t)
	e := &adoptE2E{t: t, data: filepath.Join(base, "data"), proxy: filepath.Join(base, "docker.sock"), image: image}
	if err := os.MkdirAll(e.data, 0o700); err != nil {
		t.Fatal(err)
	}
	folder, err := os.MkdirTemp("/srv", "sd-44d-")
	if err != nil {
		t.Fatal(err)
	}
	e.folder = folder
	t.Cleanup(func() { os.RemoveAll(folder) })
	if err := os.Chmod(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "f"), []byte("in the folder"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.remove()
	t.Cleanup(e.remove)
	e.docker("network", "create", e2eCompose)
	old := func(service, policy, mount string) string {
		return e.docker("run", "-d", "--name", e2eCompose+"-"+service+"-1", "--network", e2eCompose, "--restart", policy,
			"--label", "com.docker.compose.project="+e2eCompose, "--label", "com.docker.compose.service="+service, "-v", mount, image)
	}
	e.db = old("db", "always", e2eVolume+":/data")
	e.web = old("web", "unless-stopped", folder+":/files")
	e.docker("run", "--rm", "--network", "none", "-v", e2eVolume+":/d", "alpine", "sh", "-c", "echo kept > /d/f")

	e.serveProxy()
	srv, release := testbin.ReserveAddrs(t, 2)
	_, port, _ := net.SplitHostPort(srv[1])
	e.args = []string{"server", "--data", e.data, "--control-socket", filepath.Join(base, "cp.sock"), "--listen", srv[0], "--https-listen", srv[1],
		"--docker-socket", e.proxy, "--allow-loopback-registry", "--acme-directory", "https://127.0.0.1:1/directory", // the test's domain asks nobody outside
		"--app-subnet", fmt.Sprintf("10.231.%d.0/24", e2eRun[0]), "--project-pool", fmt.Sprintf("10.232.%d.0/24", e2eRun[0])}
	release()
	e.start()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("server log:\n%s", e.proc.Logs())
		}
	})
	e.instance = e.query(`SELECT value FROM meta WHERE key = 'install_id'`)
	e.admin = newAdminSession(t, "127.0.0.1:"+port, e.data)
	return e
}

// adopt plans and starts the adoption, with every question answered.
func (e *adoptE2E) adopt() {
	e.t.Helper()
	in := map[string]any{"containers": []string{e.web}, "project": e2eProject}
	plan := e.admin.must("adopt.plan", in)
	if plan["ready"] != true {
		e.t.Fatalf("the plan is not ready: %v", plan)
	}
	confirm, noSecret := []any{}, []any{}
	for _, raw := range plan["services"].([]any) {
		s := raw.(map[string]any)
		drops, _ := s["confirm"].([]any)
		for _, d := range drops {
			d := d.(map[string]any)
			target, _ := d["target"].(string)
			confirm = append(confirm, map[string]any{"container": s["container_id"], "key": d["key"], "target": target})
		}
		commands, _ := s["commands"].([]any)
		for _, c := range commands {
			noSecret = append(noSecret, map[string]any{"container": s["container_id"], "field": c.(map[string]any)["field"]})
		}
	}
	in["digest"], in["confirm"], in["no_secret"] = plan["digest"], confirm, noSecret
	e.admin.mustConfirm("adopt.start", e2eProject, in)
}

func (e *adoptE2E) goBack() {
	e.t.Helper()
	e.admin.reauth()
	e.admin.mustConfirm("adopt.go_back", e2eProject, map[string]any{"project": e2eProject})
}

// oldRuns: both old containers run with their old policies, nothing new is left, and their
// data is as it was. kept says whether the new volumes stay.
func (e *adoptE2E) oldRuns(kept bool) {
	e.t.Helper()
	for id, want := range map[string]string{e.web: "running unless-stopped", e.db: "running always"} {
		if got := e.docker("inspect", "-f", "{{.State.Status}} {{.HostConfig.RestartPolicy.Name}}", id); got != want {
			e.t.Errorf("an old container is %q, want %q", got, want)
		}
	}
	if left := e.docker("ps", "-aq", "--filter", "label="+e.newOnes()); left != "" {
		e.t.Errorf("new containers are left: %s", left)
	}
	volumes := len(strings.Fields(e.docker("volume", "ls", "-q", "--filter", "label="+e.newOnes())))
	if kept != (volumes > 0) {
		e.t.Errorf("%d new volumes, kept %v", volumes, kept)
	}
	if got := e.docker("run", "--rm", "--network", "none", "-v", e2eVolume+":/d:ro", "alpine", "cat", "/d/f"); got != "kept" {
		e.t.Errorf("the old volume holds %q", got)
	}
}

// adopted: the new app runs from copies and the old containers are stopped, with policy no.
func (e *adoptE2E) adopted() {
	e.t.Helper()
	for _, id := range []string{e.web, e.db} {
		if got := e.docker("inspect", "-f", "{{.State.Running}} {{.HostConfig.RestartPolicy.Name}}", id); got != "false no" {
			e.t.Errorf("an old container is %q", got)
		}
	}
	if up := upContainers(e.newOnes()); len(up) != 2 {
		e.t.Errorf("%d new containers run", len(up))
	}
}

var (
	newStart  = regexp.MustCompile(`^/containers/[^/]+/start$`)
	anyStop   = regexp.MustCompile(`^/containers/[^/]+/stop$`)
	anyUpdate = regexp.MustCompile(`^/containers/[^/]+/update$`)
)

func (e *adoptE2E) isOld(path string) bool {
	return strings.Contains(path, e.web) || strings.Contains(path, e.db)
}

// nth is the moment of the n-th request that matches.
func nth(n int, what moment, match func(method, path string) bool) func(string, string) moment {
	seen := 0
	return func(method, path string) moment {
		if !match(method, path) {
			return pass
		}
		if seen++; seen != n {
			return pass
		}
		return what
	}
}

func TestIntegrationAdoptEndToEnd(t *testing.T) {
	startOfNew := func(e *adoptE2E) func(string, string) bool {
		return func(m, p string) bool { return m == "POST" && newStart.MatchString(p) && !e.isOld(p) }
	}
	// Rows 7 to 9: killed while the new app is deployed; the next start goes back.
	for name, c := range map[string]struct {
		hook func(e *adoptE2E) func(string, string) moment
		kept bool // a new container may have started: the new volumes stay
	}{
		"7b created, not started":  {func(e *adoptE2E) func(string, string) moment { return nth(1, killInstead, startOfNew(e)) }, true},
		"8 started, not committed": {func(e *adoptE2E) func(string, string) moment { return nth(1, killAfterwards, startOfNew(e)) }, true},
		"9 between the deploys": {func(e *adoptE2E) func(string, string) moment {
			started := false
			return func(m, p string) moment {
				started = started || startOfNew(e)(m, p)
				if started && m == "POST" && p == "/containers/create" {
					return killInstead
				}
				return pass
			}
		}, true},
		"6 during the copy": {func(e *adoptE2E) func(string, string) moment {
			return nth(1, killInstead, func(m, p string) bool { return m == "PUT" && strings.HasSuffix(p, "/archive") })
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := newAdoptE2E(t)
			dead := e.arm(c.hook(e))
			e.adopt()
			e.died(dead)
			e.start()
			e.settles("returned")
			e.oldRuns(c.kept)
		})
	}

	// Row 12b: the return is killed with the new volumes half deleted.
	t.Run("12b volumes half deleted", func(t *testing.T) {
		e := newAdoptE2E(t)
		dead := e.arm(nth(1, killInstead, func(m, p string) bool { return m == "PUT" && strings.HasSuffix(p, "/archive") }))
		e.adopt()
		e.died(dead)
		dead = e.arm(nth(2, killInstead, func(m, p string) bool { return m == "DELETE" && strings.HasPrefix(p, "/volumes/") }))
		e.start()
		e.died(dead)
		e.start()
		e.settles("returned")
		e.oldRuns(false)
	})

	// Rows 10 to 12 and 14: adopted, a restart, then the way back cut at its steps.
	for name, c := range map[string]func(e *adoptE2E){
		"10c one of two new containers stopped": func(e *adoptE2E) {
			dead := e.arm(nth(2, killInstead, func(m, p string) bool { return m == "POST" && anyStop.MatchString(p) && !e.isOld(p) }))
			e.goBack()
			e.died(dead)
			e.start()
		},
		"11 the new ones removed, no old one started": func(e *adoptE2E) {
			dead := e.arm(nth(1, killInstead, func(m, p string) bool { return m == "POST" && anyUpdate.MatchString(p) && e.isOld(p) }))
			e.goBack()
			e.died(dead)
			e.start()
		},
		"12 the first of two old ones started": func(e *adoptE2E) {
			dead := e.arm(nth(2, killInstead, func(m, p string) bool { return m == "POST" && newStart.MatchString(p) && e.isOld(p) }))
			e.goBack()
			e.died(dead)
			e.start()
		},
		// Away from the first request after the answer: the return waits, and does not give up.
		"14 Docker away for a while": func(e *adoptE2E) {
			e.goBack()
			until := time.Now().Add(20 * time.Second)
			e.arm(func(string, string) moment {
				if time.Now().Before(until) {
					return away
				}
				return pass
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newAdoptE2E(t)
			e.adopt()
			e.settles("adopted")
			e.adopted()
			// Row 10: a restart after adopted changes nothing.
			_ = e.proc.Cmd.Process.Kill()
			_, _ = e.proc.Wait(10 * time.Second)
			e.start()
			e.adopted()
			// Row 10b: a domain is open on the new app when the way back begins.
			e.openDomain()
			c(e)
			e.settles("returned")
			// Row 10b: the new app has run, so its volumes hold data and stay.
			e.oldRuns(true)
		})
	}
}

// openDomain gives the adopted web app a port and a domain, by their own actions.
func (e *adoptE2E) openDomain() {
	e.t.Helper()
	web := e.query(`SELECT p.name || '/' || s.name FROM adoption_containers c JOIN services s ON s.id = c.service_id
		JOIN projects p ON p.id = s.project_id WHERE c.container_id = '` + e.web + `'`)
	e.admin.reauth()
	e.admin.must("services.update", map[string]any{"service": web, "container_port": 8080})
	e.admin.must("domains.add", map[string]any{"service": web, "name": "adopted.e2e.example.com"})
	if n := e.query(`SELECT count(*) FROM domains WHERE name = 'adopted.e2e.example.com'`); n != "1" {
		e.t.Fatalf("the domain: %s", n)
	}
}

// D4-12: after a state restore nothing starts an old container by itself. An archive cannot
// hold a moving adoption (the archive's job and the adoption's are both long ones, and one of
// those runs at a time), so it says "adopted". It is restored once while that is still true and
// once after the way back, when it is not.
func TestIntegrationAdoptAfterAStateRestore(t *testing.T) {
	e := newAdoptE2E(t)
	e.adopt()
	e.settles("adopted")
	const pass = "a passphrase for the state archive of this test 0044"
	e.admin.reauth()
	e.admin.must("state.set_passphrase", map[string]any{"passphrase": pass})
	e.admin.must("housekeeping.run_now", map[string]any{})
	var archive string
	for until := time.Now().Add(2 * time.Minute); archive == ""; time.Sleep(200 * time.Millisecond) {
		found, _ := filepath.Glob(filepath.Join(e.data, statebackup.StateDir, "*"+statebackup.Ext))
		if len(found) > 0 && e.query(`SELECT count(*) FROM jobs WHERE state = 'running' AND kind = 'housekeeping'`) == "0" {
			archive = found[0]
		} else if time.Now().After(until) {
			t.Fatal("no state archive")
		}
	}
	restore := func() {
		t.Helper()
		e.proc.Stop()
		var out, errOut bytes.Buffer
		if code := stateRestore([]string{"restore", "--data", e.data, "--yes", archive}, strings.NewReader(pass+"\n"), false, os.Geteuid(), &out, &errOut); code != 0 {
			t.Fatalf("state restore: %d %s", code, errOut.String())
		}
		e.start()
		// Long enough for the boot passes and the resync.
		time.Sleep(20 * time.Second)
		e.admin.signIn() // the restore ended every session
	}

	restore()
	e.adopted()

	e.goBack()
	e.settles("returned")
	e.oldRuns(true)
	restore()
	// The old app stays as the way back left it, and the restored records, which say that the
	// new app is live, bring nothing up beside it (the proxy above checks every start).
	e.oldRuns(true)
	if got := e.query(`SELECT state FROM adoptions`); got != "adopted" {
		t.Errorf("the restored adoption is %q", got)
	}
}

// newVolumes are the volumes the adoption made; holds says whether one of them holds file
// with that text.
func (e *adoptE2E) newVolumes() []string {
	return strings.Fields(e.docker("volume", "ls", "-q", "--filter", "label="+e.newOnes()))
}

func (e *adoptE2E) holds(file, text string) bool {
	for _, v := range e.newVolumes() {
		if e.docker("run", "--rm", "--network", "none", "-v", v+":/d:ro", "alpine", "sh", "-c", "cat /d/"+file+" 2>/dev/null || true") == text {
			return true
		}
	}
	return false
}

// The way back never removes a new volume that may be the only copy.
func TestIntegrationAdoptKeepsTheOnlyCopy(t *testing.T) {
	// The old app and its data are removed while it is adopted: docker compose down -v.
	t.Run("old containers removed", func(t *testing.T) {
		e := newAdoptE2E(t)
		copies := 0
		dead := e.arm(func(m, p string) moment {
			if m == "PUT" && strings.HasSuffix(p, "/archive") {
				copies++
			}
			if copies == 2 && m == "POST" && p == "/containers/create" {
				return killInstead // both copies are in, nothing of the new app has started
			}
			return pass
		})
		e.adopt()
		e.died(dead)
		e.docker("rm", "-f", e.web, e.db)
		e.docker("volume", "rm", e2eVolume)
		e.start()
		e.settles("returned")
		if !e.holds("f", "kept") {
			t.Errorf("the copy of the data is gone: %q", e.newVolumes())
		}
		if got := e.query(`SELECT reason FROM adoptions`); !strings.Contains(got, "are gone") || !strings.Contains(got, "volumes are kept") {
			t.Errorf("reason %q", got)
		}
		if got := e.query(`SELECT count(*) FROM alerts WHERE key LIKE '%:gone'`); got != "1" {
			t.Errorf("alerts: %s", got)
		}
	})

	// A record from the middle of the copy comes back after the app was used for a while, and a
	// person goes back. The server does not make an archive while an adoption moves, so the
	// record is taken from the database itself and left as a state restore leaves it.
	t.Run("an old record", func(t *testing.T) {
		e := newAdoptE2E(t)
		release := make(chan struct{})
		e.mu.Lock()
		e.release = release
		e.mu.Unlock()
		reached := e.arm(nth(1, holdIt, func(m, p string) bool { return m == "PUT" && strings.HasSuffix(p, "/archive") }))
		e.adopt()
		select {
		case <-reached:
		case <-time.After(90 * time.Second):
			t.Fatal("no copy")
		}
		db := filepath.Join(e.data, "serverdock.db")
		old := filepath.Join(t.TempDir(), "old.db")
		exec := func(path, q string) {
			t.Helper()
			c, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
			if err == nil {
				_, err = c.Exec(q)
				c.Close()
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		exec(db, `VACUUM INTO '`+old+`'`)
		close(release)
		e.settles("adopted")
		for _, v := range e.newVolumes() {
			e.docker("run", "--rm", "--network", "none", "-v", v+":/d", "alpine", "sh", "-c", "echo week > /d/week")
		}
		e.proc.Stop()
		b, err := os.ReadFile(old)
		if err != nil {
			t.Fatal(err)
		}
		os.Remove(db + "-wal")
		os.Remove(db + "-shm")
		if err := os.WriteFile(db, b, 0o600); err != nil {
			t.Fatal(err)
		}
		exec(db, `UPDATE adoptions SET state = 'attention', step_job_id = NULL, reason_code = 'restored', reason = 'restored', finished_at = created_at`)
		before := len(e.newVolumes())
		e.start()
		e.goBack()
		e.settles("returned")
		if got := len(e.newVolumes()); got != before || !e.holds("week", "week") {
			t.Errorf("%d of %d new volumes are left", got, before)
		}
		e.oldRuns(true)
	})
}
