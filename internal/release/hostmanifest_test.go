package release

import (
	"os"
	"testing"
)

// The helper's manifest is its own: no parser takes another's file.
func TestHostManifest(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{NameHostAMD64, NameHostARM64} {
		if err := os.WriteFile(dir+"/"+n, []byte(n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b, err := GenerateHost("0.5.0", "0.4.0", dir)
	if err != nil {
		t.Fatal(err)
	}
	m, err := ParseHostManifest(b)
	if err != nil || m.Version != "0.5.0" || m.Floor != "0.4.0" {
		t.Fatalf("%+v %v", m, err)
	}
	if _, ok := m.Find(HostBinaryName("linux", "arm64")); !ok {
		t.Error("no arm64")
	}
	if _, err := ParseManifest(b); err == nil {
		t.Error("the panel's parser took it")
	}
	if _, err := ParseAgentManifest(b); err == nil {
		t.Error("the agent's parser took it")
	}
}
