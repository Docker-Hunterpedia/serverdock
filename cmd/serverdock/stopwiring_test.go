package main

import (
	"os"
	"strings"
	"testing"
)

// Plan 0052: the alerts hear of a stop from the Stop job, from a Start that succeeded and from
// both resyncs. The configs are built inside runServer, so the source is what can be asked.
func TestTheAlertsHearOfStopsAndStarts(t *testing.T) {
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	for wire, want := range map[string]int{
		"OnStopped: alertEngine.Stopped":           2, // the reconciler and the servers' sync
		"OnStarted: alertEngine.Stopped":           1,
		"alertEngine.StopEnded(service, ok, kind,": 1,
	} {
		if got := strings.Count(string(src), wire); got != want {
			t.Errorf("%q is wired %d times, want %d", wire, got, want)
		}
	}
}
