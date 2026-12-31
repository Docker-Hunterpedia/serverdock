package deploy

import (
	"context"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// EarlyWrites is a condition on a row x of spare_volumes: something may have run on its volume
// without the switch to it being recorded, so it may hold writes that are nowhere else. An
// upgrade's row says it by itself (it becomes ready just before the new version starts, which
// a kill cannot undo); a failed undo or volume switch by its stages: the command before the
// deploy already runs on the volume switched to, and so does the start.
const EarlyWrites = `((x.state = 'ready' AND x.reason = 'upgrade') OR EXISTS (SELECT 1 FROM deploys e JOIN deploy_stages g ON g.deploy_id = e.id
	WHERE e.service_id = x.service_id AND e.status <> 'succeeded' AND e.finished_at >= x.since AND (g.stage = 'start' OR g.stage = 'before_deploy' AND json_extract(iif(json_valid(e.snapshot_json), e.snapshot_json, '{}'), '$.switch.reason') IN ('restore', 'undo'))
	AND g.state IN ('running', 'ok', 'failed')
	AND json_valid(e.snapshot_json) AND json_extract(e.snapshot_json, '$.switch.volume') = x.volume AND COALESCE(json_extract(e.snapshot_json, '$.switch.to_part'), '') = x.part))`

// EarlyWritesNote is the line for such a volume, of a database's version or "".
func EarlyWritesNote(version string) string {
	who := "The app"
	if version != "" {
		who = "Version " + version
	}
	return who + " may have run on this volume for a moment. What was written then is only here."
}

// AlertInterrupted tells tell about every deploy that the boot pass ended "interrupted", at or
// after since: no run was there to say it. And about an app's newest deploy when a stop of
// ServerDock ended it in the day before: the alerts may have been closed by then (plan 0067
// D17b; the listener skips what it already told).
func AlertInterrupted(ctx context.Context, st *store.Store, since time.Time, tell func(service int64, number int, status, stage, code string, final bool)) {
	rows, err := st.R.QueryContext(ctx, `SELECT d.service_id, d.number, d.reason_code, COALESCE((SELECT g.stage FROM deploy_stages g WHERE g.deploy_id = d.id AND g.state = 'failed' LIMIT 1), '')
		FROM deploys d WHERE d.status = 'failed' AND (d.reason_code = 'interrupted' AND d.finished_at >= ?
		OR d.reason_code = ? AND d.finished_at >= ? AND d.number = (SELECT max(n.number) FROM deploys n WHERE n.service_id = d.service_id))`,
		jobs.FormatTime(since), CodeShutdown, jobs.FormatTime(since.Add(-24*time.Hour)))
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var service int64
		var number int
		var code, stage string
		if rows.Scan(&service, &number, &code, &stage) == nil {
			tell(service, number, "failed", stage, code, true)
		}
	}
}
