//go:build integration

package deploy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// itHTTP sends one request and returns the status and the body.
func itHTTP(t *testing.T, method, url, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(b))
}

// itWaitHTTP polls until the request answers 2xx and returns the body.
func itWaitHTTP(t *testing.T, method, url, body string) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		req, _ := http.NewRequest(method, url, strings.NewReader(body))
		resp, err := (&http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode/100 == 2 {
				return strings.TrimSpace(string(b))
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s %s never answered 2xx", method, url)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (x *itRunner) ipOf(t *testing.T, deploy int64) string {
	t.Helper()
	var ip string
	if err := x.st.R.QueryRow(`SELECT ip FROM deploys WHERE id = ?`, deploy).Scan(&ip); err != nil {
		t.Fatal(err)
	}
	return ip
}

func itStopFirstSnapshot(ref string, mounts ...SnapMount) Snapshot {
	return Snapshot{V: SnapshotVersion, ImageRef: ref, ContainerPort: 8080, Health: SnapHealth{Kind: "http", Path: "/cgi-bin/id", TimeoutS: 30, Passes: 1},
		Strategy: "stop_first", StrategyForced: len(mounts) > 0, DrainS: 10, StopGraceS: 1, Mounts: mounts}
}

// Data written into a named volume survives a redeploy: the second deploy (stop-first,
// forced by the writable volume) is a new container that mounts the same volume and
// reads what the first one wrote. The volume is ServerDock's (our three labels, the local
// driver), made once by volume_ensure, and a redeploy neither removes nor recreates it.
func TestDataSurvivesARedeploy(t *testing.T) {
	g, ref := newSwitchRig(t)
	x := newITRunner(t, g, nil)
	mustExec(t, x.st, `UPDATE services SET container_port = 8080 WHERE id = ?`, x.svc)
	snap := itStopFirstSnapshot(ref, SnapMount{Kind: "volume", Source: "data", Target: "/data"})
	d1, err := x.deploy(t, snap)
	if err != nil {
		t.Fatal(err)
	}
	// The first deploy ended; mark it live the way a commit would have (the second deploy stops it).
	value := make([]byte, 6)
	_, _ = rand.Read(value)
	want := "persisted-" + hex.EncodeToString(value)
	url1 := "http://" + x.ipOf(t, d1) + ":8080/cgi-bin/data"
	if code, body := itHTTP(t, "POST", url1, want); code != 200 || body != want {
		t.Fatalf("writing the data: %d %q", code, body)
	}
	name := policy.VolumeDockerName(g.inst, x.svc, "data")
	labels := itDocker(t, "volume", "inspect", name, "--format", `{{.Driver}} {{index .Labels "serverdock.managed"}} {{index .Labels "serverdock.instance"}} {{index .Labels "serverdock.service"}}`)
	if labels != "local 1 "+g.inst+" "+itoa(x.svc) {
		t.Fatalf("the volume's driver and labels: %q", labels)
	}
	created1 := itDocker(t, "volume", "inspect", name, "--format", "{{.CreatedAt}}")

	d2, err := x.deploy(t, snap)
	if err != nil {
		t.Fatal(err)
	}
	if x.containersOfDeploy(t, d1) != 0 {
		t.Error("the first deploy's container is still there after the second one committed")
	}
	url2 := "http://" + x.ipOf(t, d2) + ":8080/cgi-bin/data"
	if code, body := itHTTP(t, "GET", url2, ""); code != 200 || body != want {
		t.Errorf("after the redeploy the volume holds %d %q, want %q", code, body, want)
	}
	if again := itDocker(t, "volume", "inspect", name, "--format", "{{.CreatedAt}}"); again != created1 {
		t.Errorf("the volume was made again: %s -> %s", created1, again)
	}
	// A negative control: a deploy with no volume does not see it (the file is not in the image).
	d3, err := x.deploy(t, itStopFirstSnapshot(ref))
	if err != nil {
		t.Fatal(err)
	}
	if code, body := itHTTP(t, "GET", "http://"+x.ipOf(t, d3)+":8080/cgi-bin/data", ""); code != 200 || body != "" {
		t.Errorf("a deploy without the volume sees %d %q", code, body)
	}
}

// itBindRoot makes a directory under which a bind root passes the owner and mode rules
// of the REAL host (no ancestor writable by others, owned by root or this user, not under
// a denied path: so not /tmp and, for root, not /root) and returns it with the rules built
// for it. The test is skipped where no candidate parent works.
func itBindRoot(t *testing.T, docker *dockerapi.Client) (string, *policy.BindRules) {
	t.Helper()
	cands := []string{}
	if h, err := os.UserHomeDir(); err == nil {
		cands = append(cands, h)
	}
	cands = append(cands, "/srv", "/opt", "/mnt", "/home")
	for _, c := range cands {
		dir, err := os.MkdirTemp(c, "sd-bind-it-")
		if err != nil {
			continue
		}
		if rules, err := policy.NewBindRules(bindConfigForTest(dir, docker)); err == nil {
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			return dir, rules
		}
		_ = os.RemoveAll(dir)
	}
	t.Skip("no directory on this host where a bind root passes the owner and mode rules (not under /tmp or /root)")
	return "", nil
}

// A bind mount under a real bind root: the rules (real filesystem, real Docker data
// root) accept the source, the container writes into it, and the file is on the host.
// A source outside the root is refused at the check stage.
func TestBindMountUnderATempRoot(t *testing.T) {
	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = dockerapi.DefaultSocket
	}
	docker := dockerapi.New(sock)
	t.Cleanup(docker.Close)
	root, rules := itBindRoot(t, docker)
	src := filepath.Join(root, "files")
	if err := os.Mkdir(src, 0o700); err != nil {
		t.Fatal(err)
	}
	g, ref := newSwitchRigWith(t, func(d *agentops.Deps) { d.BindCheck = rules.Checker })
	x := newITRunner(t, g, func(c *RunnerConfig) { c.Binds = rules })
	mustExec(t, x.st, `UPDATE services SET container_port = 8080 WHERE id = ?`, x.svc)

	snap := itStopFirstSnapshot(ref, SnapMount{Kind: "bind", Source: src, Target: "/data"})
	d, err := x.deploy(t, snap)
	if err != nil {
		t.Fatal(err)
	}
	if code, body := itHTTP(t, "POST", "http://"+x.ipOf(t, d)+":8080/cgi-bin/data", "from-the-container"); code != 200 || body != "from-the-container" {
		t.Fatalf("writing through the bind mount: %d %q", code, body)
	}
	if b, err := os.ReadFile(filepath.Join(src, "file")); err != nil || string(b) != "from-the-container" {
		t.Errorf("the file on the host: %q %v", b, err)
	}
	mounts := itDocker(t, "inspect", "-f", `{{range .Mounts}}{{.Type}}:{{.Source}}:{{.Destination}}:{{.RW}}{{end}}`, x.idsOfDeploy(t, d)[0])
	if mounts != "bind:"+src+":/data:true" {
		t.Errorf("the container's mounts: %q", mounts)
	}

	// A source outside the root never reaches Docker: refused at the check stage.
	outside := t.TempDir()
	d2, err := x.deploy(t, itStopFirstSnapshot(ref, SnapMount{Kind: "bind", Source: outside, Target: "/data"}))
	if err == nil {
		t.Fatal("a bind source outside the root was accepted")
	}
	if status, code, reason, _ := x.row(t, d2); status != "failed" || code != CodePolicy || !strings.Contains(reason, "not allowed") {
		t.Errorf("%s %s %q", status, code, reason)
	}
	if x.containersOfDeploy(t, d2) != 0 {
		t.Error("a container was created for the refused deploy")
	}
}

func bindConfigForTest(root string, docker *dockerapi.Client) policy.BindConfig {
	return policy.BindConfig{
		Roots: []string{root}, Data: "/var/lib/serverdock-it-none", DockerSocket: dockerapi.DefaultSocket,
		InContainer: policy.RunningInContainer(policy.OSBindFS()),
		UID:         uint32(os.Geteuid()), GID: uint32(os.Getegid()),
		DockerRootDir: func() string {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			dir, err := docker.DataRoot(ctx)
			if err != nil {
				return ""
			}
			return dir
		},
	}
}
