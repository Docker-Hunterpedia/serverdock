package deploy

import (
	"context"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// A stop that Docker had begun when ServerDock was killed goes on without it. Started again
// within the app's grace time, ServerDock finds the container "running", so a start is
// answered "already started" (304), and then the old stop finishes: the container stays
// exited, unless-stopped or not. So each service with a job that was cut off is looked at
// once more, when the grace time is over.

// lateMargin is added to the grace time; lateRetry is how soon a look is tried again that
// found the service's lock held. A lock can be held for hours (a long copy), so each further
// try waits twice as long, up to lateRetryMax.
const (
	lateMargin   = 5 * time.Second
	lateRetry    = 3 * time.Second
	lateRetryMax = time.Minute
)

// InterruptedStops is, for each service with a job that an earlier boot left running, how
// long after the first resync it is looked at once more. It is read before ResolveInterrupted
// settles those jobs.
func InterruptedStops(ctx context.Context, st *store.Store, bootID string) (map[int64]time.Duration, error) {
	rows, err := st.R.QueryContext(ctx, `SELECT s.id, MAX(s.stop_grace_s,
			COALESCE(MAX(CASE WHEN json_valid(a.snapshot_json) THEN json_extract(a.snapshot_json, '$.stop_grace_s') END), 0),
			COALESCE(MAX(CASE WHEN json_valid(d.snapshot_json) THEN json_extract(d.snapshot_json, '$.stop_grace_s') END), 0))
		FROM jobs j JOIN services s ON j.lock_key = 'service:' || s.id
		LEFT JOIN deploys a ON a.id = s.active_deploy_id LEFT JOIN deploys d ON d.job_id = j.id
		WHERE j.state = 'running' AND (j.boot_id IS NULL OR j.boot_id <> ?) GROUP BY s.id`, bootID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]time.Duration{}
	for rows.Next() {
		var service, grace int64
		if err := rows.Scan(&service, &grace); err != nil {
			return nil, err
		}
		out[service] = time.Duration(grace)*time.Second + lateMargin
	}
	return out, rows.Err()
}

// lateLooks are the one-shot timers of those looks. Nothing of it exists when no job was cut
// off.
type lateLooks struct {
	once   sync.Once
	due    map[int64]bool          // asked for and not yet done (under Reconciler.svcMu)
	wait   map[int64]time.Duration // the last wait for a held lock (under Reconciler.svcMu)
	timers map[int64]*time.Timer   // one waiting for a service (under Reconciler.svcMu)
	done   bool                    // Run has returned: no timer is made any more
}

// armLate starts the timers, after the first resync.
func (rc *Reconciler) armLate() {
	rc.late.once.Do(func() {
		for service, after := range rc.cfg.Late {
			rc.lookAfter(service, after)
		}
	})
}

func (rc *Reconciler) lookAfter(service int64, after time.Duration) {
	rc.svcMu.Lock()
	defer rc.svcMu.Unlock()
	if rc.late.done {
		return
	}
	if rc.late.timers == nil {
		rc.late.timers = map[int64]*time.Timer{}
	}
	if t := rc.late.timers[service]; t != nil {
		t.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(after, func() {
		rc.svcMu.Lock()
		if rc.late.timers[service] == timer { // read under the lock the maker still holds
			delete(rc.late.timers, service)
		}
		if rc.late.due == nil {
			rc.late.due = map[int64]bool{}
		}
		rc.late.due[service] = true
		rc.svcMu.Unlock()
		rc.ResyncService(service) // kept while the event stream is down
	})
	rc.late.timers[service] = timer
}

// lateBusy is called when a service's resync found its lock held: a late look is tried again,
// so that the repair is not lost.
func (rc *Reconciler) lateBusy(service int64) {
	rc.svcMu.Lock()
	due := rc.late.due[service]
	delete(rc.late.due, service)
	var after time.Duration
	if due {
		if after = rc.cfg.LateRetry; rc.late.wait[service] > 0 {
			after = min(2*rc.late.wait[service], max(lateRetryMax, rc.cfg.LateRetry))
		}
		if rc.late.wait == nil {
			rc.late.wait = map[int64]time.Duration{}
		}
		rc.late.wait[service] = after
	}
	rc.svcMu.Unlock()
	if due {
		rc.lookAfter(service, after)
	}
}

func (rc *Reconciler) lateDone(service int64) {
	rc.svcMu.Lock()
	defer rc.svcMu.Unlock()
	delete(rc.late.due, service)
	delete(rc.late.wait, service)
}

func (rc *Reconciler) stopLate() {
	rc.svcMu.Lock()
	defer rc.svcMu.Unlock()
	rc.late.done = true
	for _, t := range rc.late.timers {
		t.Stop()
	}
}
