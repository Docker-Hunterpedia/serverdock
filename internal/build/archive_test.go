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
	"strconv"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func sha(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// testArchive is the parts of a docker archive of one image with one layer, as BuildKit
// writes it. A test changes a part and packs it.
type testArchive struct {
	layer, config, manifest, index, list string
	without                              []string // blobs left out
}

// newArchive has this layer blob and says in its config that it holds diffID.
func newArchive(tag, layer, diffID string) testArchive {
	desc := func(mediaType, body string) string {
		return `{"mediaType":"` + mediaType + `","digest":"sha256:` + sha(body) + `","size":` + strconv.Itoa(len(body))
	}
	a := testArchive{layer: layer, config: `{"architecture":"amd64","os":"linux","rootfs":{"type":"layers","diff_ids":["` + diffID + `"]}}`}
	a.manifest = `{"schemaVersion":2,"config":` + desc("application/vnd.oci.image.config.v1+json", a.config) +
		`},"layers":[` + desc("application/vnd.oci.image.layer.v1.tar+gzip", layer) + `}]}`
	a.index = `{"schemaVersion":2,"manifests":[` + desc("application/vnd.oci.image.manifest.v1+json", a.manifest) +
		`,"annotations":{"io.containerd.image.name":"` + tag + `","org.opencontainers.image.ref.name":"b3"}}]}`
	a.list = `[{"Config":"blobs/sha256/` + sha(a.config) + `","RepoTags":["` + tag + `"],"Layers":["blobs/sha256/` + sha(layer) + `"]}]`
	return a
}

// files are the archive's entries in BuildKit's order.
func (a testArchive) files() (out [][2]string) {
	for _, b := range []string{a.layer, a.config, a.manifest} {
		if !strings.Contains(strings.Join(a.without, " "), sha(b)) {
			out = append(out, [2]string{"blobs/sha256/" + sha(b), b})
		}
	}
	return append(out, [2]string{"index.json", a.index}, [2]string{"manifest.json", a.list}, [2]string{"oci-layout", "{}"})
}

func packFiles(files [][2]string) string {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, f := range files {
		_ = tw.WriteHeader(&tar.Header{Name: f[0], Mode: 0o644, Size: int64(len(f[1])), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(f[1]))
	}
	_ = tw.Close()
	return b.String()
}

func (a testArchive) pack() string { return packFiles(a.files()) }

func gzipped(s string) string {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.String()
}

func zstded(t *testing.T, s string) string {
	t.Helper()
	w, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	return string(w.EncodeAll([]byte(s), nil))
}

// Docker takes what an archive names but does not carry from its store, which holds every
// app's images. So does a layer ID it has: it then keeps that layer's files and drops the
// carried ones. Both are refused before the archive ends.
func TestRelayImageRefusesWhatTheArchiveDoesNotCarry(t *testing.T) {
	const tag = "serverdock.invalid/s7:b3"
	mine := strings.Repeat("this app's files ", 1000)
	theirs := "sha256:" + sha("another app's files")
	diff := "sha256:" + sha(mine)
	skippable := "\x50\x2a\x4d\x18\x04\x00\x00\x00abcd"
	layers := map[string]string{"plain": mine, "gzip": gzipped(mine), "gzip, two members": gzipped(mine[:100]) + gzipped(mine[100:]),
		"zstd": zstded(t, mine), "zstd with a skippable frame first": skippable + zstded(t, mine)}
	relay := func(files [][2]string) (string, error) {
		var out bytes.Buffer
		err := relayImage(context.Background(), &out, strings.NewReader(packFiles(files)), tag)
		return out.String(), err
	}
	for name, layer := range layers {
		good := newArchive(tag, layer, diff)
		out, err := relay(good.files())
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if out != good.pack() {
			t.Errorf("%s: the archive was changed on the way", name)
		}
		if _, err := relay(newArchive(tag, layer, theirs).files()); !errors.Is(err, errLayer) {
			t.Errorf("%s, a config that claims another layer's ID: %v", name, err)
		}
	}
	a := newArchive(tag, gzipped(mine), diff)
	without := func(blob string) testArchive { c := a; c.without = []string{sha(blob)}; return c }
	renamed := a.files()
	renamed[0][1] = gzipped("other bytes under the named digest")
	edit := func(part *string, old, new string) {
		if !strings.Contains(*part, old) {
			t.Fatalf("%q is not in %q", old, *part)
		}
		*part = strings.Replace(*part, old, new, 1)
	}
	listLayer, listConfig, twice, index, sub := a, a, a, a, a
	edit(&listLayer.list, sha(a.layer), sha("another layer"))
	edit(&listConfig.list, sha(a.config), sha("another config"))
	edit(&twice.config, `["`+diff+`"]`, `["`+diff+`","`+theirs+`"]`)
	edit(&index.index, "image.manifest.v1", "image.index.v1")
	edit(&sub.manifest, `"layers"`, `"manifests":[],"layers"`)
	// The names follow the changed bodies.
	for _, p := range []*testArchive{&twice, &sub} {
		p.manifest = strings.ReplaceAll(p.manifest, sha(a.config), sha(p.config))
		p.index = strings.ReplaceAll(p.index, sha(a.manifest), sha(p.manifest))
		p.list = strings.ReplaceAll(p.list, sha(a.config), sha(p.config))
	}
	for name, c := range map[string]struct {
		files [][2]string
		want  error
	}{
		"no layer":                          {without(a.layer).files(), errMissing},
		"no config":                         {without(a.config).files(), errMissing},
		"no manifest":                       {without(a.manifest).files(), errMissing},
		"other bytes under the right name":  {renamed, errBlob},
		"manifest.json names another layer": {listLayer.files(), errManifest},
		"manifest.json, another config":     {listConfig.files(), errManifest},
		"more layer IDs than layers":        {twice.files(), errManifest},
		"an index for the manifest":         {index.files(), errManifest},
		"further manifests in the manifest": {sub.files(), errManifest},
		"a layer that cannot be unpacked":   {newArchive(tag, "\x1f\x8b\x08 not gzip", diff).files(), errLayer},
		"bytes after the compressed layer":  {newArchive(tag, gzipped(mine)+"trailing", diff).files(), errLayer},
	} {
		out, err := relay(c.files)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
		// Docker never got a manifest to act on.
		for tr := tar.NewReader(strings.NewReader(out)); ; {
			h, err := tr.Next()
			if err != nil {
				if errors.Is(err, io.EOF) && strings.HasSuffix(out, strings.Repeat("\x00", 1024)) {
					t.Errorf("%s: the archive was ended", name)
				}
				break
			}
			if h.Name == "index.json" || h.Name == "manifest.json" {
				t.Errorf("%s: %s reached Docker", name, h.Name)
			}
		}
	}
}

// Unpacking a small layer can go on for very long; the end of the context ends it.
func TestRelayImageStopsUnpackingWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a := newArchive("serverdock.invalid/s7:b3", gzipped("x"), "sha256:"+sha("x"))
	if err := relayImage(ctx, io.Discard, strings.NewReader(a.pack()), "serverdock.invalid/s7:b3"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// "docker.io/<tag>" is another image than the tag, whose host has a dot: one that the tag
// neither finds nor removes.
func TestRelayImageTakesOnlyTheExactName(t *testing.T) {
	const tag = "serverdock.invalid/s7:b3"
	a := newArchive(tag, "layer", "sha256:"+sha("layer"))
	for name, change := range map[string]func(*testArchive){
		"RepoTags": func(c *testArchive) { c.list = strings.Replace(c.list, `["`+tag, `["docker.io/`+tag, 1) },
		"the image name": func(c *testArchive) {
			c.index = strings.Replace(c.index, `image.name":"`, `image.name":"docker.io/`, 1)
		},
		"the ref name": func(c *testArchive) {
			c.index = strings.Replace(c.index, `ref.name":"b3`, `ref.name":"docker.io/`+tag, 1)
		},
	} {
		c := a
		change(&c)
		if err := relayImage(context.Background(), io.Discard, strings.NewReader(c.pack()), tag); !errors.Is(err, errForeignName) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
