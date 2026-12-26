package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestRenewAndRekeyHooksOnlyInTesthookBuilds (plan 0046 E1, E5): a build without the testhooks tag
// compiles neither hook file, and no file it does compile names a hook variable of theirs.
func TestRenewAndRekeyHooksOnlyInTesthookBuilds(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool")
	}
	files := func(tags string) map[string]string {
		cmd := exec.Command(goBin, "list", "-tags", tags, "-f", `{{$d := .Dir}}{{range .GoFiles}}{{$d}}/{{.}}{{"\n"}}{{end}}`, "./cmd/serverdock", "./internal/deploy", "./internal/build")
		cmd.Dir = "../.."
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list -tags %q: %v", tags, err)
		}
		m := map[string]string{}
		for _, f := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			m[filepath.Base(filepath.Dir(f))+"/"+filepath.Base(f)] = f
		}
		return m
	}
	shipped, hooked := files("nobadger,nomysql,nopgx"), files("testhooks,nobadger,nomysql,nopgx")
	for _, f := range []string{"deploy/renewhook_on.go", "serverdock/rekeyhook_on.go", "build/testhook_git_on.go", "serverdock/porthook_on.go"} {
		if _, ok := shipped[f]; ok {
			t.Errorf("a shipped build compiles %s", f)
		}
		if _, ok := hooked[f]; !ok {
			t.Errorf("the testhooks build lacks %s", f)
		}
	}
	for name, path := range shipped {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range []string{"SERVERDOCK_TESTHOOK_RENEW", "SERVERDOCK_TESTHOOK_REKEY", "SERVERDOCK_TESTHOOK_GIT_URL", "SERVERDOCK_TESTHOOK_PORT_PEER"} {
			if strings.Contains(string(b), v) {
				t.Errorf("%s, part of a shipped build, names %s", name, v)
			}
		}
	}
}
