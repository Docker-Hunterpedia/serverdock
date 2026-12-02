package deploy

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// This file is plan 0005 step 10, "Resource limits and OOM reporting": what the
// events stream's `oom` events do. There is no goroutine, timer or query here. The
// reconciler's event callback calls Note (a short mutex, nothing else); the
// reconciler's own loop, the one goroutine that already handles events, calls Flush
// when it drains them; the health gate asks Seen. The event is already in the
// watcher's filter (dockerapi.EventsOpen; TestEventsFilterUnchanged keeps it there).

const (
	// oomWriteEvery is the most often a service's last_oom_at is written: an app that is
	// killed in a loop costs one write a minute, decided by an in-memory timestamp.
	oomWriteEvery = time.Minute
	// maxOOMSeen bounds the ids of containers an oom event was seen for. A health gate
	// asks about its own candidate within seconds, and oom events are rare, so 64 is far
	// more than is ever needed; the oldest id is dropped first.
	maxOOMSeen = 64
	// maxOOMServices bounds the per-service timestamps (the entry of a deleted service is
	// removed by Forget, or by the Flush that finds no row for it).
	maxOOMServices = 4096
	// oomFutureSlack is how far past now an event's own time may be before it is ignored
	// in favour of now (a daemon whose clock is ahead must not put a future time on screen).
	oomFutureSlack = time.Minute
)

// OOMTracker is the in-memory half of OOM reporting. The zero value is not usable:
// use NewOOMTracker. A nil *OOMTracker does nothing, so a caller without one (tests,
// a server whose wiring has none) needs no checks.
type OOMTracker struct {
	now func() time.Time

	mu      sync.Mutex
	seen    []string             // container ids an oom event was seen for, oldest first (at most maxOOMSeen)
	last    map[int64]time.Time  // service -> when its last write was decided (the coalescing timestamp)
	pending map[int64]oomPending // service -> the event's time and deploy, written by the next Flush
}

// oomPending is an event waiting for the next Flush: when it happened and which deploy's
// container was killed (0: the event carried no deploy).
type oomPending struct {
	at     time.Time
	deploy int64
}

// NewOOMTracker returns a tracker; now may be nil (time.Now).
func NewOOMTracker(now func() time.Time) *OOMTracker {
	if now == nil {
		now = time.Now
	}
	return &OOMTracker{now: now, last: map[int64]time.Time{}, pending: map[int64]oomPending{}}
}

// Note records an oom event. It never blocks on anything but its own mutex, so it may
// run on the hub session's reader (the event callback). Events of other actions are
// ignored.
func (t *OOMTracker) Note(e agentops.Event) {
	if t == nil || e.Action != "oom" {
		return
	}
	svc, _ := strconv.ParseInt(e.Service, 10, 64)
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if e.ID != "" && !slices.Contains(t.seen, e.ID) { // a container killed in a loop is one entry
		t.seen = append(t.seen, e.ID)
		if len(t.seen) > maxOOMSeen {
			t.seen = append(t.seen[:0], t.seen[len(t.seen)-maxOOMSeen:]...)
		}
	}
	if svc < 1 {
		return
	}
	if at, ok := t.last[svc]; ok && now.Sub(at) < oomWriteEvery {
		return // coalesced: the service's last_oom_at was written (or is about to be) within the minute
	}
	if _, ok := t.last[svc]; !ok && len(t.last) >= maxOOMServices {
		// Full: an entry older than the coalescing window no longer coalesces anything.
		for k, at := range t.last {
			if now.Sub(at) >= oomWriteEvery {
				delete(t.last, k)
			}
		}
		if len(t.last) >= maxOOMServices {
			return
		}
	}
	t.last[svc] = now
	when := now
	if e.Time > 0 {
		if et := time.Unix(e.Time, 0); !et.After(now.Add(oomFutureSlack)) && et.Before(now.Add(time.Second)) {
			when = et
		}
	}
	dep, _ := strconv.ParseInt(e.Deploy, 10, 64)
	t.pending[svc] = oomPending{at: when, deploy: max(dep, 0)}
}

