//go:build linux

package main

import (
	"os"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// Plan 0049 D13: the console's "off" leaves a marker, and only the console takes it away.
func TestHostShellDisableLeavesAMarker(t *testing.T) {
	h := newShellHost(t)
	if code, out := h.cmd("disable", hostShellOpts{}); code != 0 || !h.exists(checks.HostShellOffMarker) {
		t.Fatalf("%d\n%s", code, out)
	}
	if code, out := h.cmd("enable", hostShellOpts{User: "ops"}); code != 0 || h.exists(checks.HostShellOffMarker) {
		t.Fatalf("%d\n%s", code, out)
	}
}

// A marker that cannot be written is a failure, and a failed enable keeps the marker.
func TestHostShellMarkerFailures(t *testing.T) {
	h := newShellHost(t)
	if err := os.MkdirAll(h.p(checks.HostShellOffMarker+"/x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if code, out := h.cmd("disable", hostShellOpts{}); code == 0 || !strings.Contains(out, "could not be written") {
		t.Fatalf("%d\n%s", code, out)
	}
	h = newShellHost(t)
	if code, out := h.cmd("disable", hostShellOpts{}); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	h.failCalls = []string{"systemctl enable"}
	if code, out := h.cmd("enable", hostShellOpts{User: "ops"}); code == 0 || !h.exists(checks.HostShellOffMarker) {
		t.Fatalf("%d\n%s", code, out)
	}
}
