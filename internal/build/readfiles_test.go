package build

import (
	"archive/tar"
	"bytes"
	"os"
	"strings"
	"testing"
)

func lockTar(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for name, body := range entries {
		h := &tar.Header{Name: name, Typeflag: tar.TypeReg, Size: int64(len(body)), Mode: 0o644}
		if strings.HasSuffix(name, "/") {
			h.Typeflag, h.Size = tar.TypeDir, 0
		}
		if to, ok := strings.CutPrefix(body, "-> "); ok {
			h.Typeflag, h.Size, h.Linkname, body = tar.TypeSymlink, 0, to, ""
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// The app's file and the root's file of one name are kept apart.
func TestFilesFromOutput(t *testing.T) {
	names := []string{"package-lock.json", "yarn.lock", "go.mod", "Cargo.lock"}
	out, err := filesFromOutput(bytes.NewReader(lockTar(t, map[string]string{
		"out/": "", "out/app/": "", "out/root/": "", "out/app/package-lock.json": "APP", "out/root/package-lock.json": "ROOT",
		"out/root/yarn.lock": "-> /etc/passwd", "out/app/go.mod": strings.Repeat("x", MaxLockBytes+1),
	})), names, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range out {
		key := f.Name
		if f.Root {
			key = "root/" + key
		}
		got[key] = f.Why
		if f.Path != "" {
			b, err := os.ReadFile(f.Path)
			if err != nil {
				t.Fatal(err)
			}
			got[key] = string(b)
		}
	}
	want := map[string]string{"package-lock.json": "APP", "root/package-lock.json": "ROOT", "root/yarn.lock": FileNotPlain, "go.mod": FileTooLarge}
	if len(got) != len(want) {
		t.Fatal(got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %q, want %q", k, got[k], v)
		}
	}
	for _, bad := range []string{"out/app/passwd", "etc/passwd", "out/package-lock.json"} {
		if _, err := filesFromOutput(bytes.NewReader(lockTar(t, map[string]string{bad: "x"})), names, t.TempDir()); err == nil {
			t.Error(bad, "is accepted")
		}
	}
}

func TestReadRepoFilesNeedsACommit(t *testing.T) {
	b := &Builder{}
	if _, err := b.ReadRepoFiles(t.Context(), Request{Ref: "main"}, "", []string{"go.mod"}, t.TempDir(), NewLogBuffer(nil)); err != ErrNoCommit {
		t.Fatal(err)
	}
}
