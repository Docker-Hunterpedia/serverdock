package main

import (
	"context"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

type endedJob string

func (s endedJob) Get(context.Context, int64) (jobs.Job, error) {
	return jobs.Job{State: string(s)}, nil
}

type asked []string

func (a *asked) LeftOpen(server, _ string) { *a = append(*a, server) }

func TestADeleteThatDidNotSucceedAsksForASync(t *testing.T) {
	for state, want := range map[string]int{jobs.StateSucceeded: 0, jobs.StateFailed: 1, jobs.StateCancelled: 1, jobs.StateQueued: 1} {
		var got asked
		askAfterDelete(context.Background(), endedJob(state), &got, 1, "web1")
		if len(got) != want {
			t.Errorf("%s: asked %d times", state, len(got))
		}
	}
}
