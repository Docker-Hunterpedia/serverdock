//go:build integration

package agentops

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Two builds with the same content give one image id with two names, which Docker does not
// remove by id.
func TestIntegrationImageRemoveTwoBuildNames(t *testing.T) {
	base := os.Getenv("SD_TEST_APP_IMAGE")
	if base == "" {
		t.Skip("SD_TEST_APP_IMAGE is not set")
	}
	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = dockerapi.DefaultSocket
	}
	docker := dockerapi.New(sock)
	t.Cleanup(docker.Close)
	sess := attachAgent(t, docker, Deps{Docker: docker, Instance: itRandHex(16), CheckCreate: policy.CheckCreateAgent, PanelOps: PanelOps, Log: quiet})
	cl := NewClient(sess)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// Service numbers no real panel reaches.
	n, _ := strconv.ParseInt(itRandHex(4), 16, 64)
	first, second := build.ImageTag(n+1<<40, 1), build.ImageTag(n+1<<41, 2)
	mine := "sd-44d-names-" + itRandHex(4)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM "+base+"\nLABEL sd.test="+mine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", mine).Run()
		_ = exec.Command("docker", "rmi", first, second, mine).Run()
	})
	builds := func() string {
		t.Helper()
		// Without provenance the second build gives the same image, as ServerDock's builds do.
		itDocker(t, "build", "-q", "--provenance=false", "-t", first, dir)
		itDocker(t, "build", "-q", "--provenance=false", "-t", second, dir)
		id := itDocker(t, "image", "inspect", "-f", "{{.Id}}", first)
		if other := itDocker(t, "image", "inspect", "-f", "{{.Id}}", second); other != id {
			t.Fatalf("the two builds gave two ids: %s %s", id, other)
		}
		return id
	}
	names := func(id string) string { return itDocker(t, "image", "inspect", "-f", "{{join .RepoTags \" \"}}", id) }
	gone := func(id string) {
		t.Helper()
		if out, err := exec.Command("docker", "image", "inspect", id).CombinedOutput(); err == nil {
			t.Fatalf("the image stayed: %s", out)
		}
	}

	id := builds()
	// A person's own name: nothing is touched.
	itDocker(t, "tag", first, mine)
	if err := cl.ImageRemove(ctx, id); !IsCode(err, agent.CodeConflict) || len(strings.Fields(names(id))) != 3 {
		t.Fatalf("a person's tag: %v %s", err, names(id))
	}
	itDocker(t, "rmi", mine)
	// A container that is not running: every name stays.
	itDocker(t, "create", "--name", mine, id)
	if err := cl.ImageRemove(ctx, id); !IsCode(err, agent.CodeConflict) || len(strings.Fields(names(id))) != 2 {
		t.Fatalf("in use: %v %s", err, names(id))
	}
	itDocker(t, "rm", mine)
	// Only build names: removed, names and image.
	if err := cl.ImageRemove(ctx, id); err != nil {
		t.Fatal(err)
	}
	gone(id)
	if err := cl.ImageRemove(ctx, id); !IsCode(err, agent.CodeNotFound) {
		t.Fatalf("again: %v", err)
	}
}
