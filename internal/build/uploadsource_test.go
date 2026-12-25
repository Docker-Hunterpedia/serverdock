package build

import (
	"archive/tar"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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
	for _, want := range []string{"--opt build-arg:BUILDKIT_CACHE_MOUNT_NS=u7", "--opt cmdline=builtin", "--opt add-hosts=sd-cache-u7.invalid=127.0.0.1",
		"--source-policy-file " + uploadPolicyPath} {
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

// oneFileUpload is an archive with a Dockerfile of the given text.
func oneFileUpload(t *testing.T, dockerfile string) Source {
	t.Helper()
	name := filepath.Join(t.TempDir(), "u.tar")
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "Dockerfile", Mode: 0o644, Size: int64(len(dockerfile))}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write([]byte(dockerfile))
	_ = tw.Close()
	_ = f.Close()
	return TarFile(name)
}

func upReq(t *testing.T, dockerfile string) Request {
	return Request{Source: oneFileUpload(t, dockerfile), Dockerfile: "Dockerfile", Tag: "serverdock.invalid/s7:b3"}
}

// execNumber is the place of the first exec whose arguments hold want, or -1.
func execNumber(f *fakeDocker, want string) int {
	return slices.IndexFunc(f.execs, func(argv []string) bool { return strings.Contains(strings.Join(argv, " "), want) })
}

func TestAnUploadStartsTheBuilderAnewAndForgetsEarlierFolders(t *testing.T) {
	f := &fakeDocker{tar: imageTar("serverdock.invalid/s7:b3")}
	b := newTestBuilder(f, netpolicy.Policy{})
	b.cfg.idleStop = time.Hour
	run := func() error {
		f.execs = nil
		_, err := b.Run(context.Background(), upReq(t, "FROM scratch\n"), NewLogBuffer(nil), nil)
		return err
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if f.removes != 0 {
		t.Fatalf("nothing ran, yet %d containers were removed", f.removes)
	}
	// The container still runs, with whatever an earlier build left in it: it goes.
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if f.stops != 1 || f.removes != 1 || f.creates != 2 {
		t.Errorf("stops %d, removes %d, creates %d", f.stops, f.removes, f.creates)
	}
	prune, build := execNumber(f, "prune --filter type==source.local"), execNumber(f, " build ")
	if prune < 0 || build < prune {
		t.Errorf("prune at %d, build at %d: %v", prune, build, f.execs)
	}
	if i := execNumber(f, uploadPolicyPath+" sh "+uploadPolicy); i < 0 || i > build {
		t.Errorf("the policy file was not written before the build: %v", f.execs)
	}

	// Every failure on the way refuses the build.
	f.pruneCode = 1
	if err := run(); err == nil || !strings.Contains(err.Error(), "nothing was built") || execNumber(f, " build ") >= 0 {
		t.Errorf("a failed prune: %v %v", err, f.execs)
	}
	f.pruneCode, f.running, f.stopErr = 0, true, errors.New("no")
	if err := run(); err == nil || !strings.Contains(err.Error(), "nothing was built") || len(f.execs) != 0 {
		t.Errorf("a container that does not stop: %v %v", err, f.execs)
	}
}

// Were a second build ever counted on the container, an upload would not end it.
func TestAnUploadBesideARunningBuildIsRefused(t *testing.T) {
	f := &fakeDocker{tar: imageTar("serverdock.invalid/s7:b3")}
	b := newTestBuilder(f, netpolicy.Policy{})
	_, release, err := b.acquire(context.Background(), Defaults(), NewLogBuffer(nil), false)
	if err != nil {
		t.Fatal(err)
	}
	defer release(false)
	_, err = b.Run(context.Background(), upReq(t, "FROM scratch\n"), NewLogBuffer(nil), nil)
	if err == nil || !strings.Contains(err.Error(), "another build is running") || f.removes != 0 || execNumber(f, " build ") >= 0 {
		t.Errorf("%v, %d removes, %v", err, f.removes, f.execs)
	}
}

func TestAnUploadsBuildSaysWhatIsNotFollowedAndNotAllowed(t *testing.T) {
	f := &fakeDocker{buildCode: 1, buildOut: `ERROR: source "git://example.com/p.git#main" denied by policy: source denied by policy` + "\n"}
	log := NewLogBuffer(nil)
	_, err := newTestBuilder(f, netpolicy.Policy{}).Run(context.Background(), upReq(t, "# syntax=docker/dockerfile:1.7\nFROM scratch\n"), log, nil)
	if err == nil || !strings.Contains(err.Error(), "may not do") || strings.Contains(err.Error(), "policy") {
		t.Errorf("a denied source: %v", err)
	}
	if text, _ := log.Text(); !strings.Contains(text, "The line `# syntax=docker/dockerfile:1.7` is ignored") {
		t.Errorf("no word of the syntax line: %s", text)
	}
}
