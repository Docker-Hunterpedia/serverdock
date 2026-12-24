package build

import (
	"archive/tar"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestRefuseLinksOnThePathsOfTheBuild(t *testing.T) {
	name := filepath.Join(t.TempDir(), "u.tar")
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	for _, h := range []tar.Header{
		{Typeflag: tar.TypeDir, Name: "real/"},
		{Typeflag: tar.TypeReg, Name: "real/Dockerfile"},
		{Typeflag: tar.TypeSymlink, Name: "app", Linkname: "real"},
		{Typeflag: tar.TypeSymlink, Name: "real/Dockerfile.prod", Linkname: "Dockerfile"},
		{Typeflag: tar.TypeSymlink, Name: "a", Linkname: "real"},
	} {
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = f.Close()
	for _, c := range []struct {
		dir, file string
		ok        bool
	}{
		{"", "real/Dockerfile", true},
		{"real", "real/Dockerfile", true},
		{"app", "app/Dockerfile", false},
		{"", "app/Dockerfile", false},
		{"real", "real/Dockerfile.prod", false},
		{"ap", "ap/Dockerfile", true}, // only whole parts of a path
	} {
		if err := refuseLinks(context.Background(), TarFile(name), c.dir, c.file); (err == nil) != c.ok {
			t.Errorf("%q %q: %v", c.dir, c.file, err)
		}
	}
}
