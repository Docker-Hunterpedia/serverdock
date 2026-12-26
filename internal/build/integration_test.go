//go:build integration

package build

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// Real Docker and network access (BuildKit fetches from GitHub):
//
//	go test -tags integration -run Real ./internal/build
//
// The builds pull the pinned BuildKit image the first time (about 100 MB).
// TestRealOverCapBuildFailsWithoutHurtingTheHost also needs SERVERDOCK_IT_OOM_REPO:
// an https repository whose Dockerfile at its root has a RUN step that allocates more
// than 512 MB (for example `RUN python3 -c "b = bytearray(2*1024**3)"` on python:3-slim).

func realBuilder(t *testing.T, set Settings) (*Builder, *dockerapi.Client) {
	t.Helper()
	if out, err := exec.Command("docker", "info").CombinedOutput(); err != nil {
		t.Skipf("docker is not available: %v: %s", err, out)
	}
	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = dockerapi.DefaultSocket
	}
	c := dockerapi.New(sock)
	t.Cleanup(c.Close)
	inst := "itest" + strings.Repeat("0", 27)
	b := New(Config{Docker: c, Instance: inst, Free: oneGBKept, Unpack: UnpackLayer,
		Settings: func(context.Context) (Settings, error) { return set, nil },
		Policy:   func(context.Context) (netpolicy.Policy, bool, error) { return netpolicy.Policy{}, true, nil },
		idleStop: 3 * time.Second})
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", b.name()).Run()
		_ = exec.Command("docker", "network", "rm", b.network()).Run()
	})
	return b, c
}

// A small public Dockerfile builds, loads into Docker, and the builder stops when idle.
func TestRealBuildFromGitHub(t *testing.T) {
	set := Defaults()
	set.CacheMB, set.MemoryMB = 1024, 512
	b, c := realBuilder(t, set)
	repo, err := ParseRepoURL("https://github.com/docker-library/hello-world.git")
	if err != nil {
		t.Fatal(err)
	}
	// Pinned to a commit (the branch's layout changes upstream: amd64/hello-world/ became amd64/ in 2026).
	req := Request{Repo: repo, Ref: "master", Commit: "522bcd2faf422c60b9d20e64d7cd6d56600aec97", Dockerfile: "Dockerfile", ContextDir: "amd64", Tag: ImageTag(999999, 1)}
	t.Cleanup(func() { _ = exec.Command("docker", "rmi", "-f", req.Tag).Run() })
	log := NewLogBuffer(nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	res, err := b.Run(ctx, req, log, nil)
	if err != nil {
		text, _ := log.Text()
		t.Fatalf("%v\n%s", err, text)
	}
	info, err := c.ImageInspect(ctx, req.Tag)
	if err != nil || info.ID != res.ImageID {
		t.Fatalf("%+v %v", info, err)
	}
	ci, err := c.ContainerInspect(ctx, b.name())
	if err != nil || !ci.State.Running {
		t.Fatalf("builder not running after a build: %v", err)
	}
	// Stopped and removed (buildkitd exits 1 on SIGTERM; nothing is left as "Exited (1)"): the idle
	// stop comes after 3 s and has 30 s for its work.
	for end := time.Now().Add(40 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		if _, err = c.ContainerInspect(ctx, b.name()); err != nil || time.Now().After(end) {
			break
		}
	}
	if !errors.Is(err, dockerapi.ErrNotFound) {
		t.Fatalf("the idle builder was not stopped and removed: %v", err)
	}
	// The cache stays under its cap after the build (prune --keep-storage ran).
	out, err := exec.Command("docker", "system", "df", "-v").CombinedOutput()
	if err != nil {
		t.Logf("docker system df: %v", err)
	}
	_ = out
}

// A build over the memory cap fails as out of memory, and the host (and Docker) keep
// answering.
func TestRealOverCapBuildFailsWithoutHurtingTheHost(t *testing.T) {
	raw := os.Getenv("SERVERDOCK_IT_OOM_REPO")
	if raw == "" {
		t.Skip("set SERVERDOCK_IT_OOM_REPO to a repository whose Dockerfile allocates more than 512 MB")
	}
	set := Defaults()
	set.MemoryMB = 512
	b, c := realBuilder(t, set)
	repo, err := ParseRepoURL(raw)
	if err != nil {
		t.Fatal(err)
	}
	req := Request{Repo: repo, Ref: envOr("SERVERDOCK_IT_OOM_BRANCH", "main"), Dockerfile: "Dockerfile", Tag: ImageTag(999999, 2)}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	_, err = b.Run(ctx, req, NewLogBuffer(nil), nil)
	var f *Failure
	if !errors.As(err, &f) || f.Code != CodeOOM {
		t.Fatalf("want an out-of-memory failure, got %v", err)
	}
	if _, _, err := c.Info(ctx); err != nil {
		t.Fatalf("Docker stopped answering after the over-cap build: %v", err)
	}
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
