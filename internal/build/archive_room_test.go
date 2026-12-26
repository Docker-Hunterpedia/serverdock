package build

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func roomRelay(layer, raw string, max int64) error {
	_, err := relay(context.Background(), io.Discard, strings.NewReader(newArchive(loadTag, layer, "sha256:"+sha(raw)).pack()),
		relayOptions{Tag: loadTag, Arch: runtime.GOARCH, Unpack: UnpackLayer, MaxUnpacked: func() int64 { return max }})
	return err
}

// need is what Docker writes: files at their full length, in blocks of 4 KiB.
func need(t *testing.T, raw string) (n int64) {
	tr := tar.NewReader(strings.NewReader(raw))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return n
		}
		if err != nil {
			t.Fatal(err)
		}
		n += (h.Size + 4095) / 4096 * 4096
		if h.Size == 0 {
			n += 4096
		}
	}
}

func TestRelayCountsSparseFiles(t *testing.T) {
	dir := t.TempDir()
	f, _ := os.Create(filepath.Join(dir, "big"))
	_ = f.Truncate(1 << 40)
	_ = f.Close()
	for _, format := range []string{"posix", "gnu"} {
		raw, err := exec.Command("tar", "-C", dir, "-S", "--format="+format, "-cf", "-", "big").Output()
		if err != nil {
			t.Fatal(err)
		}
		if err := roomRelay(gzipped(string(raw)), string(raw), 10<<20); !errors.Is(err, errTooLarge) {
			t.Errorf("%s: layer of %d bytes, files of %d GB, limit 10 MB: %v", format, len(raw), need(t, string(raw))>>30, err)
		}
	}
}

func TestRelayCountsEntries(t *testing.T) {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for i := range 20000 {
		_ = tw.WriteHeader(&tar.Header{Name: "d/" + sha(string(rune(i)))[:20], Typeflag: tar.TypeDir, Mode: 0o755})
	}
	_ = tw.Close()
	raw := b.String()
	if err := roomRelay(gzipped(raw), raw, 11<<20); !errors.Is(err, errTooLarge) {
		t.Errorf("stream %d MB, on disk %d MB, archive %d KB, limit 11 MB: %v", len(raw)>>20, need(t, raw)>>20, len(gzipped(raw))>>10, err)
	}
}

// The archive lies on the same disk while Docker unpacks it.
func TestRelayCountsTheArchive(t *testing.T) {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	_ = tw.WriteHeader(&tar.Header{Name: "f", Typeflag: tar.TypeReg, Mode: 0o644, Size: 8 << 20})
	_, _ = tw.Write(make([]byte, 8<<20))
	_ = tw.Close()
	raw := b.String()
	if err := roomRelay(raw, raw, 10<<20); !errors.Is(err, errTooLarge) {
		t.Errorf("8 MB archive + 8 MB unpacked with 10 MB of room: %v", err)
	}
}
