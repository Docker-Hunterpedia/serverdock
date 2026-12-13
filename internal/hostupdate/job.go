package hostupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// The job host_update (plan 0030 D8): write the request, wait for root to pick it up, follow
// the run until it is terminal, and end with a fixed text. It never copies apt output.

const (
	pollEvery       = 2 * time.Second
	pickUpAfter     = 30 * time.Second
	startWithin     = 60 * time.Second
	rebootWithin    = 10 * time.Minute
	refusalSlack    = 2 * time.Second
	recordTimeout   = 30 * time.Second
	maxPayloadBytes = 1024
)

// Payload is the job's payload: fixed words and ids only.
type Payload struct {
	Kind        string `json:"kind"`
	SeqBefore   int64  `json:"seq_before"`
	BootID      string `json:"boot_id"`
	RequestedBy string `json:"requested_by"`
}

func decodePayload(b []byte) (Payload, error) {
	var p Payload
	if len(b) > maxPayloadBytes || json.Unmarshal(b, &p) != nil || !checks.ValidUpdateKind(p.Kind) || p.SeqBefore < 0 {
		return Payload{}, errors.New("the server update job has no valid request")
	}
	return p, nil
}

// Refuse returns the fixed text of the first reason a request of kind cannot go ahead now, or
// "". jobID is the host_update job asking at its own start (0 at the action): the row itself
// is then not "another update already running", and not "another job" for a reboot.
func (d *Deps) Refuse(ctx context.Context, kind string, jobID int64) string {
	if checks.HostUpdatesAvailability(d.FS) != checks.HostUpdatesOn {
		return TextNotOn
	}
	if d.SelfUpdating != nil && d.SelfUpdating(ctx) {
		return TextSelfUpdate
	}
	if d.Paused != nil && d.Paused() {
		return TextPaused
	}
	if checks.HostChangeArmed(d.FS) {
		return TextDeadman
	}
	if jobID == 0 && d.Jobs != nil {
		if active, err := d.Jobs.HostUpdateActive(ctx); err != nil || active {
			return TextAlreadyActive
		}
	}
	if kind == checks.UpdateReboot {
		if d.Jobs != nil && d.BootID != nil {
			others, err := d.Jobs.OtherRunning(ctx, d.BootID(), jobID)
			if err != nil || len(others) > 0 {
				return TextOtherJobs
			}
		}
		if up, ok := checks.Uptime(d.FS); !ok || up < 600*time.Second {
			return refusalText(checks.ReasonTooSoon)
		}
		if h, err := d.Status(); err == nil {
			n := 0
			for _, t := range h.Reboots {
				if d.now().Sub(t) < 24*time.Hour {
					n++
				}
			}
			if n >= 3 {
				return refusalText(checks.ReasonTooMany)
			}
		}
	}
	return ""
}

type failure struct{ text string }

func (f failure) Error() string { return f.text }

// RunJob is the scheduler's run function for a host_update job.
func (d *Deps) RunJob(ctx context.Context, j jobs.Job) error {
	p, err := decodePayload(j.Payload)
	if err != nil {
		return err
	}
	if text := d.Refuse(ctx, p.Kind, j.ID); text != "" {
		return d.end(ctx, j, p, 0, failure{text})
	}
	req := d.requests() + "/" + p.Kind
	reqAt := d.now()
	if err := writeRequest(req); err != nil {
		text := "The request could not be written."
		if errors.Is(err, os.ErrExist) {
			text = TextAlreadyAwait
		}
		return d.end(ctx, j, p, 0, failure{text})
	}
	run, perr := d.pickUp(ctx, p, req, reqAt)
	if perr != nil {
		return d.end(ctx, j, p, 0, perr)
	}
	ferr := d.follow(ctx, p, run)
	return d.end(ctx, j, p, run.Seq, ferr)
}

// writeRequest creates the empty request file: O_EXCL and O_NOFOLLOW, 0600. Nothing is
// written into it; root only asks whether it exists.
func writeRequest(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	return f.Close()
}

