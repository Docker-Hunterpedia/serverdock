//go:build releasetestkeys

package release

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
)

// asOwner makes the file's owner the one the helper requires: a test runs as an ordinary user, so "root" is the
// test's own uid, and a file of another owner is made by a root test run (chown) or is skipped.
func asOwner(t *testing.T) {
	t.Helper()
	old := requiredOwnerUID
	requiredOwnerUID = uint32(os.Getuid())
	t.Cleanup(func() { requiredOwnerUID = old })
}

func TestReadRootOwnedFileJudgesTheDescriptor(t *testing.T) {
	asOwner(t)
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	if err := os.WriteFile(good, []byte("step\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, err := ReadRootOwnedFile(good, 64); err != nil || string(b) != "step\n" {
		t.Fatalf("a regular file of the right owner: %q %v", b, err)
	}
	if _, err := ReadRootOwnedFile(filepath.Join(dir, "missing"), 64); err == nil {
		t.Fatal("a missing file was read")
	}
	if _, err := ReadRootOwnedFile(good, 3); err == nil {
		t.Fatal("a file over the size cap was read")
	}
	for _, mode := range []os.FileMode{0o666, 0o664, 0o646} {
		p := filepath.Join(dir, "w"+mode.String())
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadRootOwnedFile(p, 64); err == nil {
			t.Fatalf("a file with mode %v was read", mode)
		}
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRootOwnedFile(link, 64); err == nil {
		t.Fatal("a symbolic link was followed")
	}
	if _, err := ReadRootOwnedFile(dir, 64); err == nil {
		t.Fatal("a directory was read")
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRootOwnedFile(fifo, 64); err == nil { // and it must not block either
		t.Fatal("a FIFO was read")
	}
}

func TestReadRootOwnedFileRefusesAnotherOwner(t *testing.T) {
	// requiredOwnerUID is left at root: an ordinary test user's file is somebody else's. As root, hand the file to nobody.
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(p, 65534, 65534); err != nil {
			t.Skip("cannot chown here: " + err.Error())
		}
	}
	if _, err := ReadRootOwnedFile(p, 64); err == nil {
		t.Fatal("a file not owned by root was read")
	}
}

// The key file fallback refuses what the helper refuses (no keys at all, so every verification fails), and a path
// named by the variable gets the same check when the process is root.
func TestTestKeysFileFallbackRefusesAnUntrustworthyFile(t *testing.T) {
	asOwner(t)
	t.Setenv(TestKeysEnv, "")
	old := defaultTestKeysFile
	t.Cleanup(func() { defaultTestKeysFile = old })
	k := releasetest.NewKey(t)
	dir := t.TempDir()

	real := filepath.Join(dir, "real.pem")
	if err := os.WriteFile(real, k.PublicPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	defaultTestKeysFile = filepath.Join(dir, "link.pem")
	if err := os.Symlink(real, defaultTestKeysFile); err != nil {
		t.Fatal(err)
	}
	if ks, ok := testKeyOverride(); !ok || len(ks.Keys) != 0 {
		t.Fatalf("a symbolic link at the default path must give an empty set, got %v %+v", ok, ks)
	}

	defaultTestKeysFile = filepath.Join(dir, "open.pem")
	if err := os.WriteFile(defaultTestKeysFile, k.PublicPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(defaultTestKeysFile, 0o666); err != nil {
		t.Fatal(err)
	}
	if ks, ok := testKeyOverride(); !ok || len(ks.Keys) != 0 {
		t.Fatalf("a world-writable file must give an empty set, got %v %+v", ok, ks)
	}

	defaultTestKeysFile = filepath.Join(dir, "big.pem")
	if err := os.WriteFile(defaultTestKeysFile, []byte(strings.Repeat("x", maxTestKeysSize+1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if ks, ok := testKeyOverride(); !ok || len(ks.Keys) != 0 {
		t.Fatalf("an oversized file must give an empty set, got %v %+v", ok, ks)
	}

	// The variable's path: judged only for root (the unit tests run as an ordinary user and use a temporary file).
	open := filepath.Join(dir, "env-open.pem")
	if err := os.WriteFile(open, k.PublicPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o666); err != nil {
		t.Fatal(err)
	}
	t.Setenv(TestKeysEnv, open)
	ks, ok := testKeyOverride()
	if os.Geteuid() == 0 {
		if !ok || len(ks.Keys) != 0 {
			t.Fatalf("root must refuse a world-writable variable path, got %v %+v", ok, ks)
		}
	} else if !ok || len(ks.Keys) != 1 {
		t.Fatalf("a non-root process reads the variable's path as before, got %v %+v", ok, ks)
	}
}
