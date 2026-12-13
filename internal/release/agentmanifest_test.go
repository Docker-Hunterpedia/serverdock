package release

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fixtureArtifacts writes the four main artifacts (and optionally the two agent binaries) with
// fixed bytes, so the manifests made from them are the same every run.
func fixtureArtifacts(t *testing.T, agents bool) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		NameAMD64: "amd64 program", NameARM64: "arm64 program", NameInstaller: "#!/bin/sh\n", NameDockerKey: "key",
	}
	if agents {
		files[NameAgentAMD64] = "amd64 agent"
		files[NameAgentARM64] = "arm64 agent"
	}
	for n, c := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestMainManifestFormatUnchanged: the main manifest is the previous release's, byte for byte
// (plan 0032 D4): the same list of names, and a golden manifest made from fixed artifacts.
func TestMainManifestFormatUnchanged(t *testing.T) {
	want := []string{"serverdock-linux-amd64", "serverdock-linux-arm64", "install.sh", "docker.asc"}
	if got := AllowedNames(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("AllowedNames changed: %v", got)
	}
	if HeaderLine != "serverdock-release-manifest 1" {
		t.Fatalf("header changed: %q", HeaderLine)
	}
	got, err := Generate("0.1.0", "0.1.0", fixtureArtifacts(t, true)) // agent binaries beside them change nothing
	if err != nil {
		t.Fatal(err)
	}
	golden, err := os.ReadFile("testdata/main-manifest.golden")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, golden) {
		t.Fatalf("the main manifest changed:\n%s\nwant:\n%s", got, golden)
	}
}

// TestPreviousParserAcceptsNewMainManifest runs the previous release's parser source (copied
// under testdata/prevparser) over the manifest this code generates: an older hub must keep
// reading it.
func TestPreviousParserAcceptsNewMainManifest(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool")
	}
	dir := t.TempDir()
	for _, n := range []string{"manifest.go", "semver.go"} {
		b, err := os.ReadFile(filepath.Join("testdata", "prevparser", n+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, n), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module prevparser\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	harness := `package release

import (
	"os"
	"testing"
)

func TestPrev(t *testing.T) {
	b, err := os.ReadFile(os.Getenv("MANIFEST"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseManifest(b); err != nil {
		t.Fatal(err)
	}
}
`
	if err := os.WriteFile(filepath.Join(dir, "prev_test.go"), []byte(harness), 0o644); err != nil {
		t.Fatal(err)
	}
	mainM, err := Generate("0.2.0", "0.1.0", fixtureArtifacts(t, true))
	if err != nil {
		t.Fatal(err)
	}
	agentM, err := GenerateAgent("0.2.0", "0.1.0", fixtureArtifacts(t, true))
	if err != nil {
		t.Fatal(err)
	}
	run := func(name string, m []byte, wantOK bool) {
		mp := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(mp, m, 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(goBin, "test", "-count=1", "-run", "TestPrev", ".")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "MANIFEST="+mp, "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local")
		out, err := cmd.CombinedOutput()
		if (err == nil) != wantOK {
			t.Errorf("%s: previous parser ok=%v, want %v\n%s", name, err == nil, wantOK, out)
		}
	}
	run("main.txt", mainM, true)
	run("agent.txt", agentM, false) // an old hub never sees the agent manifest, and would refuse it
}

func TestAgentManifestRefusedByMainParser(t *testing.T) {
	dir := fixtureArtifacts(t, true)
	am, err := GenerateAgent("0.2.0", "0.1.0", dir)
	if err != nil {
		t.Fatal(err)
	}
	mm, err := Generate("0.2.0", "0.1.0", dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseManifest(am); err == nil {
		t.Error("the main parser accepted an agent manifest")
	}
	if _, err := ParseAgentManifest(mm); err == nil {
		t.Error("the agent parser accepted a main manifest")
	}
	m, err := ParseAgentManifest(am)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.FindAgent("linux", "arm64"); !ok || len(m.Files) != 2 {
		t.Errorf("%+v", m)
	}
	// An agent manifest may list only the agent names; a main name in it is refused.
	bad := strings.Replace(string(am), NameAgentAMD64, NameAMD64, 1)
	if _, err := ParseAgentManifest([]byte(bad)); err == nil {
		t.Error("a main binary name in an agent manifest")
	}
	// Round trip and canonical order.
	again, err := m.MarshalAgent()
	if err != nil || !bytes.Equal(again, am) {
		t.Errorf("round trip: %v", err)
	}
	if got := AgentAllowedNames(); strings.Join(got, ",") != "serverdock-agent-linux-amd64,serverdock-agent-linux-arm64" {
		t.Errorf("%v", got)
	}
}

func TestGenerateAgentNeedsBothBinaries(t *testing.T) {
	if _, err := GenerateAgent("0.2.0", "0.1.0", fixtureArtifacts(t, false)); err == nil {
		t.Error("an agent manifest without agent binaries")
	}
}