// pickUp waits for root to start the run (Seq > seq_before and the same kind) or to refuse it.
func (d *Deps) pickUp(ctx context.Context, p Payload, req string, reqAt time.Time) (*checks.UpdateRun, error) {
	consumed := false
	for {
		if h, err := d.Status(); err == nil {
			if r := h.Run; r != nil && r.Seq > p.SeqBefore && r.Kind == p.Kind {
				return r, nil
			}
			if f := h.LastRefusal; f != nil && f.Kind == p.Kind && f.Seq == p.SeqBefore && !f.At.Before(reqAt.Add(-refusalSlack)) {
				return nil, failure{refusalText(f.Reason)}
			}
		}
		elapsed := d.now().Sub(reqAt)
		if !consumed && elapsed >= pickUpAfter {
			switch err := os.Remove(req); {
			case err == nil:
				// Nobody took the request: fail honestly.
				return nil, failure{fmt.Sprintf("The server did not pick up the request. Check `sudo systemctl status serverdock-host-update-%[1]s.path`; if it failed, run `sudo systemctl reset-failed serverdock-host-update-%[1]s.path`.", p.Kind)}
			case errors.Is(err, os.ErrNotExist):
				consumed = true // root has taken it: keep following
			default:
				return nil, failure{"The request could not be withdrawn."}
			}
		}
		if consumed && elapsed >= startWithin {
			return nil, failure{fmt.Sprintf("The server took the request but did not start within 60 s; see `journalctl -u serverdock-host-update-%s`", p.Kind)}
		}
		if err := d.sleep(ctx, pollEvery); err != nil {
			return nil, err
		}
	}
}

// follow polls status.json until the run is terminal. For a reboot it waits for the shutdown.
func (d *Deps) follow(ctx context.Context, p Payload, first *checks.UpdateRun) error {
	var rebootSince time.Time
	for {
		r := first
		if h, err := d.Status(); err == nil && h.Run != nil && h.Run.Seq == first.Seq {
			r = h.Run
		}
		switch {
		case r.State == checks.RunSucceeded:
			return nil
		case r.State == checks.RunFailed:
			return failure{reasonText(r.Kind, r.Reason)}
		case Interrupted(r, d.CurrentBootID()) && r.State != checks.RunRebooting:
			t := TextInterrupted
			if d.DpkgInterrupted() {
				t += TextDpkgHint
			}
			return failure{t}
		case r.State == checks.RunRebooting:
			if rebootSince.IsZero() {
				rebootSince = d.now()
			}
			if d.now().Sub(rebootSince) >= rebootWithin {
				return failure{TextNoRestart10}
			}
		}
		if err := d.sleep(ctx, pollEvery); err != nil {
			return err // a shutdown during a reboot: the scheduler leaves the row running
		}
	}
}

// end records the outcome (the audit row and, for an upgrade, the alert) and returns err
// unchanged. A cancelled context (a shutdown) records nothing: the boot pass settles the job.
func (d *Deps) end(ctx context.Context, j jobs.Job, p Payload, seq int64, err error) error {
	if ctx.Err() != nil && err != nil && !errors.As(err, new(failure)) {
		return err
	}
	state := "succeeded"
	if err != nil {
		state = "failed"
		if p.Kind == checks.UpdateUpgrade && d.Alert != nil {
			d.Alert(j.ID)
		}
	}
	d.record(j.ID, p.Kind, state, seq)
	return err
}

// record writes the job's outcome as the system actor (host.update_recorded). Fixed words only.
func (d *Deps) record(job int64, kind, state string, seq int64) {
	if d.Act == nil {
		return
	}
	raw, _ := json.Marshal(RecordedIn{Kind: kind, State: state, Seq: seq})
	ctx, cancel := context.WithTimeout(context.Background(), recordTimeout)
	defer cancel()
	if _, err := d.Act.Invoke(ctx, ActionRecorded, raw, actions.Options{RequestID: jobs.RequestID(job, 1)}); err != nil {
		d.log().Warn("a server update could not be recorded", "job", job)
	}
}

// RecordedIn is the input of host.update_recorded.
type RecordedIn struct {
	Kind  string `json:"kind" doc:"check, upgrade or reboot"`
	State string `json:"state" doc:"succeeded, failed or interrupted"`
	Seq   int64  `json:"seq" doc:"the run's number, 0 when it never started"`
}

// Validate implements actions.Validator.
func (in RecordedIn) Validate() error {
	switch in.State {
	case "succeeded", "failed", "interrupted":
	default:
		return errors.New("state must be succeeded, failed or interrupted")
	}
	if !checks.ValidUpdateKind(in.Kind) {
		return errors.New("kind must be check, upgrade or reboot")
	}
	if in.Seq < 0 {
		return errors.New("seq must not be negative")
	}
	return nil
}

// RecordedOut is the output of host.update_recorded.
type RecordedOut struct {
	Recorded bool `json:"recorded"`
}
