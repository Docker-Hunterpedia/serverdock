package mcp

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Plan 0074, D6: an error text is ours, and could be read as ServerDock's own instruction, so a
// lock's reason and who set it are never in one.
func TestTheErrorOfALockedServiceHoldsNoReason(t *testing.T) {
	r := newRig(t)
	locked := &jobs.LockedError{Service: "p/x", By: "anna-marker", Reason: "reason-marker", At: "2026-12-23T10:00:00Z"}
	for _, err := range []error{locked, fmt.Errorf("queueing: %w", locked), &jobs.LockedError{Reason: "reason-marker", By: "anna-marker", Rollback: true}} {
		got := r.srv.errText(err, "req")
		if strings.Contains(got, "marker") || !strings.Contains(strings.ToLower(got), "locked") {
			t.Errorf("%q", got)
		}
	}
}
