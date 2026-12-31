package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
)

// Tests of the root wrapper that need no container: its paths are moved into a test directory and
// the line that hands a non-root caller to the installed program is taken out. Nothing else changes.

// movedWrapper is one wrapper text installed in a directory, with a release key of its own.
type movedWrapper struct {
	t                    *testing.T
	root, script         string
	data, cli, keys, run string
	key                  releasetest.Key
}

const movedProgram = "#!/bin/sh\necho ran\n"

func newMovedWrapper(t *testing.T, text string) *movedWrapper {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the wrapper needs the tools of Linux")
	}
	for _, tool := range []string{"sh", "openssl", "sha256sum", "stat", "timeout"} {
		requireTool(t, tool)
	}
	root := t.TempDir()
	w := &movedWrapper{t: t, root: root, script: filepath.Join(root, "serverdock"), data: filepath.Join(root, "data"),
		cli: filepath.Join(root, "cli"), keys: filepath.Join(root, "keys"), run: filepath.Join(root, "run"), key: releasetest.NewKey(t)}
	move := func(from, to string) {
		if !strings.Contains(text, from) {
			t.Fatalf("the wrapper changed: it has no %q", from)
		}
		text = strings.ReplaceAll(text, from, to)
	}
	move("[ \"$(id -u)\" -eq 0 ] || exec \"$BIN\" \"$@\"\n", "")
	move("\nDATA=/var/lib/serverdock\n", "\nDATA="+w.data+"\n")
	move("\nCLI=/var/lib/serverdock-cli\n", "\nCLI="+w.cli+"\n")
	move("\nKEYS=/etc/serverdock/keys\n", "\nKEYS="+w.keys+"\n")
	move("/etc/serverdock/floor", filepath.Join(root, "floor"))
	move("= 0:700 ]", fmt.Sprintf("= %d:700 ]", os.Getuid()))
	text = strings.ReplaceAll(text, "find /run ", "find "+w.run+" ")
	text = strings.ReplaceAll(text, "mktemp -d /run/", "mktemp -d "+w.run+"/")
	// The tests may run as root: no command may still name a real path.
	real := regexp.MustCompile(`(^|[ ="(])(/run|/var/lib/serverdock|/etc/serverdock)([ /")]|$)`)
	for _, l := range strings.Split(text, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "#") && real.MatchString(l) {
			t.Fatalf("a path of the real host is left: %s", l)
		}
	}
	for _, d := range []string{filepath.Join(w.data, "bin"), w.cli, w.keys, w.run} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	w.write(w.script, []byte(text))
	w.write(filepath.Join(w.keys, keyIDOf(t, w.key)+".pem"), w.key.PublicPEM)
	w.write(filepath.Join(w.data, "bin", "serverdock"), []byte(movedProgram))
	return w
}

func (w *movedWrapper) write(path string, b []byte) {
	w.t.Helper()
	if err := os.WriteFile(path, b, 0o700); err != nil {
		w.t.Fatal(err)
	}
}

// runs signs file, puts it where a release manifest lies, and says whether the wrapper started the
// installed program.
func (w *movedWrapper) runs(file []byte) bool {
	w.t.Helper()
	m := filepath.Join(w.data, "bin", "serverdock-release-0.3.0.txt")
	w.write(m, file)
	w.write(m+".sig", w.key.Sign(w.t, file))
	if err := os.RemoveAll(filepath.Join(w.cli, "cache")); err != nil {
		w.t.Fatal(err)
	}
	out, err := exec.Command("sh", w.script, "x").CombinedOutput()
	ran := err == nil && string(out) == "ran\n"
	if !ran && !strings.Contains(string(out), "does not match a signed manifest") {
		w.t.Fatalf("the wrapper stopped for another reason: %v: %s", err, out)
	}
	return ran
}

// movedManifestLines are the lines of a manifest, without its first line, that list movedProgram.
func movedManifestLines() []string {
	a := hostArch()
	return []string{"version 0.3.0", "floor 0.0.0",
		fmt.Sprintf("file serverdock-linux-%s linux %s %d %s", a, a, len(movedProgram), sha256hex([]byte(movedProgram)))}
}

