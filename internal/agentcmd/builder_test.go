package agentcmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

func TestBuilderOn(t *testing.T) {
	a := Agent{Prog: "serverdock-agent"}
	data := t.TempDir()
	run := func(euid int, args ...string) (int, string) {
		var out, errOut bytes.Buffer
		return a.builderMain(args, &out, &errOut, euid), out.String() + errOut.String()
	}
	if code, _ := run(0); code != 2 {
		t.Fatal("no verb")
	}
	if code, text := run(1000, "on", "--data", data); code == 0 || !strings.Contains(text, "root") {
		t.Fatalf("not root: %s", text)
	}
	if code, text := run(0, "on", "--data", data); code == 0 || !strings.Contains(text, "has run") {
		t.Fatalf("no instance: %s", text)
	}
	if err := os.WriteFile(filepath.Join(data, agent.InstanceFile), []byte(strings.Repeat("a", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _ := run(0, "on", "--data", data, "--memory", "1"); code == 0 {
		t.Fatal("limits out of range were taken")
	}
	code, text := run(0, "on", "--data", data, "--memory", "512", "--cpus", "500", "--cache", "1024")
	if code != 0 || !strings.Contains(text, "A folder you send is built on the panel's server") {
		t.Fatalf("%d %s", code, text)
	}
	l, on, err := agentops.ReadBuilder(data)
	if !on || err != nil || l != (agentops.BuilderLimits{MemoryMB: 512, CPUsMilli: 500, CacheMB: 1024}) {
		t.Fatalf("%+v %v %v", l, on, err)
	}
	if d := defaultLimits(); d.Settings().Validate() != nil {
		t.Fatalf("the defaults are not valid: %+v", d)
	}
}
