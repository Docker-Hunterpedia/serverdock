//go:build integration

package siteops

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func itDocker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

// cpArchive reads the folder with `docker cp`, which calls the archive endpoint that plan
// 0042's ArchiveGet calls. It notes what the helper has mounted while it is there.
type cpArchive struct {
	t      *testing.T
	mounts []string
}

func (c *cpArchive) ArchiveGet(ctx context.Context, id, path string) (io.ReadCloser, error) {
	c.mounts = append(c.mounts, itDocker(c.t, "inspect", "-f", "{{range .Mounts}}{{.Type}}:{{.Destination}} {{end}}", id))
	out, err := exec.CommandContext(ctx, "docker", "cp", id+":"+path, "-").Output()
	if err != nil {
		return nil, dockerapi.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(out)), nil
}

// A real image of files alone, with links, pipes, devices and nested volumes, one of them
// inside the site: the helper is made without a single volume, read and removed, and only
// plain files and folders arrive.
func TestIntegrationSitePut(t *testing.T) {
	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = dockerapi.DefaultSocket
	}
	if _, err := os.Stat(sock); err != nil {
		t.Skip("no Docker socket")
	}
	docker := dockerapi.New(sock)
	t.Cleanup(docker.Close)

	var raw [16]byte
	_, _ = rand.Read(raw[:])
	inst := hex.EncodeToString(raw[:])
	tag := "sd-43c-site:" + inst[:8]
	foreign := "sd-43c-foreign-" + inst[:8]
	ourHelpers := []string{"ps", "-a", "--filter", "label=" + agentops.LabelInstance + "=" + inst, "--format", "{{.ID}}"}
	t.Cleanup(func() {
		if ids, err := exec.Command("docker", ourHelpers...).Output(); err == nil {
			for _, id := range strings.Fields(string(ids)) {
				_ = exec.Command("docker", "rm", "-f", "-v", id).Run()
			}
		}
		_ = exec.Command("docker", "rm", "-f", "-v", foreign).Run()
		_ = exec.Command("docker", "image", "rm", tag).Run()
	})

	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, h := range []*tar.Header{
		{Name: "site/", Typeflag: tar.TypeDir, Mode: 0o700},
		{Name: "site/index.html", Typeflag: tar.TypeReg, Mode: 0o600, Size: 4},
		{Name: "site/a/", Typeflag: tar.TypeDir, Mode: 0o700},
		{Name: "site/a/out", Typeflag: tar.TypeSymlink, Linkname: "/etc"},
		{Name: "site/up", Typeflag: tar.TypeSymlink, Linkname: "../../.."},
		{Name: "site/hard", Typeflag: tar.TypeLink, Linkname: "site/index.html"},
		{Name: "site/pipe", Typeflag: tar.TypeFifo, Mode: 0o644},
		{Name: "site/null", Typeflag: tar.TypeChar, Devmajor: 1, Devminor: 3, Mode: 0o666},
		{Name: "site/data/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "site/data/x", Typeflag: tar.TypeReg, Mode: 0o644, Size: 4},
		{Name: "v/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "v/a/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "v/a/big", Typeflag: tar.TypeReg, Mode: 0o644, Size: 4},
		{Name: "ln", Typeflag: tar.TypeSymlink, Linkname: "v"},
	} {
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			_, _ = w.Write([]byte("home"))
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	imp := exec.Command("docker", "import", "-c", `VOLUME ["/v", "/v/a", "/v//", "/ln", "/site/data"]`, "-", tag)
	imp.Stdin = &b
	out, err := imp.Output()
	if err != nil {
		t.Fatal(err)
	}
	imageID := strings.TrimSpace(string(out))
	// A container that is not ours carries the label.
	itDocker(t, "create", "--name", foreign, "--network", "none", "--label", policy.LabelSite+"=1", tag, "/x")

	arch := &cpArchive{t: t}
	data := t.TempDir()
	sites := New(Deps{Docker: docker, Instance: inst, Data: data, Log: quiet, Archive: arch})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	put := func(deploy int64, dir string) (agentops.SitePutResult, error) {
		args, _ := json.Marshal(agentops.SitePutArgs{Service: 1, Deploy: deploy, ImageID: imageID, Dir: dir})
		res, err := sites.Handlers()[agent.OpSitePut](ctx, args, nil)
		if err != nil {
			return agentops.SitePutResult{}, err
		}
		return res.(agentops.SitePutResult), nil
	}
	res, err := put(2, "/site")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Index || res.Files != 3 || res.Links != 2 || res.Special != 2 {
		t.Errorf("%+v", res)
	}
	if len(arch.mounts) != 1 || strings.Contains(arch.mounts[0], "volume:") || strings.Count(arch.mounts[0], "tmpfs:") != 4 {
		t.Errorf("the helper's mounts: %q", arch.mounts)
	}
	root := filepath.Join(data, "sites", "s1", "d2")
	if got, err := os.ReadFile(filepath.Join(root, "data", "x")); err != nil || string(got) != "home" {
		t.Errorf("a file of the site inside a volume: %q %v", got, err)
	}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, _ error) error {
		if !d.IsDir() && !d.Type().IsRegular() {
			t.Errorf("%s is %v", p, d.Type())
		}
		return nil
	})
	if _, err := put(3, "/nothing"); err == nil {
		t.Error("a folder that is not there was published")
	}
	// Ours is gone with each call; the foreign one stays.
	if got := itDocker(t, ourHelpers...); got != "" {
		t.Errorf("our helpers are left: %s", got)
	}
	itDocker(t, "inspect", "-f", "{{.Id}}", foreign)
}
