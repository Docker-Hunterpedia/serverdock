//go:build releasetestkeys

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadKillAfterIgnoresAFileThatIsNotRootOwnedAndPrivate(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "kill-after")
	if _, ok := readKillAfter(p); ok {
		t.Fatal("a missing file named a step")
	}
	if err := os.WriteFile(p, []byte("binary\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	step, ok := readKillAfter(p)
	if os.Geteuid() == 0 {
		if !ok || step != "binary" {
			t.Fatalf("a root-owned 0644 file: %q %v", step, ok)
		}
	} else if ok {
		t.Fatal("a file owned by another user than root was honoured")
	}
	if err := os.Chmod(p, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, ok := readKillAfter(p); ok {
		t.Fatal("a world-writable file was honoured")
	}
	// A symlink is not followed.
	if err := os.WriteFile(filepath.Join(dir, "real"), []byte("binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if _, ok := readKillAfter(filepath.Join(dir, "link")); ok {
		t.Fatal("a symlink was followed")
	}
}

func TestInstallTestHookIsSilentWithoutTheFile(t *testing.T) {
	old := killAfterFile
	killAfterFile = filepath.Join(t.TempDir(), "none")
	defer func() { killAfterFile = old }()
	e := &installEnv{}
	installTestHook(e)
	if e.Hook != nil {
		t.Fatal("a hook was installed with no file")
	}
}
