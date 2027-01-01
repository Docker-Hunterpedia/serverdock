//go:build linux

package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The real drop, in a process of its own: needs root, so it runs on a test server only.
func TestDropToUserLeavesNothing(t *testing.T) {
	if os.Getenv("SERVERDOCK_TEST_DROP") == "1" {
		if err := dropToUser(65534, 65533); err != nil {
			fmt.Println("error:", err)
			os.Exit(1)
		}
		b, _ := os.ReadFile("/proc/self/status")
		fmt.Println(string(b))
		os.Exit(0)
	}
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestDropToUserLeavesNothing$")
	cmd.Env = append(os.Environ(), "SERVERDOCK_TEST_DROP=1")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	got := map[string]string{}
	for line := range strings.Lines(out.String()) {
		if k, v, ok := strings.Cut(line, ":"); ok {
			got[k] = strings.Join(strings.Fields(v), " ")
		}
	}
	for k, want := range map[string]string{
		"Uid": "65534 65534 65534 65534", "Gid": "65533 65533 65533 65533", "Groups": "65533",
		"CapPrm": "0000000000000000", "CapEff": "0000000000000000", "CapAmb": "0000000000000000",
	} {
		if got[k] != want {
			t.Errorf("%s: %q, want %q", k, got[k], want)
		}
	}
}
