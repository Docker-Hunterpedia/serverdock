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

// A server that cannot be asked costs a failed call each time. One that answers and still
// leaves something undone writes audit rows each time: after stuckTries of those it is tried
// every retrySlow.
const (
	stuckTries = 6
	retrySlow  = time.Hour
)

// retryForget is how long after a server was in order its next trouble starts at the first wait
// again: a clean-up that fails at once after each good sync must not be tried every 10 s.
const retryForget = 10 * time.Minute

type serverRetry struct {
	timer *time.Timer // nil: nothing is waiting
	tries int
	ok    time.Time // when it was last in order
	kept  int       // how often a server that answered was left with something undone
	wait  time.Duration
	slow  bool   // the wait is the long one of what stays undone
	asked uint64 // the number of the latest request (ServerSync.asks)
	cut   bool   // the second look after a cut-off copy has been asked for
}

// Unsettled says that something on the server is left undone: it is synced again after the next
// wait. One wait at a time, however often it is said.
func (ss *ServerSync) Unsettled(name string) { ss.arm(name, false) }

// stuck is Unsettled for a server that was asked, answered, and still has something undone.
func (ss *ServerSync) stuck(name string) { ss.arm(name, true) }

func (ss *ServerSync) arm(name string, stuck bool) {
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
	ss.asks++
	r.asked = ss.asks // a sync that is running now may have passed what this is about
	// A new trouble, of this app or another, starts at the short waits, and so does the count
	// towards the hourly one: that count is the server's, not the app's.
	if !stuck && r.kept > 0 {
		r.kept = 0
		if r.slow {
			r.tries = 0
		}
	}
	if r.timer != nil {
		// A new trouble is not left to the long wait of an old one.
		if stuck || !r.slow {
			return
		}
		r.stop()
	}
	if !r.ok.IsZero() && ss.cfg.Now().Sub(r.ok) > retryForget {
		r.tries, r.kept = 0, 0
	}
	if stuck {
		r.kept++
	}
	delays := ss.cfg.RetryDelays
	if len(delays) == 0 {
		delays = defaultRetryDelays
	}
	d := delays[min(r.tries, len(delays)-1)]
	r.slow = stuck && r.kept > stuckTries
	if r.slow {
		d = retrySlow
	}
	r.wait = d
	r.tries, r.ok = r.tries+1, time.Time{}
	r.timer = time.AfterFunc(d, func() { ss.syncAgain(name, r) })
}

// LeftOpen is Unsettled with a line for the server's page that says what is still to be done.
func (ss *ServerSync) LeftOpen(name, what string) {
	k := strings.ToLower(name)
	ss.mu.Lock()
	if st := ss.status[k]; st != nil && st.Reason == "" {
		c := *st
		c.Reason = what
		ss.status[k] = &c
	}
	ss.mu.Unlock()
	ss.stuck(name)
}

// requests is the number of the latest request: a sync reads it before it looks.
func (ss *ServerSync) requests() uint64 {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.asks
}

// inOrder ends the waiting after a sync that left nothing undone, unless something was asked
// for after that sync began: it may not have seen it.
func (ss *ServerSync) inOrder(name string, seen uint64) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if r := ss.retries[strings.ToLower(name)]; r != nil && r.asked <= seen {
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
	current = current && !ss.closed && ss.cfg.Life.Err() == nil && (ss.cfg.Stopping == nil || !ss.cfg.Stopping())
	if current {
		ss.running.Add(1)
	}
	ss.mu.Unlock()
	if !current {
		return
	}
	defer ss.running.Done()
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

// Wait lets no further retry start and waits for the one that runs: the store is closed after it.
func (ss *ServerSync) Wait() {
	ss.mu.Lock()
	ss.closed = true
	ss.mu.Unlock()
	ss.running.Wait()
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
