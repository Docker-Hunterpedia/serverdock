//go:build integration

package build

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// zeros is an endless run of zero bytes.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// The disk running low while Docker loads ends the load. Docker keeps what it had unpacked
// under a lease, and from Docker 29.9 the command the message names frees it. Only with the
// containerd image store: the older one goes on with a load it has in full (seen on 25.0.5;
// NameMayAppear).
// It measures the free space of the whole machine, so CI runs it alone.
func TestRealCancelledLoadStopsAndFreesSpace(t *testing.T) {
	if out, err := exec.Command("docker", "info").CombinedOutput(); err != nil {
		t.Skipf("docker is not available: %v: %s", err, out)
	}
	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = dockerapi.DefaultSocket
	}
	c := dockerapi.New(sock)
	t.Cleanup(c.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s, err := c.ImageStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Containerd {
		t.Skip("Docker's older image store does not stop a load it has in full")
	}
	// A layer of one 1.5 GB file of zeros: a few MB compressed.
	const size = 1500 << 20
	var packed bytes.Buffer
	diff := sha256.New()
	zw := gzip.NewWriter(&packed)
	tw := tar.NewWriter(io.MultiWriter(zw, diff))
	if err := tw.WriteHeader(&tar.Header{Name: "big", Mode: 0o644, Size: size, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(tw, zeros{}, size); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(tw.Close(), zw.Close()); err != nil {
		t.Fatal(err)
	}
	layer := packed.String()
	const tag = "serverdock.invalid/s999934:b3"
	t.Cleanup(func() { _ = c.ImageUntag(context.Background(), tag) })
	archive := newArchive(tag, layer, "sha256:"+hex.EncodeToString(diff.Sum(nil))).pack()

	before, _, err := diskFree(s.Root)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex // Load asks from two goroutines
	least := before
	start := time.Now()
	// Says "full" as soon as Docker has written 200 MB.
	free := func(path string) (uint64, uint64, error) {
		f, _, err := diskFree(path)
		mu.Lock()
		defer mu.Unlock()
		least = min(least, f)
		if err == nil && before-min(before, f) > 200<<20 {
			return 0, 0, nil
		}
		return f, 0, err
	}
	written := func() uint64 {
		mu.Lock()
		defer mu.Unlock()
		return (before - least) >> 20
	}
	_, err = Load(ctx, c, strings.NewReader(archive), LoadOptions{Ref: tag, Arch: runtime.GOARCH, Free: free, diskAt: 50 * time.Millisecond})
	if !errors.Is(err, ErrLoadDiskFull) {
		t.Fatalf("after %s with %d MB written: %v", time.Since(start), written(), err)
	}
	if _, err := c.ImageInspect(ctx, tag); !errors.Is(err, dockerapi.ErrNotFound) {
		t.Errorf("the name is there: %v", err)
	}
	if !strings.Contains(err.Error(), "docker image prune") {
		t.Errorf("the message does not say how to free what is left: %v", err)
	}
	if w := written(); w > 1000 {
		t.Errorf("the load went on: %d MB written", w)
	}
	// Before 29.9 an image load has no lease that prune drops (moby's LoadImage takes one
	// only since then), so there is nothing to free by any Docker command.
	engine, _, err := c.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var major, minor int
	if _, err := fmt.Sscanf(engine, "%d.%d", &major, &minor); err != nil {
		t.Fatalf("engine version %q: %v", engine, err)
	}
	if major < 29 || major == 29 && minor < 9 {
		t.Logf("stopped after %d MB of %d; Docker %s keeps it for up to a day", written(), size>>20, engine)
		return
	}
	// The filter matches no image, so only what no image holds goes.
	if out, err := exec.Command("docker", "image", "prune", "-f", "--filter", "label=serverdock.invalid.none").CombinedOutput(); err != nil {
		t.Fatalf("docker image prune: %v: %s", err, out)
	}
	var after uint64
	for range 120 {
		if after, _, err = diskFree(s.Root); err == nil && before-min(before, after) < 150<<20 {
			t.Logf("stopped after %d MB of %d; %d MB still held", written(), size>>20, (before-min(before, after))>>20)
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Errorf("%d MB are still held a minute after docker image prune (up to %d MB were)", (before-min(before, after))>>20, written())
}
