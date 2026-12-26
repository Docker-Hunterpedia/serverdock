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
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// zeros is an endless run of zero bytes.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// The disk running low while Docker loads ends the load, and what Docker had written of it
// is freed again. Only with the containerd image store: the older one goes on with a load it
// has in full (seen on 25.0.5; NameMayAppear).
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
	least := before
	start := time.Now()
	// Says "full" as soon as Docker has written 200 MB.
	free := func(path string) (uint64, uint64, error) {
		f, _, err := diskFree(path)
		least = min(least, f)
		if err == nil && before-min(before, f) > 200<<20 {
			return 0, 0, nil
		}
		return f, 0, err
	}
	_, err = Load(ctx, c, strings.NewReader(archive), LoadOptions{Ref: tag, Arch: runtime.GOARCH, Free: free, diskAt: 50 * time.Millisecond})
	if !errors.Is(err, ErrLoadDiskFull) {
		t.Fatalf("after %s with %d MB written: %v", time.Since(start), (before-least)>>20, err)
	}
	if _, err := c.ImageInspect(ctx, tag); !errors.Is(err, dockerapi.ErrNotFound) {
		t.Errorf("the name is there: %v", err)
	}
	// Docker removes what it unpacked so far on its own time.
	var after uint64
	for range 120 {
		if after, _, err = diskFree(s.Root); err == nil && before-min(before, after) < 150<<20 {
			t.Logf("stopped after %d MB of %d; %d MB still held", (before-least)>>20, size>>20, (before-min(before, after))>>20)
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Errorf("%d MB are still held a minute after the cancel (up to %d MB were)", (before-min(before, after))>>20, (before-least)>>20)
}
