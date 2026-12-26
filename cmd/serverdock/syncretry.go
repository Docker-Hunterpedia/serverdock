package main

import (
	"context"
	"log/slog"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

const cleanupLeftOpen = "what a failed move left there could not be removed yet; it is tried again"

// askAfterDelete notes a delete job of an enrolled server's app that did not succeed (plan
// 0046): what a failed move left is queued again after the server's next good sync, which
// nothing else would ask for while its agent stays connected. The job is read again: the one
// the hook is given has the state it had while it ran.
func askAfterDelete(ctx context.Context, store interface {
	Get(context.Context, int64) (jobs.Job, error)
}, ss interface{ LeftOpen(server, what string) }, job int64, server string) {
	if end, err := store.Get(ctx, job); err == nil && end.State != jobs.StateSucceeded {
		ss.LeftOpen(server, cleanupLeftOpen)
	}
}

// cleanupLaterHere is askAfterDelete for this server: after a wait the clean-up of failed
// moves is queued again, and while one is held back it is asked for again.
func cleanupLaterHere(ctx context.Context, store interface {
	Get(context.Context, int64) (jobs.Job, error)
}, rec interface{ Later(int64, func()) }, job, service int64, retry func() (bool, error), log *slog.Logger) {
	if end, err := store.Get(ctx, job); err != nil || end.State == jobs.StateSucceeded {
		return
	}
	var again func()
	again = func() {
		held, err := retry()
		if err != nil {
			log.Warn("what a failed move left on this server is not removed yet", "err", err.Error())
		}
		if held || err != nil {
			rec.Later(-service, again) // not the wait of its containers
		}
	}
	rec.Later(-service, again) // not the wait of its containers
}
