package build

import (
	"bytes"
	"context"
	"errors"
	"io"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// reshaped is a good archive with old replaced by new in the manifest or the config, and
// every digest and size that follows from it made to fit.
func reshaped(t *testing.T, part func(*testArchive) *string, old, new string) testArchive {
	t.Helper()
	layer := "layer"
	a := newArchive(loadTag, layer, "sha256:"+sha(layer))
	was := a
	p := part(&a)
	if !strings.Contains(*p, old) {
		t.Fatalf("%q is not in %q", old, *p)
	}
	*p = strings.Replace(*p, old, new, 1)
	size := func(s string) string { return `","size":` + strconv.Itoa(len(s)) }
	if a.config != was.config {
		a.manifest = strings.Replace(a.manifest, sha(was.config)+size(was.config), sha(a.config)+size(a.config), 1)
		a.list = strings.Replace(a.list, sha(was.config), sha(a.config), 1)
	}
	if a.manifest != was.manifest {
		a.index = strings.Replace(a.index, sha(was.manifest)+size(was.manifest), sha(a.manifest)+size(a.manifest), 1)
	}
	return a
}

func TestRelayImageTakesNothingBuildKitDoesNotNeed(t *testing.T) {
	manifest := func(a *testArchive) *string { return &a.manifest }
	config := func(a *testArchive) *string { return &a.config }
	index := func(a *testArchive) *string { return &a.index }
	const gz = "application/vnd.oci.image.layer.v1.tar+gzip"
	long := func() testArchive {
		a := newArchive(loadTag, "layer", "sha256:"+sha("layer"))
		desc := a.manifest[strings.Index(a.manifest, `"layers":[`)+10 : len(a.manifest)-2]
		return reshaped(t, manifest, desc, strings.Repeat(desc+",", 127)+desc)
	}
	for name, c := range map[string]struct {
		a    testArchive
		want error
	}{
		"urls":                 {reshaped(t, manifest, `"mediaType":"`+gz+`"`, `"urls":["https://example.com/x"],"mediaType":"`+gz+`"`), errManifest},
		"a foreign layer":      {reshaped(t, manifest, gz, "application/vnd.docker.image.rootfs.foreign.diff.tar.gzip"), errManifest},
		"an encrypted layer":   {reshaped(t, manifest, gz, gz+"+encrypted"), errManifest},
		"a layer's wrong size": {reshaped(t, manifest, `"size":5}`, `"size":6}`), errManifest},
		"128 layers":           {long(), errManifest},
		"a reserved label":     {reshaped(t, config, `"os":"linux"`, `"os":"linux","config":{"Labels":{"serverdock.managed":"true"}}`), errLabel},
		"another processor":    {reshaped(t, config, runtime.GOARCH, "mips"), errPlatform},
		"another system":       {reshaped(t, config, `"linux"`, `"windows"`), errPlatform},
		"the manifest's size":  {reshaped(t, index, `","size":`, `","size":1`), errManifest},
	} {
		var out bytes.Buffer
		err := relayImage(context.Background(), &out, strings.NewReader(c.a.pack()), loadTag)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
		if got := entriesOf(out.String()); got["index.json"] != "" || got["manifest.json"] != "" {
			t.Errorf("%s: metadata reached Docker", name)
		}
	}

	// What passes of the builder's metadata is what was checked, and nothing beside it.
	a := newArchive(loadTag, "layer", "sha256:"+sha("layer"))
	a.list = strings.Replace(a.list, `"Config"`, `"Parent":"sha256:`+sha("p")+`","LayerSources":{},"Config"`, 1)
	a.index = strings.Replace(a.index, `"manifests":[{`, `"subject":{},"manifests":[{"platform":{"os":"linux"},`, 1)
	var out bytes.Buffer
	if err := relayImage(context.Background(), &out, strings.NewReader(a.pack()), loadTag); err != nil {
		t.Fatal(err)
	}
	got := entriesOf(out.String())
	for _, word := range []string{"Parent", "LayerSources", "subject", "platform"} {
		if strings.Contains(got["index.json"]+got["manifest.json"], word) {
			t.Errorf("%s went on to Docker", word)
		}
	}
}

// An agent does not unpack (ADR 0044): it still compares an uncompressed layer, which is
// its own diff ID.
func TestRelayWithoutUnpacking(t *testing.T) {
	other := "sha256:" + sha("other")
	for layer, want := range map[string]error{gzipped("files"): nil, "files": errLayer} {
		_, err := relay(context.Background(), io.Discard, strings.NewReader(newArchive(loadTag, layer, other).pack()), relayOptions{Tag: loadTag, Arch: runtime.GOARCH, MaxUnpacked: func() int64 { return 1 << 20 }})
		if !errors.Is(err, want) {
			t.Errorf("%q: %v, want %v", layer[:2], err, want)
		}
	}
}

// failingEnd gives the whole archive and then fails, as a build that breaks after it wrote.
type failingEnd struct{ r io.Reader }

var errLate = errors.New("the build failed")

func (f failingEnd) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if errors.Is(err, io.EOF) {
		err = errLate
	}
	return n, err
}

// The metadata goes on only when the source has ended well (D6).
func TestRelayImageWaitsForTheSourcesEnd(t *testing.T) {
	archive := newArchive(loadTag, "layer", "sha256:"+sha("layer")).pack()
	for name, c := range map[string]struct {
		src  io.Reader
		want error
	}{
		"a failure after the archive": {failingEnd{strings.NewReader(archive)}, errLate},
		"more than the padding":       {strings.NewReader(archive + strings.Repeat("\x00", drainMax+1024)), errTrailing},
	} {
		var out bytes.Buffer
		if err := relayImage(context.Background(), &out, c.src, loadTag); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if got := entriesOf(out.String()); got["index.json"] != "" {
			t.Errorf("%s: metadata reached Docker", name)
		}
	}
}

// Whatever the builder sends, relay does not panic, and Docker gets metadata only with a
// result, and only metadata that names this build.
func FuzzRelayImage(f *testing.F) {
	a := newArchive(loadTag, gzipped("files"), "sha256:"+sha("files"))
	f.Add([]byte(a.pack()))
	f.Add([]byte(newArchive(loadTag, "files", "sha256:"+sha("files")).pack()))
	f.Add([]byte(packFiles([][2]string{{"index.json", "{"}, {"manifest.json", "[]"}})))
	f.Fuzz(func(t *testing.T, in []byte) {
		var out bytes.Buffer
		_, err := relay(context.Background(), &out, bytes.NewReader(in), relayOptions{Tag: loadTag, Arch: runtime.GOARCH, Unpack: UnpackLayer, MaxUnpacked: func() int64 { return 1 << 20 }})
		got := entriesOf(out.String())
		if err != nil {
			if got["index.json"] != "" || got["manifest.json"] != "" {
				t.Fatalf("metadata with the error %v", err)
			}
			return
		}
		if checkNames("index.json", []byte(got["index.json"]), loadTag) != nil || checkNames("manifest.json", []byte(got["manifest.json"]), loadTag) != nil {
			t.Fatalf("index %q list %q", got["index.json"], got["manifest.json"])
		}
	})
}
