package main

import (
	"context"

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
