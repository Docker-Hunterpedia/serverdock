//go:build integration

package build

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

func dockerCLI(t *testing.T, args ...string) []byte {
	t.Helper()
	var out, errOut bytes.Buffer
	cmd := exec.Command("docker", args...)
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("docker %s: %v: %s", strings.Join(args, " "), err, errOut.String())
	}
	return out.Bytes()
}

// oneGBKept reads the real free space and hides the disk's size, so that the margin kept is
// 1 GB: a developer's large, well filled disk is not what these tests are about.
func oneGBKept(path string) (free, total uint64, err error) {
	free, _, err = diskFree(path)
	return free, 0, err
}

// What BuildKit really writes passes the relay and loads: its own layers, the layers of a
// base image in every compression, the same empty layer twice, and steps from the cache.
// The bases come from OCI layouts, so the builder needs no network.
func TestRealBuildKitArchivesAreTaken(t *testing.T) {
	if out, err := exec.Command("docker", "info").CombinedOutput(); err != nil {
		t.Skipf("docker is not available: %v: %s", err, out)
	}
	if exec.Command("docker", "image", "inspect", "busybox:1").Run() != nil {
		dockerCLI(t, "pull", "busybox:1")
	}
	const tag = "serverdock.invalid/s999931:b1"
	name := "sd-relay-buildkit"
	_ = exec.Command("docker", "rm", "-f", "-v", name).Run()
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", "-v", name).Run()
		_ = exec.Command("docker", "image", "rm", tag).Run()
	})
	dockerCLI(t, "run", "-d", "--name", name, "--privileged", "--network", "none", "--user", "0",
		"--entrypoint", "buildkitd", BuildKitImage, "--root", "/var/lib/bk", "--addr", "unix:///run/bk.sock")
	sh := func(script string) []byte { return dockerCLI(t, "exec", name, "sh", "-ec", script) }
	sh("for i in $(seq 60); do buildctl --addr unix:///run/bk.sock debug workers >/dev/null 2>&1 && exit 0; sleep 1; done; exit 1")

	// busybox as docker save writes it is an OCI layout.
	dir := t.TempDir()
	saved := filepath.Join(dir, "busybox.tar")
	dockerCLI(t, "save", "-o", saved, "busybox:1")
	dockerCLI(t, "cp", saved, name+":/tmp/busybox.tar")
	sh("mkdir -p /tmp/w/docker /tmp/w/final && tar -xf /tmp/busybox.tar -C /tmp/w/docker")

	const addr = "buildctl --addr unix:///run/bk.sock build --frontend dockerfile.v0 --local context=/tmp/w/ctx --local dockerfile=/tmp/w/ctx "
	// from builds "FROM base" with the layout in folder as base, and the given output.
	from := func(folder, output string) string {
		var index struct {
			Manifests []struct {
				Digest string `json:"digest"`
			} `json:"manifests"`
		}
		if err := json.Unmarshal(sh("cat "+folder+"/index.json"), &index); err != nil || len(index.Manifests) == 0 {
			t.Fatalf("%s/index.json: %v", folder, err)
		}
		return addr + "--oci-layout base=" + folder + " --opt context:base=oci-layout://base@" + index.Manifests[0].Digest + " --output " + output
	}
	steps := func(last string) {
		sh("mkdir -p /tmp/w/ctx && echo content > /tmp/w/ctx/file && printf 'FROM base\\nWORKDIR /a\\nRUN true\\nWORKDIR /b\\nRUN true\\nCOPY file /a/\\nRUN echo " + last + " > /last\\n' > /tmp/w/ctx/Dockerfile")
	}
	bases := []string{"/tmp/w/docker"}
	for _, c := range []string{"zstd", "uncompressed", "estargz"} {
		steps(c)
		sh("mkdir -p /tmp/w/" + c + " && " + from("/tmp/w/docker", "type=oci,tar=false,dest=/tmp/w/"+c+",compression="+c+",force-compression=true,oci-mediatypes=true"))
		bases = append(bases, "/tmp/w/"+c)
	}
	// The hardest zstd BuildKit can be told to write, of a file larger than any window.
	sh("mkdir -p /tmp/w/big /tmp/w/zstd-max /tmp/w/ctx && { for i in $(seq 200); do cat /bin/busybox; done; head -c 20000000 /dev/urandom; } > /tmp/w/big/big")
	sh("printf 'FROM base\\nCOPY big /big\\n' > /tmp/w/ctx/Dockerfile && cp /tmp/w/big/big /tmp/w/ctx/big && " +
		from("/tmp/w/docker", "type=oci,tar=false,dest=/tmp/w/zstd-max,compression=zstd,compression-level=22,force-compression=true,oci-mediatypes=true"))
	bases = append(bases, "/tmp/w/zstd-max")
	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = dockerapi.DefaultSocket
	}
	c := dockerapi.New(sock)
	t.Cleanup(c.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	for _, base := range bases {
		// The second build is all from the cache, the third in part.
		kinds, window := "", uint64(0)
		for _, last := range []string{"one", "one", "two"} {
			steps(last)
			archive := sh(from(base, "type=docker,name="+tag))
			kinds = layerTypes(archive)
			window = max(window, zstdWindow(t, archive))
			// The whole load: the check, ServerDock's own metadata and the id Docker reports.
			if _, err := Load(ctx, c, bytes.NewReader(archive), LoadOptions{Ref: tag, Arch: runtime.GOARCH, Unpack: unpackLayer, Free: oneGBKept}); err != nil {
				t.Fatalf("base %s, step %s: %v", base, last, err)
			}
		}
		t.Logf("base %s: taken, largest zstd window %d KiB, layers %s", filepath.Base(base), window>>10, kinds)
		// The test is worth nothing if BuildKit did not keep the base's compression.
		if want := map[string]string{"zstd": "tar+zstd", "zstd-max": "tar+zstd", "uncompressed": "layer.v1.tar "}[filepath.Base(base)]; !strings.Contains(kinds+" ", want) {
			t.Errorf("base %s: no %q among the layers %s", filepath.Base(base), want, kinds)
		}
	}
}

