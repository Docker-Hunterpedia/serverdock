package main

import (
	"os/exec"
	"strings"
	"testing"
)

// TestShippedBinariesImportNoTestSupport (plan 0036 step 1): the two shipped binaries link neither
// internal/testbin nor internal/testpebble, the packages that build and run test binaries and
// reach for the test hooks. It skips when the go tool is unavailable.
func TestShippedBinariesImportNoTestSupport(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool")
	}
	const mod = "github.com/Docker-Hunterpedia/serverdock/"
	for _, pkg := range []string{"./cmd/serverdock", "./cmd/serverdock-agent"} {
		cmd := exec.Command(goBin, "list", "-deps", "-f", "{{.ImportPath}}", pkg)
		cmd.Dir = "../.."
		out, err := cmd.Output()
		if err != nil {
			t.Skipf("go list %s: %v", pkg, err)
		}
		for _, dep := range strings.Fields(string(out)) {
			if dep == mod+"internal/testbin" || dep == mod+"internal/testpebble" {
				t.Errorf("%s links %s", pkg, dep)
			}
		}
	}
}