// Seen reports whether an oom event arrived for the container (a full id).
func (t *OOMTracker) Seen(container string) bool {
	if t == nil || container == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, id := range t.seen {
		if id == container {
			return true
		}
	}
	return false
}

// Forget removes a service's timestamp and its unwritten event (the service was
// deleted).
func (t *OOMTracker) Forget(service int64) {
	if t == nil {
		return
	}
	t.mu.Lock()
	delete(t.last, service)
	delete(t.pending, service)
	t.mu.Unlock()
}

// Tracked is how many services have a coalescing timestamp (for tests).
func (t *OOMTracker) Tracked() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.last)
}

// Flush writes the events Note decided on: one transaction, one UPDATE per service.
// It runs on the reconciler's goroutine. A failed write is logged and forgets the
// service's timestamp, so the next oom event of that service writes again; a service
// that no longer exists loses its timestamp too.
func (t *OOMTracker) Flush(ctx context.Context, db *store.Store, log *slog.Logger) {
	if t == nil || db == nil {
		return
	}
	t.mu.Lock()
	if len(t.pending) == 0 {
		t.mu.Unlock()
		return
	}
	todo := t.pending
	t.pending = map[int64]oomPending{}
	t.mu.Unlock()

	var gone []int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		gone = gone[:0]
		for svc, p := range todo {
			// The deploy is kept only if it is this service's (the id came from a label).
			res, err := tx.ExecContext(ctx, `UPDATE services SET last_oom_at = ?,
				last_oom_deploy_id = (SELECT id FROM deploys WHERE id = ? AND service_id = ?) WHERE id = ?`, p.at.UTC().Format(timeLayout), p.deploy, svc, svc)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				gone = append(gone, svc)
			}
		}
		return nil
	})
	t.mu.Lock()
	defer t.mu.Unlock()
	if err != nil {
		// Put the events back, unless a newer one for the service arrived meanwhile: the next
		// Flush writes them. Their coalescing timestamps stay, so a retry is not a second write.
		t.requeueLocked(todo)
		if log != nil && ctx.Err() == nil {
			log.Warn("an out-of-memory event could not be recorded", "err", err.Error())
		}
		return
	}
	for _, svc := range gone {
		delete(t.last, svc)
	}
}

// requeueLocked puts a batch whose write failed back, unless a newer event for the same
// service arrived meanwhile (the newer one wins). The caller holds t.mu.
func (t *OOMTracker) requeueLocked(todo map[int64]oomPending) {
	for svc, p := range todo {
		if _, newer := t.pending[svc]; !newer {
			t.pending[svc] = p
		}
	}
}

// OOMShownFor is how long an OOM entry shows (plan 0005: 24 h), unless a deploy
// succeeded after it.
const OOMShownFor = 24 * time.Hour

// OOMEntry decides, when it is read, whether a service's OOM entry shows: the
// service ran out of memory (lastOOM is its last_oom_at), the OOM is under 24 hours
// old, and no deploy of the service has succeeded since. It returns the time to
// show. Nothing is stored or timed: an old entry simply stops being returned.
func OOMEntry(lastOOM string, lastSuccess string, now time.Time) (time.Time, bool) {
	if lastOOM == "" {
		return time.Time{}, false
	}
	at, err := time.Parse(timeLayout, lastOOM)
	if err != nil {
		return time.Time{}, false
	}
	if now.Sub(at) >= OOMShownFor {
		return time.Time{}, false
	}
	if lastSuccess != "" {
		if done, err := time.Parse(timeLayout, lastSuccess); err == nil && !done.Before(at) {
			return time.Time{}, false
		}
	}
	return at, true
}

// oomReason is the text of a candidate that was killed for memory.
func oomReason(memoryMB int) string {
	if memoryMB > 0 {
		return fmt.Sprintf("the new version ran out of memory (its memory limit is %d MB)", memoryMB)
	}
	return "the new version was killed for using too much memory (it has no memory limit, so the host ran short)"
}
