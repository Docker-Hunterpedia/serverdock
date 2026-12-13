package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAgentRefusesSymlinkedIdentityDirAndLooseKeyMode(t *testing.T) {
	euid := os.Geteuid()
	data := t.TempDir()
	real := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(data, IdentityDir)); err != nil {
		t.Fatal(err)
	}
	if _, err := identityDir(data, euid, true); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlinked dir: %v", err)
	}
	data2 := t.TempDir()
	dir, err := identityDir(data2, euid, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadIdentity(data2, euid, time.Now()); err == nil || !strings.Contains(err.Error(), "chmod 700") {
		t.Fatalf("loose dir: %v", err)
	}
	_ = os.Chmod(dir, 0o700)
	key := filepath.Join(dir, identityKey)
	if err := os.WriteFile(key, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadIdentity(data2, euid, time.Now()); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("loose key: %v", err)
	}
	if _, _, err := LoadIdentity(data2, euid+1, time.Now()); err == nil {
		t.Fatal("another user's identity accepted")
	}
}

func TestWriteExclRefusesExistingAndSymlink(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f")
	if err := writeExcl(p, []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeExcl(p, []byte("b"), 0o600); err == nil {
		t.Fatal("overwrote an existing file")
	}
	l := filepath.Join(dir, "l")
	_ = os.Symlink(filepath.Join(dir, "target"), l)
	if err := writeExcl(l, []byte("c"), 0o600); err == nil {
		t.Fatal("wrote through a symlink")
	}
}

func TestEnrollURL(t *testing.T) {
	for in, want := range map[string]string{
		"wss://hub.example:7443/agent/connect?id=x": "https://hub.example:7443/agent/enroll",
		"ws://127.0.0.1:7443/agent/connect":         "http://127.0.0.1:7443/agent/enroll",
	} {
		if got := enrollURL(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}
