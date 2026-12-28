package hostupdate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Settler is the part of the job store the boot pass uses.
type Settler interface {
	RunningHostUpdates(ctx context.Context, bootID string) ([]jobs.RunningPayload, error)
	SettleRunning(ctx context.Context, id int64, state, errText string) (bool, error)
}

// CleanLeftovers removes request files left in the request directory (plan 0030 D8): at the
// start of the service nothing is waiting for root. A leftover cannot start an upgrade at boot
// anyway (root's st_ctime rule); this keeps the directory clean.
func (d *Deps) CleanLeftovers() {
	for _, k := range append([]string{enableRequest}, checks.UpdateKinds...) {
		if err := os.Remove(filepath.Join(d.requests(), k)); err != nil && !os.IsNotExist(err) {
			d.log().Warn("a leftover server update request could not be removed", "kind", k)
		}
	}
}

// SettleInterrupted settles the host_update jobs an earlier ServerDock process left running
// (plan 0030 D8). It runs right after deploy.ResolveInterrupted, which skips the kind.
//
//   - reboot: the current boot id differs from the payload's, so the server restarted
//     (succeeded); the same id means it did not (failed, with a loud alert);
//   - check and upgrade: root's run seq_before+1 decides: terminal is its state; interrupted
//     (another boot id) is failed, with the dpkg hint when it applies; still running in this
//     boot is failed with a fixed note that the update went on by itself.
//
// It returns how many jobs were settled.
func (d *Deps) SettleInterrupted(ctx context.Context, s Settler, bootID string) int {
	rows, err := s.RunningHostUpdates(ctx, bootID)
	if err != nil {
		d.log().Warn("the server update jobs could not be looked at", "err", err.Error())
		return 0
	}
	n := 0
	for _, row := range rows {
		p, err := decodePayload(row.Payload)
		if err != nil {
			p = Payload{Kind: checks.UpdateCheck}
		}
		state, text, seq, alert, follow := d.settleOne(p, err != nil)
		ok, serr := s.SettleRunning(ctx, row.ID, state, text)
		if serr != nil || !ok {
			continue
		}
		n++
		rec := state
		if strings.HasPrefix(text, TextInterrupted) || follow {
			rec = "interrupted" // a follow-only job records the real end
		}
		d.record(row.ID, p.Kind, rec, seq)
		if alert && d.Alert != nil {
			d.Alert(row.ID)
		}
		if follow && d.Queue != nil {
			// ServerDock restarted but the root run goes on: a follow-only job takes it to its end.
			raw, _ := json.Marshal(Payload{Kind: p.Kind, SeqBefore: seq - 1, BootID: d.CurrentBootID(), RequestedBy: "system", FollowSeq: seq})
			if _, inserted, qerr := d.Queue.EnqueueHostUpdate(ctx, raw); qerr != nil {
				d.log().Warn("a server update could not be followed after the restart", "err", qerr.Error())
			} else if !inserted {
				d.log().Warn("a server update is still going but another server update job is queued, so it is not followed", "job", row.ID)
			}
		}
	}
	return n
}

// settleOne decides one job: its terminal state, the fixed text, the run's seq, whether the
// alert is raised and whether a follow-only job takes over (the root run is still going).
func (d *Deps) settleOne(p Payload, bad bool) (state, text string, seq int64, alert, follow bool) {
	if bad {
		return "failed", "The server update job could not be read.", 0, false, false
	}
	cur := d.CurrentBootID()
	if p.Kind == checks.UpdateReboot {
		if cur != "" && p.BootID != "" && cur != p.BootID {
			return "succeeded", TextRestarted, 0, false, false
		}
		return "failed", TextNoRestart, 0, true, false
	}
	h, err := d.Status()
	missing := func() bool { return err != nil || h.Run == nil || h.Run.Seq <= p.SeqBefore || h.Run.Kind != p.Kind }
	if missing() {
		if d.RunnerAlive != nil && d.RunnerAlive() {
			// A root runner is alive but its run is not on file yet: follow the run that comes next.
			return "failed", TextRestartedMid, p.SeqBefore + 1, false, true
		}
		// The runner may have written its end and dropped the lock between the two reads: read once more.
		h, err = d.Status()
		if missing() {
			return "failed", "The server did not start the update.", 0, false, false
		}
	}
	r := h.Run
	switch {
	case r.State == checks.RunSucceeded:
		return "succeeded", "", r.Seq, false, false
	case r.State == checks.RunFailed:
		f := d.runFailure(r)
		return "failed", f.text, r.Seq, f.alert, false
	case d.gone(r):
		return "failed", d.interruptedText(), r.Seq, p.Kind == checks.UpdateUpgrade, false
	}
	return "failed", TextRestartedMid, r.Seq, false, true
}