// zstdWindow is the largest window that the first frame of a zstd blob declares.
func zstdWindow(t *testing.T, archive []byte) (largest uint64) {
	t.Helper()
	for tr := tar.NewReader(bytes.NewReader(archive)); ; {
		if _, err := tr.Next(); err != nil {
			return largest
		}
		head := make([]byte, zstd.HeaderMaxSize)
		n, _ := io.ReadFull(tr, head)
		var h zstd.Header
		if h.Decode(head[:n]) == nil && !h.Skippable {
			largest = max(largest, h.WindowSize)
		}
	}
}

// layerTypes lists the media types of the layers in the archive's manifest.
func layerTypes(archive []byte) string {
	for tr := tar.NewReader(bytes.NewReader(archive)); ; {
		if _, err := tr.Next(); err != nil {
			return ""
		}
		var m struct {
			Layers []descriptor `json:"layers"`
		}
		if body, err := io.ReadAll(tr); err == nil && json.Unmarshal(body, &m) == nil && len(m.Layers) > 0 {
			var kinds []string
			for _, l := range m.Layers {
				kinds = append(kinds, strings.TrimPrefix(l.MediaType, "application/vnd."))
			}
			return strings.Join(kinds, " ")
		}
	}
}

// A layer that does not unpack fails the load, whatever status Docker answers with.
func TestRealLoadOfABrokenLayerFails(t *testing.T) {
	if out, err := exec.Command("docker", "info").CombinedOutput(); err != nil {
		t.Skipf("docker is not available: %v: %s", err, out)
	}
	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = dockerapi.DefaultSocket
	}
	c := dockerapi.New(sock)
	t.Cleanup(c.Close)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for name, broken := range map[string]struct{ tag, layer, diffID string }{
		"not gzip inside": {"serverdock.invalid/s999932:b1", "\x1f\x8b\x08\x00" + strings.Repeat("garbage", 5), "sha256:" + sha(time.Now().String())},
		"other files":     {"serverdock.invalid/s999933:b1", gzipped(string(make([]byte, 1024)) + time.Now().String()), "sha256:" + sha("not these "+time.Now().String())},
	} {
		a := newArchive(broken.tag, broken.layer, broken.diffID)
		loaded, err := c.ImageLoad(ctx, strings.NewReader(a.pack()))
		// What the failed load may have left under the name goes, as a build removes it.
		if uerr := c.ImageUntag(ctx, broken.tag); uerr != nil && !errors.Is(uerr, dockerapi.ErrNotFound) {
			t.Errorf("%s: removing the name: %v", name, uerr)
		}
		if _, ierr := c.ImageInspect(ctx, broken.tag); !errors.Is(ierr, dockerapi.ErrNotFound) {
			t.Errorf("%s: the name is still there: %v", name, ierr)
		}
		if err == nil {
			t.Errorf("%s: the load reports success, %q", name, loaded.Names)
		}
		t.Logf("%s: %v", name, err)
	}
}
