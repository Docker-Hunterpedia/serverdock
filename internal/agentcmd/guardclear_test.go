package agentcmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Joining another hub clears the saved policies (plan 0040): its service numbers are others.
func TestClearPolicies(t *testing.T) {
	data := t.TempDir()
	dir := filepath.Join(data, agentops.GuardDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "1.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := clearPolicies(data); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("%v", err)
	}
	if err := clearPolicies(data); err != nil {
		t.Error("nothing to remove is no error:", err)
	}
}
