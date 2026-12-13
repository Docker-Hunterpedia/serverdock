package hostupdate

import (
	"context"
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
	for _, k := range checks.UpdateKinds {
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
		state, text, seq, alert := d.settleOne(p, err != nil)
		ok, serr := s.SettleRunning(ctx, row.ID, state, text)
		if serr != nil || !ok {
			continue
		}
		n++
		rec := state
		if strings.HasPrefix(text, TextInterrupted) {
			rec = "interrupted"
		}
		d.record(row.ID, p.Kind, rec, seq)
		if alert && d.Alert != nil {
			d.Alert(row.ID)
		}
	}
	return n
}

// settleOne decides one job: its terminal state, the fixed text, the run's seq and whether the
// alert is raised.
func (d *Deps) settleOne(p Payload, bad bool) (state, text string, seq int64, alert bool) {
	if bad {
		return "failed", "The server update job could not be read.", 0, false
	}
	cur := d.CurrentBootID()
	if p.Kind == checks.UpdateReboot {
		if cur != "" && p.BootID != "" && cur != p.BootID {
			return "succeeded", TextRestarted, 0, false
		}
		return "failed", TextNoRestart, 0, true
	}
	h, err := d.Status()
	if err != nil || h.Run == nil || h.Run.Seq <= p.SeqBefore || h.Run.Kind != p.Kind {
		return "failed", "The server did not start the update.", 0, p.Kind == checks.UpdateUpgrade
	}
	r := h.Run
	switch {
	case r.State == checks.RunSucceeded:
		return "succeeded", "", r.Seq, false
	case r.State == checks.RunFailed:
		return "failed", reasonText(r.Kind, r.Reason), r.Seq, p.Kind == checks.UpdateUpgrade
	case Interrupted(r, cur):
		t := TextInterrupted
		if d.DpkgInterrupted() {
			t += TextDpkgHint
		}
		return "failed", t, r.Seq, p.Kind == checks.UpdateUpgrade
	}
	return "failed", TextRestartedMid, r.Seq, false
}
