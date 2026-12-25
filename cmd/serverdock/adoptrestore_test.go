package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Plan 0044, D (SHOULD 5): an archive from before an adoption knows nothing of the stopped
// old app, so a restore prints the commands that the adoption left beside the database.
func TestStateRestorePrintsTheCommandsOfAnAdoption(t *testing.T) {
	arch := makeArchive(t)
	data := newData(t)
	if err := os.MkdirAll(filepath.Join(data, "adoptions"), 0o700); err != nil {
		t.Fatal(err)
	}
	const command = "docker update --restart=always shop-web-1"
	if err := os.WriteFile(filepath.Join(data, "adoptions", "7.txt"), []byte("Adoption 7: shop into project shop.\n"+command+"\ndocker start shop-web-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runState(t, testPass+"\n", "restore", "--data", data, "--yes", arch)
	if code != 0 || !strings.Contains(out, command) || !strings.Contains(out, "docker start shop-web-1") {
		t.Fatalf("%d\n%s\n%s", code, out, errs)
	}
}
