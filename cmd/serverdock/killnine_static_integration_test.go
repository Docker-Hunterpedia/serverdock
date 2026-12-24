//go:build integration

package main

// The kill -9 suite of a static site (plan 0043, C): the real binary with the test hooks, the
// real Docker and the local registry. A deploy of a static site is paused between copying
// the files, the switch, the commit and the clean-up, the server is killed with SIGKILL and
// a fresh one is started. The site of one of the two versions answers, the failed deploy's
// folder is gone and the committed one's is there.
//
// The site's image is built here (FROM scratch, one index.html) and pushed to the registry
// of SD_TEST_APP_IMAGE.

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

var staticKillStages = []killStage{
	{"extract:before", false}, {"extract:after", false}, {"switch:before", false}, {"switch:after", false},
	{"commit:before", false}, {"commit:after", true}, {"stop_old:before", true},
}

// staticKillImage builds a one-file image and pushes it beside the test app's.
func staticKillImage(t *testing.T, registry, body string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{"Dockerfile": "FROM scratch\nCOPY index.html /public/index.html\n", "index.html": body} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ref := registry + "/sd-43c-site:" + body
	for _, args := range [][]string{{"build", "-q", "-t", ref, dir}, {"push", "-q", ref}} {
		if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
			t.Fatalf("docker %v: %v: %s", args, err, out)
		}
	}
	t.Cleanup(func() { _ = exec.Command("docker", "image", "rm", "-f", ref).Run() })
	return ref
}

func TestKillNineStaticSite(t *testing.T) {
	app := os.Getenv("SD_TEST_APP_IMAGE")
	if app == "" {
		t.Skip("SD_TEST_APP_IMAGE is not set")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("no docker CLI")
	}
	registry, _, _ := strings.Cut(app, "/")
	v1, v2 := staticKillImage(t, registry, "sd-site-v1"), staticKillImage(t, registry, "sd-site-v2")
	for _, st := range staticKillStages {
		t.Run(strings.ReplaceAll(st.pause, ":", "-"), func(t *testing.T) { runStaticKill(t, v1, v2, st) })
	}
}

