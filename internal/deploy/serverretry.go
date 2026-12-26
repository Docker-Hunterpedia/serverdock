package deploy

// An enrolled server sends no events, so nothing says when its Docker is back. While something
// there is left undone (a sync or the settling after a job failed, a clean-up did not happen)
// the hub syncs that server again, further and further apart, until a sync leaves nothing
// undone. With nothing open there is no timer. A reconnect syncs anyway, and ends this.

import (
	"context"
	"errors"
	"strings"
	"time"
)

var defaultRetryDelays = []time.Duration{10 * time.Second, 30 * time.Second, time.Minute, 5 * time.Minute}

// retryForget is how long after a server was in order its next trouble starts at the first wait
// again: a clean-up that fails at once after each good sync must not be tried every 10 s.
const retryForget = 10 * time.Minute

type serverRetry struct {
	timer *time.Timer // nil: nothing is waiting
	tries int
	ok    time.Time // when it was last in order
	cut   bool      // the second look after a cut-off copy has been asked for
}

// Unsettled says that something on the server is left undone: it is synced again after the next
// wait. One wait at a time, however often it is said.
func (ss *ServerSync) Unsettled(name string) {
	k := strings.ToLower(name)
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.cfg.Life.Err() != nil {
		return
	}
	r := ss.retries[k]
	if r == nil {
		r = &serverRetry{}
		ss.retries[k] = r
	}
	if r.timer != nil {
		return
	}
	if !r.ok.IsZero() && ss.cfg.Now().Sub(r.ok) > retryForget {
		r.tries = 0
	}
	delays := ss.cfg.RetryDelays
	if len(delays) == 0 {
		delays = defaultRetryDelays
	}
	d := delays[min(r.tries, len(delays)-1)]
	r.tries, r.ok = r.tries+1, time.Time{}
	r.timer = time.AfterFunc(d, func() { ss.syncAgain(name, r) })
}

// inOrder ends the waiting after a sync that left nothing undone.
func (ss *ServerSync) inOrder(name string) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if r := ss.retries[strings.ToLower(name)]; r != nil {
		r.stop()
		r.ok = ss.cfg.Now()
	}
}

// dropRetry forgets the server: it went away (its next connect syncs) or was revoked.
func (ss *ServerSync) dropRetry(name string) {
	k := strings.ToLower(name)
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if r := ss.retries[k]; r != nil {
		r.stop()
		delete(ss.retries, k)
	}
}

func (r *serverRetry) stop() {
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
}

func (ss *ServerSync) syncAgain(name string, r *serverRetry) {
	ss.mu.Lock()
	current := ss.retries[strings.ToLower(name)] == r && r.timer != nil
	r.timer = nil
	ss.mu.Unlock()
	if !current || ss.cfg.Life.Err() != nil || ss.cfg.Stopping != nil && ss.cfg.Stopping() {
		return
	}
	ctx, cancel := context.WithTimeout(ss.cfg.Life, SyncBound)
	defer cancel()
	// A sync that runs says itself what is left; one that could not start is tried later.
	switch _, err := ss.CheckNow(ctx, name); {
	case err == nil:
		ss.lookAfterCutStop(ctx, name, r)
	case !errors.Is(err, ErrServerOffline):
		ss.Unsettled(name)
	}
}

// lookAfterCutStop is syncAfterCutStop for a server whose connect sync failed: one more sync
// once a copy the hub was cut off from must have ended.
func (ss *ServerSync) lookAfterCutStop(ctx context.Context, name string, r *serverRetry) {
	wait, err := ss.cutStop(ctx, name)
	if err != nil || wait == 0 {
		return
	}
	if ss.cfg.CutStopWait > 0 {
		wait = ss.cfg.CutStopWait
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.retries[strings.ToLower(name)] != r || r.cut || r.timer != nil {
		return
	}
	r.cut = true
	r.timer = time.AfterFunc(wait, func() { ss.syncAgain(name, r) })
}
