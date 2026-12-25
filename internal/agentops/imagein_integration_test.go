//go:build integration

package agentops_test

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// image_in and built_images_remove against a real Docker: the panel's name and id, a layer
// that only another image holds, and the removal.
func TestRealImageIn(t *testing.T) {
	if out, err := exec.Command("docker", "info").CombinedOutput(); err != nil {
		t.Skipf("docker is not available: %v: %s", err, out)
	}
	sock := os.Getenv("DOCKER_SOCK") // another daemon, such as one with the older image store
	if sock == "" {
		sock = dockerapi.DefaultSocket
	}
	docker := dockerapi.New(sock)
	t.Cleanup(docker.Close)
	deps := agentops.Deps{Docker: docker, Instance: vcInstance, CheckCreate: policy.CheckCreateAgent, Log: slog.New(slog.DiscardHandler),
		Remote: true, PulledFile: filepath.Join(t.TempDir(), "pulled.json")}
	// The real free space with a margin of 1 GB: a developer's large, well filled disk is
	// not what this test is about.
	agentops.SetDiskFree(&deps, func(path string) (uint64, uint64, error) {
		var st syscall.Statfs_t
		err := syscall.Statfs(path, &st)
		return uint64(st.Bavail) * uint64(st.Bsize), 0, err
	})
	ops, err := agentops.Handlers(deps)
	if err != nil {
		t.Fatal(err)
	}
	c := hubClient(t, ops)

	const mine, theirs = "serverdock.invalid/s999941:b1", "serverdock.invalid/s999942:b1"
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	t.Cleanup(func() {
		_ = docker.ImageUntag(context.Background(), mine)
		_ = docker.ImageUntag(context.Background(), theirs)
	})
	// A layer no other run made, so that it is in Docker only through this test.
	var layer bytes.Buffer
	tw := tar.NewWriter(&layer)
	body := strconv.FormatInt(time.Now().UnixNano(), 10)
	_ = tw.WriteHeader(&tar.Header{Name: "file", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte(body))
	_ = tw.Close()
	send := func(ref, without string) (string, string, error) {
		archive, want := builtArchiveOf(ref, layer.String(), without)
		id, err := c.ImageIn(ctx, ref, func(w io.Writer) error {
			_, err := w.Write(archive)
			return err
		})
		return id, want, err
	}
	id, want, err := send(mine, "")
	if err != nil || (id != want && id == "") {
		t.Fatalf("%q %v", id, err)
	}
	if info, err := docker.ImageInspect(ctx, mine); err != nil || info.ID != id {
		t.Fatalf("docker has %+v %v, the agent said %s", info, err, id)
	}
	// Another app names the layer that Docker now holds, without carrying it.
	if _, _, err := send(theirs, "layer"); code(err) != agent.CodePolicy {
		t.Fatalf("a missing layer: %v", err)
	}
	if _, err := docker.ImageInspect(ctx, theirs); err == nil {
		t.Fatal("the refused image has a name")
	}
	if n, err := c.BuiltImagesRemove(ctx, agentops.BuiltImagesRemoveArgs{Service: 999941, Below: 2}); err != nil || n != 1 {
		t.Fatalf("removed %d %v", n, err)
	}
	if _, err := docker.ImageInspect(ctx, mine); err == nil {
		t.Fatal("the name is still there")
	}
}
