//go:build integration

package build

// What one app's build can leave for another's in the builder all apps share (plan 0044,
// the one-app upload token), against the real, pinned BuildKit. No image is fetched: the
// images are built from scratch with a small program of their own.
//
//	go test -tags integration -run Real ./internal/build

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
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// shareTool is "put TEXT": write TEXT into the cache; "use": copy what the cache holds into
// the image, or "nothing".
const shareTool = `package main

import "os"

func main() {
	if os.Args[1] == "put" {
		os.WriteFile("/c/mark", []byte(os.Args[2]), 0o644)
		return
	}
	b, err := os.ReadFile("/c/mark")
	if err != nil {
		b = []byte("nothing")
	}
	os.WriteFile("/out", b, 0o644)
}
`

func TestRealBuildsOfTwoAppsShareNothing(t *testing.T) {
	if out, err := exec.Command("docker", "info").CombinedOutput(); err != nil {
		t.Skipf("docker is not available: %v: %s", err, out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	src := t.TempDir()
	for name, text := range map[string]string{"main.go": shareTool, "go.mod": "module sharetool\n\ngo 1.24\n"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	compile := exec.Command("go", "build", "-o", "tool", ".")
	compile.Dir, compile.Env = src, append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=")
	if out, err := compile.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	tool, err := os.ReadFile(filepath.Join(src, "tool"))
	if err != nil {
		t.Fatal(err)
	}

	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = dockerapi.DefaultSocket
	}
	docker := dockerapi.New(sock)
	t.Cleanup(docker.Close)
	inst := "itestshare" + strings.Repeat("0", 22)
	b := New(Config{Docker: docker, Instance: inst,
		Settings: func(context.Context) (Settings, error) {
			s := Defaults()
			s.CacheMB, s.MemoryMB = 1024, 512
			return s, nil
		},
		Policy: func(context.Context) (netpolicy.Policy, bool, error) { return netpolicy.Policy{}, true, nil }})
	var tags []string
	t.Cleanup(func() {
		short := inst[:12]
		_ = exec.Command("docker", "rm", "-f", "-v", "serverdock-buildkit-"+short).Run()
		_ = exec.Command("docker", "network", "rm", "serverdock-build-"+short).Run()
		_ = exec.Command("docker", "volume", "rm", CacheVolumeName(inst)).Run()
		for _, tag := range tags {
			_ = exec.Command("docker", "rmi", "-f", tag).Run()
		}
	})

	// build makes an upload of dockerfile and the tool for the service and returns /out.
	number := 0
	build := func(service int64, dockerfile string) string {
		t.Helper()
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for name, body := range map[string][]byte{"Dockerfile": []byte(dockerfile), "tool": tool} {
			if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o755, Size: int64(len(body))}); err != nil {
				t.Fatal(err)
			}
			_, _ = tw.Write(body)
		}
		_ = tw.Close()
		file := filepath.Join(t.TempDir(), "up.tar")
		if err := os.WriteFile(file, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		number++
		tag := ImageTag(service, number)
		tags = append(tags, tag)
		log := NewLogBuffer(nil)
		if _, err := b.Run(ctx, Request{Source: TarFile(file), Dockerfile: "Dockerfile", Tag: tag}, log, nil); err != nil {
			text, _ := log.Text()
			t.Fatalf("%v\n%s", err, text)
		}
		cid, err := exec.Command("docker", "create", tag, "x").Output()
		if err != nil {
			t.Fatal(err)
		}
		c := strings.TrimSpace(string(cid))
		defer func() { _ = exec.Command("docker", "rm", "-f", "-v", c).Run() }()
		out, err := exec.Command("docker", "cp", c+":/out", "-").Output()
		if err != nil {
			return ""
		}
		tr := tar.NewReader(bytes.NewReader(out))
		if _, err := tr.Next(); err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(tr)
		return string(got)
	}

	const head = "FROM scratch\nCOPY tool /tool\n"
	for _, mount := range []string{"type=cache,id=npm,target=/c", "type=cache,target=/c"} {
		put := head + `RUN --mount=` + mount + ` ["/tool","put","from the first app"]` + "\n"
		use := head + `RUN --mount=` + mount + ` ["/tool","use"]` + "\n"
		build(999991, put)
		// The first app builds the very step the second one will, so that only the cache
		// keys keep its layer from the second.
		if got := build(999991, use); got != "from the first app" {
			t.Fatalf("%s: an app's own cache is gone: %q", mount, got)
		}
		if got := build(999992, use); got != "nothing" {
			t.Errorf("%s: the second app got %q", mount, got)
		}
	}

	// A "# syntax=" line of an upload is not followed: a frontend of its own could name
	// any cache mount. Followed, this one could not be fetched and the build would fail.
	build(999991, "# syntax=frontend.invalid/own:1\n"+head)

	// The builder's clean-up finds the mounts of every namespace.
	du := func() string {
		out, _ := exec.Command("docker", "exec", "serverdock-buildkit-"+inst[:12], "buildctl", "--addr", buildkitSocket, "du", "-v").CombinedOutput()
		return string(out)
	}
	if !strings.Contains(du(), "exec.cachemount") {
		t.Fatalf("no cache mount to clear: %s", du())
	}
	if _, err := b.ClearCache(ctx); err != nil {
		t.Fatal(err)
	}
	if left := du(); strings.Contains(left, "exec.cachemount") {
		t.Errorf("cache mounts were left: %s", left)
	}
}
