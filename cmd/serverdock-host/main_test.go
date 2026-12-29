package main

import (
	"io"
	"os/exec"
	"strings"
	"testing"
)

func TestCommands(t *testing.T) {
	missing := t.TempDir() + "/socket"
	for args, want := range map[string]int{"selfcheck": 0, "version": 0, "ping": 1, "on": 2, "": 2} {
		if got := run(strings.Fields(args), io.Discard, io.Discard, missing); got != want {
			t.Errorf("%q: %d", args, got)
		}
	}
}

// Root runs this program: it links no database, nothing of the panel and no SSH library, so
// the code for keys, the terminal, folders and repair cannot be in it (plan 0062 D1, D2).
func TestDeps(t *testing.T) {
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
		for _, p := range []string{"modernc.org/sqlite", "golang.org/x/crypto/ssh", "github.com/caddyserver/", mod + "internal/store",
			mod + "internal/jobs", mod + "internal/actions", mod + "internal/hostpanel", mod + "internal/hostssh", mod + "cmd/serverdock/"} {
			if dep == p || strings.HasPrefix(dep, strings.TrimSuffix(p, "/")+"/") {
				t.Errorf("serverdock-host links %s", dep)
			}
		}
	}
}
