package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"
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

type later struct {
	keys  []int64
	waits []func()
}

func (l *later) Later(key int64, do func()) {
	l.keys, l.waits = append(l.keys, key), append(l.waits, do)
}

func TestAFailedDeleteHereIsTriedAgainWhileItIsHeld(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	held := []bool{true, false, false}
	fails := []error{nil, errors.New("database is locked"), nil}
	retry := func() (bool, error) { h, e := held[0], fails[0]; held, fails = held[1:], fails[1:]; return h, e }
	var waits later
	cleanupLaterHere(context.Background(), endedJob(jobs.StateSucceeded), &waits, 1, 2, retry, log)
	if len(waits.waits) != 0 {
		t.Fatal("a delete that worked is tried again")
	}
	cleanupLaterHere(context.Background(), endedJob(jobs.StateFailed), &waits, 1, 2, retry, log)
	for i := 0; i < len(waits.waits); i++ {
		waits.waits[i]()
	}
	// Each under the clean-up's own key, the negative of the service's id.
	if !slices.Equal(waits.keys, []int64{-2, -2, -2}) || len(held) != 0 {
		t.Fatalf("waits under %v, %d answers left", waits.keys, len(held))
	}
}