func signedFile(first string, lines ...string) []byte {
	return []byte(first + "\n" + strings.Join(lines, "\n") + "\n")
}

// The kind of file on the first line is exact, the format number is free (ADR 0017).
func TestWrapperReadsOnlyAManifest(t *testing.T) {
	w := newMovedWrapper(t, wrapperScript)
	lines := movedManifestLines()
	const kind = "serverdock-release-manifest "
	for _, first := range []string{release.HeaderLine, kind + "2", kind + "10"} {
		if !w.runs(signedFile(first, lines...)) {
			t.Errorf("a signed manifest that starts with %q was refused", first)
		}
	}
	for _, first := range []string{release.NewsHeaderLine, release.AgentHeaderLine, kind + "1x", kind + "1 ", kind + "1\t",
		kind + "1\r", kind, strings.TrimSpace(kind), release.NewsHeaderLine + "\x00" + release.HeaderLine, " " + release.HeaderLine, "x" + release.HeaderLine, ""} {
		if w.runs(signedFile(first, lines...)) {
			t.Errorf("a signed file that starts with %q was taken as a manifest", first)
		}
	}
}

// The wrapper of v0.2.1 stays on a host that updates from the dashboard, and it does not look at the
// first line. So no news file that can be made may hold a line it takes. testdata holds its text.
func TestNoNewsFileIsAManifestForV021(t *testing.T) {
	old, err := os.ReadFile("testdata/wrapper-v0.2.1.sh")
	if err != nil {
		t.Fatal(err)
	}
	w := newMovedWrapper(t, string(old))
	lines := movedManifestLines()
	// The controls: this copy starts the program for a manifest, and it judges lines, not the header.
	if !w.runs(signedFile(release.HeaderLine, lines...)) || !w.runs(signedFile(release.NewsHeaderLine, lines...)) {
		t.Fatal("the copy of the old wrapper does not work here")
	}
	version, file := lines[0], lines[2]
	var items []string
	for _, l := range []string{version, file} {
		items = append(items, l, " "+l, "- "+l, "\u2013 "+l, "`"+l+"`", "**"+l+"**", "["+l+"](x)", "x\n"+l, "x\r"+l, "See "+l)
	}
	var accepted int
	try := func(news []byte, err error) {
		if err != nil || news == nil {
			return
		}
		accepted++
		if w.runs(news) {
			t.Errorf("the wrapper of v0.2.1 takes this news file as a manifest:\n%s", news)
		}
	}
	for _, item := range items {
		try(release.MarshalNews("0.3.0", []string{item}))
		try(release.MarshalNews("0.3.0", []string{version, item}))
		for _, log := range []string{"**What you get.**\n\n- " + item + "\n- " + file, "**What you get.** " + item} {
			try(release.NewsFromChangelog([]byte("## v0.3.0\n\n"+log+"\n"), "0.3.0"))
		}
	}
	if accepted == 0 {
		t.Fatal("no news file was accepted, so nothing was tried")
	}
}

func TestWrapperSweepsOnlyItsOwnFolders(t *testing.T) {
	w := newMovedWrapper(t, wrapperScript)
	old := time.Now().Add(-2 * time.Hour)
	want := map[string]bool{ // is it still there after a run
		filepath.Join(w.run, "tmp.x"):                true,
		filepath.Join(w.run, "serverdock-cli.left"):  false,
		filepath.Join(w.cli, "tmp.left"):             false,
		filepath.Join(w.cli, "serverdock-cli.other"): true,
	}
	for p := range want {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if !w.runs(signedFile(release.HeaderLine, movedManifestLines()...)) {
		t.Fatal("a signed manifest was refused")
	}
	for p, stays := range want {
		if _, err := os.Stat(p); (err == nil) != stays {
			t.Errorf("%s: still there = %v, want %v", strings.TrimPrefix(p, w.root), err == nil, stays)
		}
	}
}
