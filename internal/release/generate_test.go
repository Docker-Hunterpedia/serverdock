package release

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeArtifacts(t *testing.T, dir string) {
	t.Helper()
	for i, n := range AllowedNames() {
		if err := os.WriteFile(filepath.Join(dir, n), bytes.Repeat([]byte{byte('a' + i)}, 100+i), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGenerateIsCanonicalAndRepeatable(t *testing.T) {
	dir := t.TempDir()
	writeArtifacts(t, dir)
	a, err := Generate("0.1.0", "0.1.0", dir)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Generate("0.1.0", "0.1.0", dir)
	if !bytes.Equal(a, b) {
		t.Fatal("the same artifacts must give the same manifest bytes")
	}
	m, err := ParseManifest(a)
	if err != nil {
		t.Fatal(err)
	}
	f, _ := m.Find(NameARM64)
	if f.Size != 101 || f.SHA256 != SumHex(bytes.Repeat([]byte{'b'}, 101)) {
		t.Fatalf("%+v", f)
	}
	// One changed byte changes the manifest.
	os.WriteFile(filepath.Join(dir, NameInstaller), []byte("x"), 0o644)
	c, _ := Generate("0.1.0", "0.1.0", dir)
	if bytes.Equal(a, c) {
		t.Fatal("a changed artifact did not change the manifest")
	}
}

func TestGenerateRefusals(t *testing.T) {
	dir := t.TempDir()
	writeArtifacts(t, dir)
	if _, err := Generate("v0.1.0", "0.1.0", dir); err == nil {
		t.Error("a version with a leading v")
	}
	if _, err := Generate("0.1.0", "0.2.0", dir); err == nil {
		t.Error("a floor above the version")
	}
	os.Remove(filepath.Join(dir, NameDockerKey))
	if _, err := Generate("0.1.0", "0.1.0", dir); err == nil || !strings.Contains(err.Error(), NameDockerKey) {
		t.Errorf("a missing artifact must be named: %v", err)
	}
	// A link in place of a file, an empty file.
	os.Symlink(filepath.Join(dir, NameInstaller), filepath.Join(dir, NameDockerKey))
	if _, err := Generate("0.1.0", "0.1.0", dir); err == nil {
		t.Error("a symbolic link was accepted as an artifact")
	}
	os.Remove(filepath.Join(dir, NameDockerKey))
	os.WriteFile(filepath.Join(dir, NameDockerKey), nil, 0o644)
	if _, err := Generate("0.1.0", "0.1.0", dir); err == nil {
		t.Error("an empty artifact")
	}
}
