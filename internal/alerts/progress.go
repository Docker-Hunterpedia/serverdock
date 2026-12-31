package alerts

// "Deploy started" and how that deploy ended (plan 0067 Part 3), for the channels that ask.
//
// These are messages, not alerts: no alerts row, no dedupe, no digest, no phone, and they
// are sent silently. A deploy that was told keeps the ids of the channels on its row
// (deploys.start_told); settleDeploys sends the end that the row states and empties it. So
// an end also arrives when no runner hook reports it: a deploy replaced or cancelled while
// it waited, or ServerDock stopping before the end was sent.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/notify"
)

// Kinds of the progress messages (a webhook's "kind").
const (
	KindDeployStarted  = "deploy_started"
	KindDeployFinished = "deploy_finished"
)

const (
	// ProgressHourlyCap is the progress messages' own limit, apart from HourlyCap. A start
	// takes two places at once, its own and its end's, so an end is never refused.
	ProgressHourlyCap = 30
	// failedGrace: a deploy's row says "failed" a moment before its hook raises the alert.
	// Until then only that app's own hook settles it, or the channel would hear it twice.
	failedGrace = time.Minute
	// tellWithin: an end older than this is not told (a restored database has old rows).
	tellWithin = 24 * time.Hour
	// autoUpdateKind is jobs.KindAutoUpdateDeploy (jobs imports this package).
	autoUpdateKind = "auto_update"
)

// DeployStarted is the runner's hook: a try of a deploy began. It is told once. kind is
// deploys.kind. An automatic image update is not announced.
func (e *Engine) DeployStarted(service, deploy int64, number int, kind string) {
	if e == nil || service < 1 || kind == autoUpdateKind {
		return
	}
	at := e.now()
	e.enqueue(func(ctx context.Context) {
		e.settleDeploys(ctx, 0, at) // first: "replaced" comes before the new "started"
		e.started(ctx, service, deploy, number, kind)
	})
}

// SettleDeploys sends the ends that are still owed. For the start of ServerDock, after the
// interrupted deploys were ended.
func (e *Engine) SettleDeploys() {
	if e == nil {
		return
	}
	at := e.now()
	e.enqueue(func(ctx context.Context) {
		e.settleDeploys(ctx, -1, at)
		e.settled = true
	})
}

// word is what a deploy of this kind is called.
func word(kind string) string {
	if kind == "rollback" {
		return "Rollback"
	}
	return "Deploy"
}

// asking is the enabled channels that want progress messages about the service.
func (e *Engine) asking(ctx context.Context, service int64) ([]notify.Channel, error) {
	all, err := e.Sender.Enabled(ctx)
	if err != nil {
		return nil, err
	}
	all = e.route(ctx, Alert{Kind: KindDeployStarted, Service: service}, all)
	return slices.DeleteFunc(all, func(c notify.Channel) bool { return !c.Deploys }), nil
}

// placed is one place of the hourly limit: when it was taken and for which deploy.
type placed struct {
	at     time.Time
	deploy int64
}

// takeProgress takes the two places of one told deploy.
func (e *Engine) takeProgress(now time.Time, deploy int64) bool {
	cut := now.Add(-time.Hour)
	e.progress = slices.DeleteFunc(e.progress, func(p placed) bool { return !p.at.After(cut) })
	if len(e.progress)+2 > ProgressHourlyCap {
		return false
	}
	e.progress = append(e.progress, placed{now, deploy}, placed{now, deploy})
	return true
}

func (e *Engine) tell(ctx context.Context, c notify.Channel, m notify.Message) {
	if err := e.Sender.SendTo(ctx, c, m); err != nil {
		e.log().Warn("alerts: a notification was not delivered", "channel", c.Name, "kind", m.Kind, "err", err.Error()) // a fixed text
	}
}

func (e *Engine) progressMessage(kind, title, text, ref string, deploy int64) notify.Message {
	return notify.Message{Kind: kind, Title: title + ": " + ref, Text: text, Service: ref, At: e.now(), Quiet: true,
		Thread: e.thread(fmt.Sprintf("deploy:%d", deploy))}
}

