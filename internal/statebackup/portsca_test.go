package statebackup

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/portca"
)

// The key of the database CA is in no state backup (plan 0043, D).
func TestStateArchiveLeavesThePortsCAOut(t *testing.T) {
	data := t.TempDir()
	if _, err := portca.Open(data); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(data, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	snap := filepath.Join(data, "snap")
	for _, f := range []string{snap, filepath.Join(data, "keys", "master")} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	if err := writeTar(&buf, data, snap, Facts{}); err != nil {
		t.Fatal(err)
	}
	var names []string
	for r := tar.NewReader(&buf); ; {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(r)
		if strings.Contains(h.Name, portca.Dir) || bytes.Contains(body, []byte("PRIVATE KEY")) {
			t.Error("the archive holds", h.Name)
		}
		names = append(names, h.Name)
	}
	if len(names) != 3 {
		t.Error(names)
	}
}
