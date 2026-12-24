//go:build integration

package agentops

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// cpArchive reads the folder with `docker cp`, which calls the archive endpoint that plan
// 0042's ArchiveGet calls.
type cpArchive struct{}

func (cpArchive) ArchiveGet(ctx context.Context, id, path string) (io.ReadCloser, error) {
	out, err := exec.CommandContext(ctx, "docker", "cp", id+":"+path, "-").Output()
	if err != nil {
		return nil, dockerapi.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(out)), nil
}

// A real image of files alone, with links, pipes and devices: the helper is made, read and
// removed, and only plain files and folders arrive.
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
	old := archiverOf
	archiverOf = func(*dockerapi.Client) (imageArchiver, bool) { return cpArchive{}, true }
	t.Cleanup(func() { archiverOf = old })

	inst := itRandHex(16)
	tag := "sd-43c-site:" + inst[:8]
	foreign := "sd-43c-foreign-" + inst[:8]
	t.Cleanup(func() {
		if ids, err := exec.Command("docker", "ps", "-aq", "--filter", "label="+policy.LabelSite+"=1").Output(); err == nil {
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
	imp := exec.Command("docker", "import", "-", tag)
	imp.Stdin = &b
	out, err := imp.Output()
	if err != nil {
		t.Fatal(err)
	}
	imageID := strings.TrimSpace(string(out))
	// A container that is not ours carries the label.
	itDocker(t, "create", "--name", foreign, "--network", "none", "--label", policy.LabelSite+"=1", tag, "/x")

	data := t.TempDir()
	sess := attachAgent(t, docker, Deps{Docker: docker, Instance: inst, CheckCreate: policy.CheckCreateAgent, Data: data, Log: quiet})
	cl := NewClient(sess)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	res, err := cl.SitePut(ctx, SitePutArgs{Service: 1, Deploy: 2, ImageID: imageID, Dir: "/site"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Index || res.Files != 2 || res.Links != 2 || res.Special != 2 {
		t.Errorf("%+v", res)
	}
	root := filepath.Join(data, "sites", "s1", "d2")
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, _ error) error {
		if !d.IsDir() && !d.Type().IsRegular() {
			t.Errorf("%s is %v", p, d.Type())
		}
		return nil
	})
	if _, err := cl.SitePut(ctx, SitePutArgs{Service: 1, Deploy: 3, ImageID: imageID, Dir: "/nothing"}); err == nil {
		t.Error("a folder that is not there was published")
	}
	// Ours is gone with each call; the foreign one stays.
	if got := strings.Fields(itDocker(t, "ps", "-a", "--filter", "label="+policy.LabelSite+"=1", "--format", "{{.Names}}")); len(got) != 1 || got[0] != foreign {
		t.Errorf("containers: %v", got)
	}
}
