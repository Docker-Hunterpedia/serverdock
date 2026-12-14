package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

func TestVersionAndHelp(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"version"}, &out, &errb); code != 0 || out.String() != "serverdock-agent dev\n" {
		t.Fatalf("%d %q", code, out.String())
	}
	out.Reset()
	if code := run([]string{"help"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "enroll") {
		t.Fatalf("%d %q", code, out.String())
	}
	// The worker agent has no proxy flag, and no shared token flag.
	if code := run([]string{"--proxy", "--server", "ws://127.0.0.1/agent/connect"}, &out, &errb); code != 2 {
		t.Errorf("--proxy: %d", code)
	}
}

// TestAgentFloorMatchesManifest: the slim binary carries the floor the release stamps (the same
// -X main.floor as the main binary), and it is the floor of the agent manifest made from the
// same build/FLOOR (plan 0032 D4).
func TestAgentFloorMatchesManifest(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool")
	}
	raw, err := os.ReadFile("../../build/FLOOR")
	if err != nil {
		t.Fatal(err)
	}
	floor := strings.TrimSpace(string(raw))
	inner, err := os.ReadFile("../../build/release-inner.sh")
	if err != nil {
		t.Fatal(err)
	}
	wantFlags := `-ldflags "-s -w -X main.version=$VERSION_STAMP -X main.floor=$FLOOR"`
	i := strings.Index(string(inner), "./cmd/serverdock-agent")
	if i < 0 || !strings.Contains(string(inner)[:i], wantFlags) {
		t.Fatal("release-inner.sh must build the slim agent with the same -X main.version and -X main.floor as the main binary")
	}
	bin := filepath.Join(t.TempDir(), "agent")
	build := exec.Command(goBin, "build", "-trimpath", "-ldflags", "-s -w -X main.version=0.1.0 -X main.floor="+floor, "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	out, err := exec.Command(bin, "version", "--json").Output()
	if err != nil {
		t.Fatal(err)
	}
	var v struct{ Version, Floor string }
	if err := json.Unmarshal(out, &v); err != nil {
		t.Fatal(err)
	}
	art := t.TempDir()
	for _, n := range release.AgentAllowedNames() {
		os.WriteFile(filepath.Join(art, n), []byte(n), 0o644)
	}
	mb, err := release.GenerateAgent(v.Version, floor, art)
	if err != nil {
		t.Fatal(err)
	}
	m, err := release.ParseAgentManifest(mb)
	if err != nil {
		t.Fatal(err)
	}
	if v.Floor != m.Floor || v.Floor != floor || v.Version != m.Version {
		t.Fatalf("binary says %+v, manifest says version %s floor %s, build/FLOOR %s", v, m.Version, m.Floor, floor)
	}
}
