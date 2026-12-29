package main

import (
	"os/exec"
	"testing"
)

// A child's output goes through io.Copy, which must not get around the limit.
func TestCappedBufferHoldsForAChild(t *testing.T) {
	out := &cappedBuffer{max: 1 << 10}
	cmd := exec.Command("head", "-c", "200000", "/dev/zero")
	cmd.Stdout = out
	if err := cmd.Run(); err == nil || len(out.Bytes()) > 1<<10 {
		t.Fatalf("%d bytes were kept, error %v", len(out.Bytes()), err)
	}
}
