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
	recordTimeout   = 30 * time.Second
	maxPayloadBytes = 1024
)

// Payload is the job's payload: fixed words and ids only.
type Payload struct {
	Kind        string `json:"kind"`
	SeqBefore   int64  `json:"seq_before"`
	BootID      string `json:"boot_id"`
	RequestedBy string `json:"requested_by"`
	// FollowSeq > 0 makes a follow-only job (ServerDock restarted mid-run): it writes no
	// request, it follows run FollowSeq to its end and records the outcome.
	FollowSeq int64 `json:"follow_seq,omitempty"`
	// EnableJobs: this check is the one that turns the server buttons on (plan 0049 D13).
	EnableJobs bool `json:"enable_jobs,omitempty"`
}

// enableRequest is the second request file of a check that turns the server buttons on.
const enableRequest = "enable-jobs"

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
	if d.EndOverdue != nil {
		d.EndOverdue(ctx)
	}
	if checks.HostChangeArmed(d.FS) {
		return TextDeadman
	}
	if jobID == 0 && d.Jobs != nil {
		if active, err := d.Jobs.HostUpdateActive(ctx); err != nil || active {
			return TextAlreadyActive
		}
		if active, err := d.Jobs.HostJobActive(ctx); err != nil || active {
			return TextServerJob
		}
	}
	// An upgrade restarts Docker and a reboot stops everything: neither may land in the
	// middle of an adoption, between two tries of its return included.
	if kind != checks.UpdateCheck && d.Jobs != nil {
		if busy, err := d.Jobs.AdoptionUnderWay(ctx); err != nil || busy {
			return TextAdopting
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

// failure is a fixed text a job ends with; alert says the loud alert is raised for it.
type failure struct {
	text  string
	alert bool
}

func (f failure) Error() string { return f.text }

// runFailure is the failure of a run that started and ended failed.
func (d *Deps) runFailure(r *checks.UpdateRun) failure {
	return failure{text: d.reasonText(r.Reason), alert: r.Kind == checks.UpdateUpgrade && alertReason(r.Reason)}
}

// RunJob is the scheduler's run function for a host_update job.
func (d *Deps) RunJob(ctx context.Context, j jobs.Job) error {
	p, err := decodePayload(j.Payload)
	if err != nil {
		return err
	}
	if p.FollowSeq > 0 {
		// The run may not be on file yet (the runner was alive but had not written it): wait for it like pickUp does.
		start := d.now()
		for {
			if h, serr := d.Status(); serr == nil && h.Run != nil && h.Run.Seq == p.FollowSeq && h.Run.Kind == p.Kind {
				return d.end(ctx, j, p, p.FollowSeq, d.follow(ctx, p, h.Run))
			}
			if d.now().Sub(start) >= startWithin {
				// The runner that was alive refused its request (or wrote nothing): say so, never "succeeded".
				if h, serr := d.Status(); serr == nil {
					if f := h.LastRefusal; f != nil && f.Kind == p.Kind && f.Seq == p.FollowSeq-1 && !f.At.Before(start.Add(-startWithin)) {
						return d.end(ctx, j, p, 0, failure{text: refusalText(f.Reason)})
					}
				}
				return d.end(ctx, j, p, 0, failure{text: "The server did not start the update. See `journalctl -u serverdock-host-update-" + p.Kind + "`."})
			}
			if err := d.sleep(ctx, pollEvery); err != nil {
				return d.end(ctx, j, p, 0, err)
			}
		}
	}
	if text := d.Refuse(ctx, p.Kind, j.ID); text != "" {
		return d.end(ctx, j, p, 0, failure{text: text})
	}
	req := d.requests() + "/" + p.Kind
	reqAt := d.now()
	// A plain check never turns the server buttons on: a leftover goes first. The one that
	// does writes it before the check, which is what starts root.
	enable := d.requests() + "/" + enableRequest
	if p.Kind == checks.UpdateCheck {
		if err := os.Remove(enable); err != nil && !errors.Is(err, os.ErrNotExist) {
			return d.end(ctx, j, p, 0, failure{text: "An earlier request could not be withdrawn."})
		}
		defer func() { _ = os.Remove(enable) }()
	}
	if p.EnableJobs {
		if _, err := writeRequest(enable); err != nil {
			return d.end(ctx, j, p, 0, failure{text: "The request could not be written."})
		}
	}
	ctime, err := writeRequest(req)
	if err != nil {
		text := "The request could not be written."
		if errors.Is(err, os.ErrExist) {
			text = TextAlreadyAwait
		}
		return d.end(ctx, j, p, 0, failure{text: text})
	}
	var seq int64
	run, ferr := d.pickUp(ctx, p, req, reqAt, ctime)
	if ferr == nil {
		seq, ferr = run.Seq, d.follow(ctx, p, run)
	}
	if p.EnableJobs && ctx.Err() == nil {
		ferr = d.enabled(reqAt, ferr)
	}
	return d.end(ctx, j, p, seq, ferr)
}

// enabled is the result of the check that turns the server buttons on: what root recorded
// about the buttons, whatever became of the check for updates itself.
func (d *Deps) enabled(since time.Time, checkErr error) error {
	if d.EnableOutcome != nil {
		on, text, found := d.EnableOutcome(since)
		switch {
		case found && on:
			return nil
		case found:
			return failure{text: text}
		}
	}
	if checkErr != nil {
		return checkErr
	}
	return failure{text: TextNotEnabled}
}

// EnableServerButtons queues the check that turns the server buttons on (plan 0049 D13).
// The caller has checked that it may; the queue allows one job on the server at a time.
func (d *Deps) EnableServerButtons(ctx context.Context, requestedBy string) (int64, error) {
	if d.Queue == nil {
		return 0, actions.Unavailable("server updates are not available on this server")
	}
	if text := d.Refuse(ctx, checks.UpdateCheck, 0); text != "" {
		return 0, actions.Conflict("%s", text)
	}
	h, err := d.Status()
	if err != nil {
		return 0, actions.Conflict("%s", textBadStatus)
	}
	raw, _ := json.Marshal(Payload{Kind: checks.UpdateCheck, SeqBefore: h.Seq, BootID: d.CurrentBootID(), RequestedBy: requestedBy, EnableJobs: true})
	id, inserted, err := d.Queue.EnqueueHostUpdate(ctx, raw)
	if err != nil {
		return 0, busyError(err)
	}
	if !inserted {
		return 0, actions.Conflict("%s", TextAlreadyActive)
	}
	return id, nil
}

// busyError words the queue's refusal of a second job on the server.
func busyError(err error) error {
	var busy *jobs.HostBusyError
	if !errors.As(err, &busy) {
		return err
	}
	if busy.Kind == jobs.KindUpdate {
		return actions.Conflict("%s", TextSelfUpdate)
	}
	return actions.Conflict("%s", TextServerJob)
}

// writeRequest creates the empty request file: O_EXCL and O_NOFOLLOW, 0600. Nothing is
// written into it; root only asks whether it exists.
func writeRequest(path string) (time.Time, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return time.Time{}, err
	}
	ctime := fileCTime(f) // the file is not touched again: root records the same change time
	return ctime, f.Close()
}

// pickUp waits for root to start the run (Seq > seq_before and the same kind) or to refuse it.
func (d *Deps) pickUp(ctx context.Context, p Payload, req string, reqAt time.Time, ctime time.Time) (*checks.UpdateRun, error) {
	consumed := false
	for {
		if h, err := d.Status(); err == nil {
			if r := h.Run; r != nil && r.Seq > p.SeqBefore && r.Kind == p.Kind {
				return r, nil
			}
			if f := h.LastRefusal; f != nil && f.Kind == p.Kind && f.Seq == p.SeqBefore && !ctime.IsZero() && f.CTime.Equal(ctime) {
				return nil, failure{text: refusalText(f.Reason)}
			}
		}
		elapsed := d.now().Sub(reqAt)
		if !consumed && elapsed >= pickUpAfter {
			switch err := os.Remove(req); {
			case err == nil:
				// Nobody took the request: fail honestly.
				return nil, failure{text: fmt.Sprintf("The server did not pick up the request. Check `sudo systemctl status serverdock-host-update-%[1]s.path`; if it failed, run `sudo systemctl reset-failed serverdock-host-update-%[1]s.path`.", p.Kind)}
			case errors.Is(err, os.ErrNotExist):
				consumed = true // root has taken it: keep following
			default:
				return nil, failure{text: "The request could not be withdrawn."}
			}
		}
		if consumed && elapsed >= startWithin {
			return nil, failure{text: fmt.Sprintf("The server took the request but did not start within 60 s; see `journalctl -u serverdock-host-update-%s`", p.Kind)}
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
		if r.State == checks.RunRunning && d.gone(r) {
			// Asked after the status was read: the run may just have ended. Look once more.
			if h, err := d.Status(); err == nil && h.Run != nil && h.Run.Seq == first.Seq && h.Run.State != checks.RunRunning {
				r = h.Run
			}
		}
		switch {
		case r.State == checks.RunSucceeded:
			return nil
		case r.State == checks.RunFailed:
			return d.runFailure(r)
		case r.State != checks.RunRebooting && d.gone(r):
			return failure{text: d.interruptedText(), alert: r.Kind == checks.UpdateUpgrade}
		case r.State == checks.RunRebooting:
			if rebootSince.IsZero() {
				rebootSince = d.now()
			}
			if d.now().Sub(rebootSince) >= rebootWithin {
				return failure{text: TextNoRestart10, alert: true}
			}
		}
		if err := d.sleep(ctx, pollEvery); err != nil {
			return err // a shutdown during a reboot: the scheduler leaves the row running
		}
	}
}

// end records the outcome (the audit row and, for a run that started and ended badly, the
// alert) and returns err unchanged. A shutdown records nothing: the boot pass settles the job.
// Any other end of the context (the scheduler's time limit) is a failure of the job.
func (d *Deps) end(ctx context.Context, j jobs.Job, p Payload, seq int64, err error) error {
	if err != nil && ctx.Err() != nil {
		if errors.Is(context.Cause(ctx), jobs.ErrShutdown) {
			return err
		}
		if !errors.As(err, new(failure)) {
			err = failure{text: TextJobTimeout, alert: p.Kind == checks.UpdateUpgrade}
		}
	}
	state := "succeeded"
	if err != nil {
		state = "failed"
		var f failure
		if errors.As(err, &f) && f.alert && d.Alert != nil {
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
