package main

import (
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Plan 0052: a Stop or Start on another server that never reached its run is settled by that
// server's resync, asked when the job ends. A deploy settles at its own end.
func TestStopAndStartAreSettledByTheServersResync(t *testing.T) {
	for _, kind := range []string{jobs.KindServiceStop, jobs.KindServiceStart, jobs.KindVolumeRestore} {
		if !settledAfterJob(kind) {
			t.Error(kind)
		}
	}
	if settledAfterJob(jobs.KindDeploy) {
		t.Error("a deploy is settled twice")
	}
}
