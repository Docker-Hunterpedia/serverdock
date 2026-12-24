package build

import (
	"archive/tar"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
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

// An upload follows no "# syntax=" line, and its RUN steps have cache keys of its app
// (uploadshare_integration_test.go proves both with the real builder).
func TestAnUploadsArgvKeepsItApart(t *testing.T) {
	argv, err := Request{Source: TarFile("x.tar"), Dockerfile: "Dockerfile", Tag: ImageTag(7, 3)}.Argv()
	if err != nil {
		t.Fatal(err)
	}
	got := " " + strings.Join(argv, " ") + " "
	for _, want := range []string{"--opt build-arg:BUILDKIT_CACHE_MOUNT_NS=s7", "--opt cmdline=builtin", "--opt add-hosts=sd-cache-s7.invalid=127.0.0.1"} {
		if !strings.Contains(got, " "+want+" ") {
			t.Errorf("%q is missing in %s", want, got)
		}
	}
}

// The build itself asks about the paths it is run with, before anything is unpacked.
func TestAnUploadBehindALinkIsNotBuilt(t *testing.T) {
	name := filepath.Join(t.TempDir(), "u.tar")
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	for _, h := range []tar.Header{{Typeflag: tar.TypeReg, Name: "real/Dockerfile"}, {Typeflag: tar.TypeSymlink, Name: "Dockerfile", Linkname: "real/Dockerfile"}} {
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = f.Close()
	docker := &fakeDocker{}
	_, err = newTestBuilder(docker, netpolicy.Policy{}).Run(context.Background(),
		Request{Source: TarFile(name), Dockerfile: "Dockerfile", Tag: ImageTag(7, 3)}, NewLogBuffer(nil), func(string) {})
	if err == nil || !strings.Contains(err.Error(), "behind, a link") || docker.stdin != nil {
		t.Fatalf("%v, %d bytes sent to the builder", err, len(docker.stdin))
	}
}
