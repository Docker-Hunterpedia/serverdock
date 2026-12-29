package front

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRead(t *testing.T) {
	for _, c := range []struct {
		name    string
		content string
		want    Mode
		odd     bool
	}{
		{"guest", "guest\n", Guest, false},
		{"guest without newline", "guest", Guest, false},
		{"front", "front\n", Front, false},
		{"empty", "", Front, true},
		{"other word", "Guest\n", Front, true},
		{"spaces", " guest\n", Front, true},
		{"two lines", "guest\nfront\n", Front, true},
		{"long", strings.Repeat("g", 4096), Front, true},
		{"binary", "\x00\x01guest", Front, true},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, Name), []byte(c.content), 0o600); err != nil {
			t.Fatal(err)
		}
		m, err := Read(dir)
		if m != c.want || (err != nil) != c.odd {
			t.Errorf("%s: %q %v, want %q odd=%v", c.name, m, err, c.want, c.odd)
		}
	}
}

func TestReadMissingIsFront(t *testing.T) {
	if m, err := Read(t.TempDir()); m != Front || err != nil {
		t.Fatalf("%q %v", m, err)
	}
}

func TestReadRefusesALinkAndAFolder(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "x")
	if err := os.WriteFile(target, []byte("guest\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, Name)); err != nil {
		t.Fatal(err)
	}
	if m, err := Read(dir); m != Front || err == nil {
		t.Fatalf("a link: %q %v", m, err)
	}
	dir = t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, Name), 0o700); err != nil {
		t.Fatal(err)
	}
	if m, err := Read(dir); m != Front || err == nil {
		t.Fatalf("a folder: %q %v", m, err)
	}
}

func TestWrite(t *testing.T) {
	dir := t.TempDir()
	for _, m := range []Mode{Guest, Front, Guest} {
		if err := Write(dir, m); err != nil {
			t.Fatal(err)
		}
		if got, err := Read(dir); got != m || err != nil {
			t.Fatalf("%q %v, want %q", got, err, m)
		}
	}
	if err := Write(dir, "other"); err == nil {
		t.Fatal("an unknown mode was written")
	}
}
