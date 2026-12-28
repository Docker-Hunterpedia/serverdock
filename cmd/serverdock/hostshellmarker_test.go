//go:build linux

package main

import (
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
