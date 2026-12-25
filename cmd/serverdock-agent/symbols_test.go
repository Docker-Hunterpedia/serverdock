package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The slim agent sends and receives images and unpacks none (ADR 0044). The build package is
// linked into it, so TestSlimAgentDeps cannot see a decoder come in: the symbols can.
func TestSlimAgentLinksNoZstdDecoder(t *testing.T) {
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
	for line := range strings.Lines(string(syms)) {
		if strings.Contains(line, "klauspost/compress/zstd.(*Decoder)") {
			t.Fatalf("the slim agent links the zstd decoder: %s", line)
		}
	}
}
