package agentcmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/reqlog"
)

// Joining another hub clears the saved policies and request logs (plan 0040): its service
// numbers are others.
func TestClearPolicies(t *testing.T) {
	data := t.TempDir()
	dirs := []string{filepath.Join(data, agentops.GuardDir), filepath.Join(data, reqlog.Dir, "1")}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "1.log"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if removed, err := clearPolicies(data); err != nil || !removed {
		t.Fatal(removed, err)
	}
	for _, dir := range append(dirs, filepath.Join(data, reqlog.Dir)) {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s: %v", dir, err)
		}
	}
	if removed, err := clearPolicies(data); err != nil || removed {
		t.Error("nothing to remove is no error:", removed, err)
	}
}