func runStaticKill(t *testing.T, v1, v2 string, st killStage) {
	k := &killRig{t: t, image: v1, strategy: "blue_green"}
	base := testbin.ShortDir(t)
	k.data, k.sock = filepath.Join(base, "data"), filepath.Join(base, "cp.sock")
	srv, relSrv := testbin.ReserveAddrs(t, 2)
	app, relApp := testbin.ReserveAddrs(t, 1)
	k.listen, k.https = srv[0], srv[1]
	_, p, _ := net.SplitHostPort(app[0])
	k.port, _ = strconv.Atoi(p)
	k.releaseServer, k.releaseApp = relSrv, relApp
	n := int(killSubnet.Add(1))
	k.project = "kn" + strconv.Itoa(n)
	k.args = []string{"server", "--data", k.data, "--control-socket", k.sock, "--listen", k.listen, "--https-listen", k.https,
		"--docker-socket", "/var/run/docker.sock", "--allow-loopback-registry", "--app-subnet", "10.231." + strconv.Itoa(n) + ".0/24",
		"--project-pool", "10.232." + strconv.Itoa(n) + ".0/24"}
	t.Cleanup(k.cleanup)

	k.seed() // queues deploy 1 of an app; it is replaced by the static site's below
	k.seedStatic(v1)
	p1 := k.server()
	k.waitFor("deploy A to finish", 120*time.Second, func() bool {
		if k.deployStatus(1) == "failed" {
			code, reason := k.deployReason(1)
			t.Fatalf("deploy A failed: %s: %s", code, reason)
		}
		return k.deployStatus(1) == "succeeded"
	})
	if got := k.page(20 * time.Second); got != "sd-site-v1" {
		t.Fatalf("version 1 answers %q\n%s", got, p1.Logs())
	}
	if code := p1.Stop(); code != 0 {
		t.Fatalf("the first server stopped with %d:\n%s", code, p1.Logs())
	}

	k.enqueueStatic(v2)
	pauseDir := filepath.Join(base, "pause")
	if err := os.MkdirAll(pauseDir, 0o755); err != nil {
		t.Fatal(err)
	}
	p2 := k.server("SERVERDOCK_TESTHOOK_PAUSE="+st.pause, "SERVERDOCK_TESTHOOK_DIR="+pauseDir)
	marker := filepath.Join(pauseDir, "paused-"+strings.ReplaceAll(st.pause, ":", "-"))
	k.waitFor("the pause at "+st.pause, 120*time.Second, func() bool { _, err := os.Stat(marker); return err == nil })
	if err := p2.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if _, err := p2.Wait(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	p3 := k.server()

	want, status, live := "sd-site-v1", "failed", 1
	if st.committed {
		want, status, live = "sd-site-v2", "succeeded", 2
	}
	k.waitFor("deploy B to end", 60*time.Second, func() bool { return k.deployStatus(2) == status })
	if got := k.page(60 * time.Second); got != want {
		t.Fatalf("after the restart the site answers %q, want %q\n%s", got, want, p3.Logs())
	}
	if k.activeDeploy() != k.deployID(live) {
		t.Errorf("the active deploy is %d, want number %d", k.activeDeploy(), live)
	}
	folders := []string{"d" + strconv.FormatInt(k.deployID(1), 10)}
	if st.committed {
		folders = append(folders, "d"+strconv.FormatInt(k.deployID(2), 10)) // the previous one is kept
	}
	site := filepath.Join(k.data, "sites", "s1")
	k.waitFor("the folders "+strings.Join(folders, " "), 60*time.Second, func() bool {
		list, err := os.ReadDir(site)
		var names []string
		for _, e := range list {
			names = append(names, e.Name())
		}
		return err == nil && slices.Equal(names, folders)
	})
	if !st.committed {
		k.waitFor("app_safe raised to yes", 30*time.Second, func() bool { return k.appSafe(2) == "yes" })
	}
	if out := k.docker("ps", "-aq", "--filter", "label=serverdock.instance="+k.instance); out != "" {
		t.Errorf("containers are left: %s", out)
	}
}

// seedStatic turns the seeded app into a static site and its queued deploy into the site's.
func (k *killRig) seedStatic(image string) {
	ctx := context.Background()
	s, err := store.Open(ctx, k.data)
	if err != nil {
		k.t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{
		`DELETE FROM deploys`,
		`DELETE FROM jobs`,
		`UPDATE services SET static_json = '{"dir":"/public","spa":false}', container_port = NULL, health_kind = 'running' WHERE id = 1`,
	} {
		if _, err := s.W.ExecContext(ctx, q); err != nil {
			k.t.Fatalf("%s: %v", q, err)
		}
	}
	k.queueStatic(ctx, s, image)
}

func (k *killRig) enqueueStatic(image string) {
	ctx := context.Background()
	s, err := store.Open(ctx, k.data)
	if err != nil {
		k.t.Fatal(err)
	}
	defer s.Close()
	k.queueStatic(ctx, s, image)
}

func (k *killRig) queueStatic(ctx context.Context, s *store.Store, image string) {
	snap := deploy.Snapshot{V: 1, ImageRef: image, Health: deploy.SnapHealth{Kind: "running", TimeoutS: 30, Passes: 1},
		Strategy: "blue_green", DrainS: 10, StopGraceS: 2, Static: &deploy.StaticSpec{Dir: "/public"}}
	raw, err := snap.Marshal()
	if err != nil {
		k.t.Fatal(err)
	}
	actor := actions.UserSessionActor("1", "killsess", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	if _, err := jobs.NewStore(s, nil).EnqueueDeploy(ctx, jobs.NewDeploy{ServiceID: k.svc, Kind: "deploy", Snapshot: raw, Settings: snap.Settings(), Actor: jobs.ActorOf(actor)}); err != nil {
		k.t.Fatal(err)
	}
}

// page is the body of the site's first page, once it answers 200.
func (k *killRig) page(d time.Duration) string {
	cl := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	last := ""
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		resp, err := cl.Get("http://127.0.0.1:" + strconv.Itoa(k.port) + "/")
		if err != nil {
			last = err.Error()
			continue
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == 200 {
			return string(b)
		}
		last = "HTTP " + strconv.Itoa(resp.StatusCode)
	}
	return last
}
