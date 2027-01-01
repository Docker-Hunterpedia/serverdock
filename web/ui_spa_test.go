//go:build spa

package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// What only the public demo has (web/demo/markers.mjs, the same list). None of it may be in the program.
var demoMarkers = []string{"sd-demo-layer", "Demo with sample data. Nothing here is real", "This is the demo: nothing was changed", "Sample output of the demo", "demo-server", "nightly-report"}

func hasDemoCode(t *testing.T, name string, content []byte) {
	t.Helper()
	for _, m := range demoMarkers {
		if bytes.Contains(content, []byte(m)) {
			t.Errorf("%s has demo code: %q", name, m)
		}
	}
}

// The -tags spa build embeds the real app, and each script and style only compressed: both
// forms would make the program half a megabyte larger. The sizes are held by
// web/scripts/size-check.mjs, before the plain files are removed.
func TestSPABuildEmbedsTheApp(t *testing.T) {
	if UI != "spa" {
		t.Fatalf("UI = %q", UI)
	}
	idx, err := fs.ReadFile(FS(), "index.html")
	if err != nil || !strings.Contains(string(idx), "/_app/immutable/") {
		t.Fatalf("index.html is not the SvelteKit app: %v", err)
	}
	files := 0
	err = fs.WalkDir(FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if strings.HasSuffix(p, ".js") || strings.HasSuffix(p, ".css") {
			t.Errorf("%s is embedded uncompressed", p)
		}
		if !strings.HasSuffix(p, ".gz") {
			plain, err := fs.ReadFile(FS(), p)
			if err != nil {
				return err
			}
			hasDemoCode(t, p, plain)
			return nil
		}
		files++
		packed, err := fs.ReadFile(FS(), p)
		if err != nil {
			return err
		}
		zr, err := gzip.NewReader(bytes.NewReader(packed))
		if err != nil {
			return err
		}
		content, err := io.ReadAll(zr)
		if err != nil {
			return err
		}
		hasDemoCode(t, p, content)
		return nil
	})
	if err != nil || files < 50 {
		t.Fatalf("%d compressed files: %v", files, err)
	}
	// What index.html loads first is there.
	for _, m := range regexp.MustCompile(`"/(_app/immutable/[^"]+\.(?:js|css))"`).FindAllStringSubmatch(string(idx), -1) {
		if _, err := fs.Stat(FS(), m[1]+".gz"); err != nil {
			t.Error(err)
		}
	}
}
