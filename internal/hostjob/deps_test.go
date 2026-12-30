package hostjob_test

import (
	"os/exec"
	"strings"
	"testing"
)

// The protocol, the lists and the record are what the agent and serverdock-host link too
// (plan 0062 D1): no database, no jobs or actions of the panel, no SSH library.
func TestProtocolDeps(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool")
	}
	out, err := exec.Command(goBin, "list", "-deps", "-f", "{{.ImportPath}}", ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	const mod = "github.com/Docker-Hunterpedia/serverdock/"
	for _, dep := range strings.Fields(string(out)) {
		for _, p := range []string{"modernc.org/sqlite", "golang.org/x/crypto/ssh", mod + "internal/store", mod + "internal/jobs",
			mod + "internal/actions", mod + "internal/hostpanel", mod + "internal/hostssh"} {
			if dep == p || strings.HasPrefix(dep, p+"/") {
				t.Errorf("hostjob links %s", dep)
			}
		}
	}
}
