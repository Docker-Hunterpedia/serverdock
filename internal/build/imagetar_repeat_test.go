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
	"strconv"
	"strings"
	"testing"
)

func secTar(names ...string) string {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, n := range names {
		_ = tw.WriteHeader(&tar.Header{Name: n, Typeflag: tar.TypeReg, Mode: 0o644, Size: 1 << 20})
		_, _ = tw.Write(make([]byte, 1<<20))
	}
	_ = tw.Close()
	return b.String()
}

// One carried layer named 100 times: Docker unpacks each, since each has its own chain ID.
func TestSecRepeatedLayer(t *testing.T) {
	raw := secTar("f")
	layer := gzipped(raw)
	a := newArchive(loadTag, layer, "sha256:"+sha(raw))
	was := a
	desc := a.manifest[strings.Index(a.manifest, `"layers":[`)+10 : strings.LastIndex(a.manifest, "]")]
	a.manifest = strings.Replace(a.manifest, desc, strings.Repeat(desc+",", 99)+desc, 1)
	d := `"sha256:` + sha(raw) + `"`
	a.config = strings.Replace(a.config, d, strings.Repeat(d+",", 99)+d, 1)
	l := `"blobs/sha256/` + sha(layer) + `"`
	a.list = strings.Replace(a.list, l, strings.Repeat(l+",", 99)+l, 1)
	size := func(s string) string { return `","size":` + strconv.Itoa(len(s)) }
	a.manifest = strings.Replace(a.manifest, sha(was.config)+size(was.config), sha(a.config)+size(a.config), 1)
	a.list = strings.Replace(a.list, sha(was.config), sha(a.config), 1)
	a.index = strings.Replace(a.index, sha(was.manifest)+size(was.manifest), sha(a.manifest)+size(a.manifest), 1)
	_, err := relay(context.Background(), io.Discard, strings.NewReader(a.pack()), relayOptions{Tag: loadTag, Arch: runtime.GOARCH, Unpack: UnpackLayer, MaxUnpacked: func() int64 { return 10 << 20 }})
	if !errors.Is(err, errTooLarge) {
		t.Errorf("100 x 1 MB unpacked, limit 10 MB: %v", err)
	}
}

func secSparse(t *testing.T, args ...string) string {
	dir := t.TempDir()
	f, _ := os.Create(filepath.Join(dir, "{big"))
	_ = f.Truncate(1 << 40)
	_ = f.Close()
	raw, err := exec.Command("tar", append([]string{"-C", dir, "-S", "-cf", "-", "{big"}, args...)...).Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A sparse file is counted at its full length however its entry is named: a name that begins
// with "{", so that the blob looks like JSON, and an absolute or parent path.
func TestSecSparseHidden(t *testing.T) {
	for name, raw := range map[string]string{
		"json-like": secSparse(t, "--format=gnu"),
		"parent":    secSparse(t, "--format=posix", "--transform=s,^,../../,", "-P"),
		"absolute":  secSparse(t, "--format=posix", "--transform=s,^,/,", "-P"),
	} {
		t.Logf("%s begins %q", name, raw[:6])
		for _, l := range []string{raw, gzipped(raw)} {
			if err := roomRelay(l, raw, 10<<20); !errors.Is(err, errTooLarge) {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
}