// started runs on the worker.
func (e *Engine) started(ctx context.Context, service, deploy int64, number int, kind string) {
	if e.preview(ctx, service) {
		return
	}
	ref, _, ok := e.serviceRef(ctx, service)
	if !ok {
		return
	}
	chans, err := e.asking(ctx, service)
	if err != nil {
		e.log().Warn("alerts: the channels could not be read", "err", err.Error())
		return
	}
	if len(chans) == 0 {
		return
	}
	var untold bool // an earlier try may have said it
	if err := e.DB.R.QueryRowContext(ctx, `SELECT start_told IS NULL FROM deploys WHERE id = ?`, deploy).Scan(&untold); err != nil || !untold {
		return
	}
	// A later try that waited behind this work finds the row empty again once the end was
	// sent. The row's status says nothing here: a quick deploy may be over and still untold.
	if slices.ContainsFunc(e.progress, func(p placed) bool { return p.deploy == deploy }) {
		return
	}
	if !e.takeProgress(e.now(), deploy) {
		e.log().Warn("alerts: hourly limit of deploy messages reached; neither the start nor the end of this deploy is sent", "deploy", number)
		return
	}
	ids := make([]int64, len(chans))
	for i, c := range chans {
		ids[i] = c.ID
	}
	list, err := json.Marshal(ids)
	if err == nil {
		// Written before the start is sent: a start that was sent always gets its end.
		err = e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE deploys SET start_told = ? WHERE id = ?`, string(list), deploy)
			return err
		})
	}
	if err != nil {
		e.log().Warn("alerts: a deploy's start was not recorded, so it is not sent", "err", err.Error())
		return
	}
	m := e.progressMessage(KindDeployStarted, word(kind)+" started", fmt.Sprintf("%s #%d started.", word(kind), number), ref, deploy)
	for _, c := range chans {
		e.tell(ctx, c, m)
	}
}

type toldDeploy struct {
	id, service                    int64
	number                         int
	kind, status, ref, told, ended string
}

// settleDeploys sends the end of every told deploy whose row is final, then empties its
// list. of is the app whose hook runs now (0: none, -1: all apps, after the start of
// ServerDock) and at is when that was asked: work can wait long in the queue. It runs on
// the worker.
func (e *Engine) settleDeploys(ctx context.Context, of int64, at time.Time) {
	rows, err := e.DB.R.QueryContext(ctx, `SELECT d.id, d.service_id, d.number, d.kind, d.status, p.name || '/' || s.name, d.start_told, COALESCE(d.finished_at, '')
		FROM deploys d JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id
		WHERE d.start_told IS NOT NULL AND d.status IN ('succeeded', 'failed', 'cancelled', 'superseded') ORDER BY d.id`)
	if err != nil {
		e.log().Warn("alerts: the ends of deploys could not be read", "err", err.Error())
		return
	}
	var due []toldDeploy
	for rows.Next() {
		var d toldDeploy
		if err := rows.Scan(&d.id, &d.service, &d.number, &d.kind, &d.status, &d.ref, &d.told, &d.ended); err == nil {
			due = append(due, d)
		}
	}
	_ = rows.Close() // before the next queries: one read connection at a time
	for _, d := range due {
		if ctx.Err() != nil {
			return // out of time or stopping: what is left is sent later
		}
		ended, err := time.Parse(time.RFC3339, d.ended)
		if d.status == "failed" && err == nil && e.alertToCome(of, d.service, at, ended) {
			continue
		}
		if err == nil && e.now().Sub(ended) <= tellWithin {
			e.ended(ctx, d)
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return // stopping: the next start sends it
		}
		// One try: after a time-out too, or those that got it would hear it again and again.
		wctx := context.WithoutCancel(ctx)
		if err := e.DB.WriteTx(wctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(wctx, `UPDATE deploys SET start_told = NULL WHERE id = ?`, d.id)
			return err
		}); err != nil {
			e.log().Warn("alerts: a deploy's end was not recorded", "err", err.Error())
			return
		}
	}
}

// alertToCome reports a failed deploy whose own loud alert may still be queued behind
// this work, so that the channel would hear the failure twice.
func (e *Engine) alertToCome(of, service int64, at, ended time.Time) bool {
	switch of {
	case service:
		return false
	case -1:
		return ended.After(at)
	}
	// Until the start of ServerDock was settled, the interrupted deploys' alerts are queued.
	return !e.settled || at.Sub(ended) < failedGrace
}

// ended sends one deploy's end to the channels that got its start and still ask.
func (e *Engine) ended(ctx context.Context, d toldDeploy) {
	var ids []int64
	if json.Unmarshal([]byte(d.told), &ids) != nil {
		return
	}
	chans, err := e.asking(ctx, d.service)
	if err != nil {
		e.log().Warn("alerts: the channels could not be read", "err", err.Error())
		return
	}
	name := fmt.Sprintf("%s #%d", word(d.kind), d.number)
	title, text := word(d.kind)+" ended", ""
	switch d.status {
	case "succeeded":
		title, text = word(d.kind)+" finished", name+" is live."
	case "superseded":
		text = name + " was replaced by a newer one."
	case "cancelled":
		text = name + " was cancelled."
	default:
		text = name + " failed."
	}
	// The loud alert already told some channels about a failure.
	var heard []string
	if d.status == "failed" {
		heard = e.heardFailure(ctx, d)
	}
	m := e.progressMessage(KindDeployFinished, title, text, d.ref, d.id)
	for _, c := range chans {
		if slices.Contains(ids, c.ID) && !slices.Contains(heard, c.Name) {
			e.tell(ctx, c, m)
		}
	}
}

// heardFailure is the channels that the app's deploy_failed alert about this deploy reached.
func (e *Engine) heardFailure(ctx context.Context, d toldDeploy) []string {
	var detail string
	var state, sentTo sql.NullString
	err := e.DB.R.QueryRowContext(ctx, `SELECT detail, send_state, sent_to FROM alerts WHERE key = ?`,
		fmt.Sprintf("%s:%d", KindDeployFailed, d.service)).Scan(&detail, &state, &sentTo)
	if err != nil || state.String != SendSent || !aboutDeploy(detail, deployFailed(d.number, d.ref)) {
		return nil
	}
	return strings.Split(sentTo.String, ",")
}
