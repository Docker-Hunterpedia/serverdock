package main

import (
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// slimSymbols is the symbol table of the agent as built here.
func slimSymbols(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool")
	}
	bin := filepath.Join(t.TempDir(), "agent")
	if out, err := exec.Command(goBin, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v: %s", err, out)
	}
	syms, err := exec.Command(goBin, "tool", "nm", bin).Output()
	if err != nil {
		t.Fatalf("go tool nm: %v", err)
	}
	if !strings.Contains(string(syms), "main.main") {
		t.Fatal("no symbol table to look at")
	}
	return string(syms)
}

// The slim agent sends and receives images and unpacks none (ADR 0044). The build package is
// linked into it, so TestSlimAgentDeps cannot see a decoder come in: the symbols can.
func TestSlimAgentLinksNoZstdDecoder(t *testing.T) {
	for line := range strings.Lines(slimSymbols(t)) {
		if strings.Contains(line, "klauspost/compress/zstd.(*Decoder)") {
			t.Fatalf("the slim agent links the zstd decoder: %s", line)
		}
	}
}

// The slim agent holds no code of the ops only the panel's own agent serves (agentops.PanelOps).
// Their handlers' names are read from the table this test binary builds.
func TestSlimAgentLinksNoPanelOps(t *testing.T) {
	table := func(panel bool) map[string]agent.Handler {
		d := agentops.Deps{Docker: dockerapi.New("/x"), Instance: strings.Repeat("0", 32), CheckCreate: policy.CheckCreateAgent,
			AdoptFolder: func(p string) (string, error) { return p, nil }}
		if panel {
			d.PanelOps = agentops.PanelOps
		}
		h, err := agentops.Handlers(d)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	name := func(h agent.Handler) string {
		return strings.TrimSuffix(runtime.FuncForPC(reflect.ValueOf(h).Pointer()).Name(), "-fm")
	}
	linked := map[string]bool{}
	for line := range strings.Lines(slimSymbols(t)) {
		if f := strings.Fields(line); len(f) > 0 {
			linked[strings.TrimSuffix(f[len(f)-1], "-fm")] = true
		}
	}
	shared, panel := table(false), table(true)
	// The control: an op the agent does serve is found under its name.
	if n := name(shared[agent.OpImagePull]); !linked[n] {
		t.Fatalf("%s is not in the symbol table", n)
	}
	checked := 0
	for op, h := range panel {
		if s, ok := agent.SpecFor(op); !ok || s.RemoteOK || s.EnrolledOK {
			continue // local-only is read from the protocol, so one moved back is seen
		}
		checked++
		if n := name(h); linked[n] {
			t.Errorf("the slim agent links %s (%s)", n, op)
		}
	}
	if checked < 7 {
		t.Fatalf("only %d panel ops", checked)
	}
}
