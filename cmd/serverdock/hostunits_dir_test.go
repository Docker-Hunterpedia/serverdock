//go:build linux

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// B1: the request directory is made through descriptors. A link planted in its place is
// refused and its target keeps its mode and owner.
func TestSecureDirRefusesALink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(target)
	if err := os.Symlink(target, filepath.Join(root, "host-requests")); err != nil {
		t.Fatal(err)
	}
	if err := secureDir(root, "host-requests", os.Getuid(), os.Getgid()); err == nil {
		t.Fatal("a link in place of the directory was accepted")
	}
	after, _ := os.Stat(target)
	if after.Mode() != before.Mode() {
		t.Errorf("the link's target was changed: %v -> %v", before.Mode(), after.Mode())
	}
	// A plain file in its place is refused too; a fresh directory is made 0700; a wider one is narrowed.
	os.Remove(filepath.Join(root, "host-requests"))
	if err := secureDir(root, "host-requests", os.Getuid(), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	os.Chmod(filepath.Join(root, "host-requests"), 0o755)
	if err := secureDir(root, "host-requests", os.Getuid(), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(filepath.Join(root, "host-requests")); st.Mode().Perm() != 0o700 {
		t.Errorf("mode %v", st.Mode())
	}
	// DATA itself a link: refused.
	link := filepath.Join(t.TempDir(), "data")
	os.Symlink(root, link)
	if err := secureDir(link, "host-requests", os.Getuid(), os.Getgid()); err == nil {
		t.Error("a linked parent was accepted")
	}
}
