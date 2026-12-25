package build

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// A folder of a repository is built the way C1 proved: ServerDock's own Dockerfile as the
// context, the repository's folder as the named context "src", and no user text in the
// command that writes the file.
func TestFolderBuild(t *testing.T) {
	f := &fakeDocker{getent: "140.82.112.3    STREAM github.com\n", tar: imageTar("serverdock.invalid/s7:b3")}
	b := newTestBuilder(f, netpolicy.Policy{})
	r := req(t)
	r.Commit, r.Folder = strings.Repeat("a", 40), "site/public"
	r.Dockerfile, r.ContextDir = "", "ignored"
	if _, err := b.Run(context.Background(), r, NewLogBuffer(nil), nil); err != nil {
		t.Fatal(err)
	}
	prepare := slices.IndexFunc(f.execs, func(a []string) bool { return a[0] == "sh" })
	build := slices.IndexFunc(f.execs, func(a []string) bool { return len(a) > 3 && a[3] == "build" })
	if prepare < 0 || build < prepare {
		t.Fatalf("execs %q", f.execs)
	}
	if got := f.execs[prepare][2]; got != "mkdir -p /tmp/sd-src && printf '%s' 'FROM scratch\nCOPY --from=src / /site/\n' > /tmp/sd-src/Dockerfile" {
		t.Fatalf("prepare %q", got)
	}
	want := []string{"buildctl", "--addr", buildkitSocket, "build", "--progress", "plain", "--frontend", "dockerfile.v0",
		"--local", "dockerfile=/tmp/sd-src", "--local", "context=/tmp/sd-src",
		"--opt", "context:src=https://github.com/acme/app.git#" + r.Commit + ":site/public",
		"--opt", "build-arg:BUILDKIT_CACHE_MOUNT_NS=s7",
		"--output", "type=docker,name=serverdock.invalid/s7:b3"}
	if !slices.Equal(f.execs[build], want) {
		t.Fatalf("argv\n got %q\nwant %q", f.execs[build], want)
	}
	// A folder that would leave the repository or read as an option is refused before.
	for _, dir := range []string{"../x", "-x", "a#b", "a:b", "/etc"} {
		r.Folder = dir
		if _, err := r.Argv(); err == nil {
			t.Errorf("folder %q accepted", dir)
		}
	}
	// A builder that cannot be prepared starts no build.
	f = &fakeDocker{getent: "140.82.112.3    STREAM github.com\n", prepareCode: 1}
	r.Folder = "dist"
	if _, err := newTestBuilder(f, netpolicy.Policy{}).Run(context.Background(), r, NewLogBuffer(nil), nil); err == nil ||
		slices.ContainsFunc(f.execs, func(a []string) bool { return len(a) > 3 && a[3] == "build" }) {
		t.Fatalf("err %v, execs %q", err, f.execs)
	}
}
