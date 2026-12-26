//go:build linux

package build

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// What checking an image archive costs, beside copying it (the relay before the check):
//
//	SD_MEASURE=1 go test -run TestMeasureArchiveCheck -v ./internal/build
//
// Needs about 1.2 GB of free space in TMPDIR. "files" is this machine's own /usr, so that
// the layer compresses as programs do; "random" does not compress.
func TestMeasureArchiveCheck(t *testing.T) {
	if os.Getenv("SD_MEASURE") != "1" {
		t.Skip("set SD_MEASURE=1 to measure")
	}
	const tag = "serverdock.invalid/s7:b3"
	for _, c := range []struct {
		name, content, compression string
		mb                         int64
	}{
		{"150 MB of files, gzip", "files", "gzip", 150},
		{"500 MB of files, gzip", "files", "gzip", 500},
		{"500 MB random, gzip", "random", "gzip", 500},
		{"150 MB of files, zstd", "files", "zstd", 150},
	} {
		path, size := measuredArchive(t, tag, c.content, c.compression, c.mb<<20)
		check := measureRelay(t, path, func(dst io.Writer, src io.Reader) error {
			return relayImage(context.Background(), dst, src, tag)
		})
		plain := measureRelay(t, path, copyTar)
		round := func(d time.Duration) time.Duration { return d.Round(10 * time.Millisecond) }
		t.Logf("%s: archive %d MiB; copy %s (CPU %s), +%.1f MiB; checked %s (CPU %s), +%.1f MiB", c.name, size>>20,
			round(plain.time), round(plain.cpu), plain.mib, round(check.time), round(check.cpu), check.mib)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

func copyTar(dst io.Writer, src io.Reader) error {
	tr, tw := tar.NewReader(src), tar.NewWriter(dst)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return tw.Close()
		}
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.Copy(tw, tr); err != nil {
			return err
		}
	}
}

type measured struct {
	time time.Duration
	cpu  time.Duration // of the whole process: what a busy machine does not stretch
	mib  float64       // the highest resident memory above what was there before
}

func cpuTime(t *testing.T) time.Duration {
	t.Helper()
	var u syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
		t.Fatal(err)
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// measureRelay is the median time and the highest memory of three runs over the file.
func measureRelay(t *testing.T, path string, relay func(io.Writer, io.Reader) error) (m measured) {
	t.Helper()
	status := func(key string) float64 {
		b, err := os.ReadFile("/proc/self/status")
		if err != nil {
			t.Fatal(err)
		}
		_, after, _ := strings.Cut(string(b), key+":")
		kb, _ := strconv.ParseFloat(strings.Fields(after)[0], 64)
		return kb / 1024
	}
	var times, cpus []time.Duration
	for range 3 {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		debug.FreeOSMemory()
		if err := os.WriteFile("/proc/self/clear_refs", []byte("5"), 0); err != nil {
			t.Fatal(err)
		}
		before := status("VmRSS")
		start, used := time.Now(), cpuTime(t)
		if err := relay(io.Discard, f); err != nil {
			t.Fatal(err)
		}
		times, cpus = append(times, time.Since(start)), append(cpus, cpuTime(t)-used)
		m.mib = max(m.mib, status("VmHWM")-before)
		_ = f.Close()
	}
	slices.Sort(times)
	slices.Sort(cpus)
	m.time, m.cpu = times[1], cpus[1]
	return m
}

// measuredArchive writes an archive of one layer of about n bytes before compression.
func measuredArchive(t *testing.T, tag, content, compression string, n int64) (string, int64) {
	t.Helper()
	dir := t.TempDir()
	layer, err := os.Create(filepath.Join(dir, "layer"))
	if err != nil {
		t.Fatal(err)
	}
	blob, diff := sha256.New(), sha256.New()
	var zw io.WriteCloser = gzip.NewWriter(io.MultiWriter(layer, blob))
	if compression == "zstd" {
		if zw, err = zstd.NewWriter(io.MultiWriter(layer, blob)); err != nil {
			t.Fatal(err)
		}
	}
	tw := tar.NewWriter(io.MultiWriter(zw, diff))
	add := func(name string, size int64, r io.Reader) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: size, Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.CopyN(tw, r, size); err != nil {
			t.Fatal(err)
		}
	}
	if content == "random" {
		add("blob", n, rand.Reader)
	} else {
		left := n
		for i := 0; left > 0 && i < 10; i++ { // /usr again where it is smaller than n
			_ = filepath.WalkDir("/usr", func(p string, d fs.DirEntry, err error) error {
				if left <= 0 {
					return fs.SkipAll
				}
				if err != nil || !d.Type().IsRegular() {
					return nil
				}
				f, err := os.Open(p)
				if err != nil {
					return nil
				}
				defer func() { _ = f.Close() }()
				st, err := f.Stat()
				if err != nil {
					return nil
				}
				size := min(st.Size(), left)
				add(fmt.Sprintf("%d%s", i, p), size, f)
				left -= size
				return nil
			})
		}
	}
	if err := errors.Join(tw.Close(), zw.Close()); err != nil {
		t.Fatal(err)
	}
	st, err := layer.Stat()
	if err != nil {
		t.Fatal(err)
	}
	digest := hex.EncodeToString(blob.Sum(nil))
	// The manifests of a small stand-in, with the big layer's digest and size in them.
	a := newArchive(tag, "stand-in", "sha256:"+hex.EncodeToString(diff.Sum(nil)))
	a.manifest = strings.Replace(a.manifest, `"digest":"sha256:`+sha("stand-in")+`","size":8`, `"digest":"sha256:`+digest+`","size":`+strconv.FormatInt(st.Size(), 10), 1)
	a.index = strings.Replace(a.index, sha(newArchive(tag, "stand-in", "sha256:"+hex.EncodeToString(diff.Sum(nil))).manifest), sha(a.manifest), 1)
	a.list = strings.Replace(a.list, sha("stand-in"), digest, 1)
	path := filepath.Join(dir, "archive.tar")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	w := tar.NewWriter(out)
	entry := func(name string, size int64, r io.Reader) {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: size, Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(w, r); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := layer.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	entry("blobs/sha256/"+digest, st.Size(), layer)
	for _, f := range a.files()[1:] {
		entry(f[0], int64(len(f[1])), strings.NewReader(f[1]))
	}
	if err := errors.Join(w.Close(), layer.Close(), os.Remove(layer.Name())); err != nil {
		t.Fatal(err)
	}
	size, err := out.Stat()
	if err != nil {
		t.Fatal(err)
	}
	return path, size.Size()
}
