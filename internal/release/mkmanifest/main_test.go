package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
)

func realKeys(t *testing.T) func() (*release.KeySet, error) {
	a, b := releasetest.NewKey(t), releasetest.NewKey(t)
	ks, err := release.NewKeySet(a.PublicPEM, b.PublicPEM)
	if err != nil {
		t.Fatal(err)
	}
	return func() (*release.KeySet, error) { return ks, nil }
}

func artifacts(t *testing.T) string {
	dir := t.TempDir()
	for _, n := range release.AllowedNames() {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("content of "+n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestWritesTheManifestWhenKeysAreReal(t *testing.T) {
	dir := artifacts(t)
	var out, errb bytes.Buffer
	if code := run([]string{"--version", "0.1.0", "--floor", "0.1.0", "--dir", dir}, &out, &errb, realKeys(t)); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	b, err := os.ReadFile(filepath.Join(dir, "serverdock-release.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := release.ParseManifest(b); err != nil {
		t.Fatal(err)
	}
}

// Until real keys are committed a release cannot be made: the committed placeholders stop it.
func TestRefusesWhileTheCommittedKeysArePlaceholders(t *testing.T) {
	dir := artifacts(t)
	var out, errb bytes.Buffer
	code := run([]string{"--version", "0.1.0", "--floor", "0.1.0", "--dir", dir}, &out, &errb, func() (*release.KeySet, error) {
		return release.NewKeySet([]byte(release.PlaceholderMarker), []byte(release.PlaceholderMarker))
	})
	if code != 1 || !strings.Contains(errb.String(), "placeholders") {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "serverdock-release.txt")); err == nil {
		t.Fatal("a manifest was written")
	}
	// One real key and one placeholder is still refused: both slots must be set for a release.
	k := releasetest.NewKey(t)
	code = run([]string{"--version", "0.1.0", "--floor", "0.1.0", "--dir", dir}, &out, &errb, func() (*release.KeySet, error) {
		return release.NewKeySet(k.PublicPEM, []byte(release.PlaceholderMarker))
	})
	if code != 1 {
		t.Fatalf("exit %d", code)
	}
}

func TestUsageAndMissingArtifact(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(nil, &out, &errb, realKeys(t)); code != 2 {
		t.Errorf("no flags: exit %d", code)
	}
	dir := artifacts(t)
	os.Remove(filepath.Join(dir, "install.sh"))
	if code := run([]string{"--version", "0.1.0", "--floor", "0.1.0", "--dir", dir}, &out, &errb, realKeys(t)); code != 1 || !strings.Contains(errb.String(), "install.sh") {
		t.Errorf("missing artifact: exit %d %s", code, errb.String())
	}
}

func TestAgentFlagWritesTheAgentManifest(t *testing.T) {
	dir := t.TempDir()
	for _, n := range release.AgentAllowedNames() {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("content of "+n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var out, errb bytes.Buffer
	if code := run([]string{"--version", "0.1.0", "--floor", "0.1.0", "--dir", dir, "--agent"}, &out, &errb, realKeys(t)); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	b, err := os.ReadFile(filepath.Join(dir, release.AgentManifestName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := release.ParseAgentManifest(b); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "serverdock-release.txt")); err == nil {
		t.Error("--agent wrote the main manifest")
	}
}
