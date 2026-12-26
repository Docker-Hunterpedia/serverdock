//go:build integration

package uploads

// What "serverdock up" writes, taken by the server and built by the real, pinned BuildKit
// (plan 0044, C3): the image's tar unpacks every kind of entry that is kept, and an upload
// is built without any network fetch.
//
//	go test -tags integration -run Real ./internal/uploads

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/uparchive"
)

func TestRealBuildOfAnUpload(t *testing.T) {
	if out, err := exec.Command("docker", "info").CombinedOutput(); err != nil {
		t.Skipf("docker is not available: %v: %s", err, out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	long := strings.Repeat("d", 120) + "/" + strings.Repeat("e", 120) + "/" + strings.Repeat("f", 200)
	files := map[string]string{
		"app/Dockerfile": "FROM scratch\nCOPY . /ctx/\n", "app/ünïcode ü.txt": "u", "app/-dash": "dash",
		"app/with space/a b": "space", "app/run.sh": "#!/bin/sh\n", "app/" + strings.Repeat("g", 180): "g",
	}
	files["app/"+long] = "long"
	root := t.TempDir()
	for name, body := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(name, ".sh") {
			mode = 0o755
		}
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	links := map[string]string{"app/short": "run.sh", "app/far": long, "app/uni": "ünïcode ü.txt"}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}

	var sent bytes.Buffer
	rep, err := uparchive.Write(ctx, &sent, root, uparchive.Options{Dockerfile: "app/Dockerfile"})
	if err != nil {
		t.Fatal(err)
	}
	store := New(Config{Dir: filepath.Join(t.TempDir(), "uploads"), Free: func(string) (uint64, error) { return 1 << 40, nil },
		InUse: func(context.Context) (map[string]bool, error) { return nil, nil }})
	owner := Owner{Kind: "token", ID: "1"}
	id, _, err := store.Begin(ctx, owner, 1, rep.Packed, rep.Unpacked)
	if err != nil {
		t.Fatal(err)
	}
	sum, err := store.Receive(ctx, owner, id, &sent)
	if err != nil {
		t.Fatal(err)
	}
	size, claimed, err := store.Claim(owner, id, 1, sum)
	if err != nil {
		t.Fatal(err)
	}
	claimed(false)
	src, err := store.Source(ctx, 1, id, "", size)
	if err != nil {
		t.Fatal(err)
	}

	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = dockerapi.DefaultSocket
	}
	docker := dockerapi.New(sock)
	t.Cleanup(docker.Close)
	inst := "itestupload" + strings.Repeat("0", 21)
	b := build.New(build.Config{Docker: docker, Unpack: build.UnpackLayer, Instance: inst,
		Settings: func(context.Context) (build.Settings, error) {
			s := build.Defaults()
			s.CacheMB, s.MemoryMB = 1024, 512
			return s, nil
		},
		Policy: func(context.Context) (netpolicy.Policy, bool, error) { return netpolicy.Policy{}, true, nil }})
	tag := build.ImageTag(999998, 44)
	t.Cleanup(func() {
		short := inst[:12]
		_ = exec.Command("docker", "rm", "-f", "-v", "serverdock-buildkit-"+short).Run()
		_ = exec.Command("docker", "network", "rm", "serverdock-build-"+short).Run()
		_ = exec.Command("docker", "volume", "rm", build.CacheVolumeName(inst)).Run()
		_ = exec.Command("docker", "rmi", "-f", tag, "sd-c3-check").Run()
	})
	log := build.NewLogBuffer(nil)
	if _, err := b.Run(ctx, build.Request{Source: src, Dockerfile: "Dockerfile", ContextDir: "app", Tag: tag}, log, nil); err != nil {
		text, _ := log.Text()
		t.Fatalf("%v\n%s", err, text)
	}

	cid, err := exec.Command("docker", "create", tag, "x").Output()
	if err != nil {
		t.Fatal(err)
	}
	c := strings.TrimSpace(string(cid))
	defer func() { _ = exec.Command("docker", "rm", "-f", c).Run() }()
	exported, err := exec.Command("docker", "export", c).Output()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	tr := tar.NewReader(bytes.NewReader(exported))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		switch h.Typeflag {
		case tar.TypeReg:
			body, _ := io.ReadAll(tr)
			got[h.Name] = string(body)
			if strings.HasSuffix(h.Name, "run.sh") && h.Mode&0o111 == 0 {
				t.Errorf("run.sh lost its execute bit")
			}
		case tar.TypeSymlink:
			got[h.Name] = "-> " + h.Linkname
		}
	}
	for name, body := range files {
		rel, ok := strings.CutPrefix(name, "app/")
		if ok && got["ctx/"+rel] != body {
			t.Errorf("%q: %q", rel, got["ctx/"+rel])
		}
	}
	for name, target := range links {
		if got["ctx/"+strings.TrimPrefix(name, "app/")] != "-> "+target {
			t.Errorf("link %q: %q", name, got["ctx/"+strings.TrimPrefix(name, "app/")])
		}
	}
}
