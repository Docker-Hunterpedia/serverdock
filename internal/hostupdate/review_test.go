package hostupdate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// B2: a refusal, a request nobody picked up and a "changed" list raise no alert.
func TestNoAlertWithoutARunThatEndedBadly(t *testing.T) {
	r := newRig(t)
	if err := r.d.RunJob(context.Background(), r.job("upgrade", 0)); err == nil || !strings.Contains(err.Error(), "did not pick up") {
		t.Fatalf("%v", err)
	}
	if len(r.alerts) != 0 {
		t.Errorf("not picked up: %v", r.alerts)
	}
	r = newRig(t)
	r.d.Paused = func() bool { return true }
	_ = r.d.RunJob(context.Background(), r.job("upgrade", 0))
	if len(r.alerts) != 0 {
		t.Errorf("paused: %v", r.alerts)
	}
	// A refusal root recorded for this very request (same change time).
	r = newRig(t)
	r.onSleep = func(n int) {
		if n == 1 {
			f, _ := os.Open(filepath.Join(r.d.Requests, "upgrade"))
			ct := fileCTime(f)
			f.Close()
			os.Remove(filepath.Join(r.d.Requests, "upgrade"))
			r.setStatus(func(h *checks.HostUpdates) {
				h.LastRefusal = &checks.Refusal{Kind: "upgrade", Reason: checks.ReasonLowDisk, At: r.clock, CTime: ct}
			})
		}
	}
	if err := r.d.RunJob(context.Background(), r.job("upgrade", 0)); err == nil || err.Error() != refusalText(checks.ReasonLowDisk) || len(r.alerts) != 0 {
		t.Errorf("refusal: %v %v", err, r.alerts)
	}
	// A refusal of an earlier request (another change time) is not this request's answer.
	r = newRig(t)
	r.onSleep = func(n int) {
		if n == 1 {
			r.setStatus(func(h *checks.HostUpdates) {
				h.LastRefusal = &checks.Refusal{Kind: "upgrade", Reason: checks.ReasonLowDisk, At: r.clock, CTime: time.Unix(1, 0)}
			})
		}
		if n == 3 {
			r.rootStarts("upgrade", 1, checks.RunSucceeded, "")
		}
	}
	if err := r.d.RunJob(context.Background(), r.job("upgrade", 0)); err != nil {
		t.Errorf("an older refusal ended the job: %v", err)
	}
}

// B4: a run that says "running" while no runner holds the lock is interrupted, in the job's
// follow and in the status; a live runner is not.
func TestDeadRunnerCountsAsInterrupted(t *testing.T) {
	r := newRig(t)
	alive := true
	r.d.RunnerAlive = func() bool { return alive }
	r.onSleep = func(n int) {
		if n == 1 {
			r.rootStarts("upgrade", 1, checks.RunRunning, "")
		}
		if n == 4 {
			alive = false
		}
	}
	err := r.d.RunJob(context.Background(), r.job("upgrade", 0))
	if err == nil || err.Error() != TextInterrupted {
		t.Fatalf("%v", err)
	}
	if len(r.alerts) != 1 {
		t.Errorf("an interrupted upgrade alerts: %v", r.alerts)
	}
	st, _ := r.d.status(context.Background())
	if st.Run == nil || !st.Run.Interrupted {
		t.Errorf("status: %+v", st.Run)
	}
	alive = true
	if st, _ = r.d.status(context.Background()); st.Run.Interrupted {
		t.Error("a live runner is not interrupted")
	}
	// A reboot waiting for the shutdown has no runner by design.
	alive = false
	r.setStatus(func(h *checks.HostUpdates) { h.Run.Kind = "reboot"; h.Run.State = checks.RunRebooting })
	if st, _ = r.d.status(context.Background()); st.Run.Interrupted {
		t.Error("rebooting without a runner is normal")
	}
}

// B3: the status carries the newest job with its fixed text.
type jobsWithLatest struct {
	fakeJobs
	job jobs.HostJob
}

func (j *jobsWithLatest) LatestHostUpdate(context.Context) (jobs.HostJob, bool, error) {
	return j.job, j.job.ID != 0, nil
}

func TestStatusCarriesTheJob(t *testing.T) {
	r := newRig(t)
	j := &jobsWithLatest{job: jobs.HostJob{ID: 5, State: "failed", Error: TextPaused}}
	r.d.Jobs = j
	st, err := r.d.status(context.Background())
	if err != nil || st.Job == nil || st.Job.ID != 5 || st.Job.State != "failed" || st.Job.Error != TextPaused {
		t.Fatalf("%+v %v", st.Job, err)
	}
}

// L1: an install carries the list that was shown; a different last check refuses it.
func TestUpgradeNeedsTheListThatWasShown(t *testing.T) {
	r := newRig(t)
	sum := strings.Repeat("ab", 32)
	r.setStatus(func(h *checks.HostUpdates) {
		h.LastCheck = &checks.CheckResult{At: r.clock, Pending: 1, ListSHA256: sum, Packages: []checks.PendingPackage{{Name: "curl", To: "8.5.0-3"}}}
	})
	ctx := context.Background()
	if _, err := r.d.enqueue(ctx, actions.Call{}, "upgrade", strings.Repeat("cd", 32)); err == nil {
		t.Error("another list was accepted")
	}
	if _, err := r.d.enqueue(ctx, actions.Call{}, "upgrade", ""); err == nil {
		t.Error("no list was accepted")
	}
	if len(r.q.payloads) != 0 {
		t.Error("a refused install was queued")
	}
	if _, err := r.d.enqueue(ctx, actions.Call{}, "upgrade", sum); err != nil {
		t.Errorf("the shown list: %v", err)
	}
	if (UpgradeIn{ListSHA256: "x"}).Validate() == nil {
		t.Error("a short hash was valid")
	}
}

// A9: no guess for an unknown server name.
func TestUnknownHostnameBlocksInstallAndRestart(t *testing.T) {
	if SafeHostname("bad name!") != "" || SafeHostname("vps-1") != "vps-1" {
		t.Error("SafeHostname")
	}
	r := newRig(t)
	r.d.Hostname = ""
	for _, k := range []string{"upgrade", "reboot"} {
		if _, err := r.d.enqueue(context.Background(), actions.Call{}, k, strings.Repeat("ab", 32)); err == nil || !strings.Contains(err.Error(), "server name is unknown") {
			t.Errorf("%s: %v", k, err)
		}
	}
	if _, err := r.d.enqueue(context.Background(), actions.Call{}, "check", ""); err != nil {
		t.Errorf("a check needs no name: %v", err)
	}
}

// M7: ServerDock restarted while root's run goes on: a follow-only job takes it to its end.
func TestSettleQueuesAFollowOnlyJob(t *testing.T) {
	r := newRig(t)
	r.d.RunnerAlive = func() bool { return true }
	r.setStatus(func(h *checks.HostUpdates) {
		h.Seq = 4
		h.Run = &checks.UpdateRun{Seq: 4, Kind: "upgrade", State: checks.RunRunning, BootID: bootA, StartedAt: r.clock}
	})
	s := &fakeSettler{rows: []jobs.RunningPayload{row(9, "upgrade", 3)}}
	r.d.SettleInterrupted(context.Background(), s, "sched")
	if len(r.q.payloads) != 1 {
		t.Fatalf("queued: %d", len(r.q.payloads))
	}
	var p Payload
	json.Unmarshal(r.q.payloads[0], &p)
	if p.FollowSeq != 4 || p.Kind != "upgrade" {
		t.Fatalf("%+v", p)
	}
	// The follow-only job writes no request, and ends with the run's own outcome and alert.
	r.onSleep = func(n int) {
		if n == 2 {
			r.rootStarts("upgrade", 4, checks.RunFailed, checks.ReasonAptFailed)
		}
	}
	err := r.d.RunJob(context.Background(), jobs.Job{ID: 11, Kind: jobs.KindHostUpdate, Payload: r.q.payloads[0]})
	if err == nil || err.Error() != TextAptFailed || len(r.alerts) != 1 {
		t.Errorf("%v %v", err, r.alerts)
	}
	if r.requestExists("upgrade") {
		t.Error("a follow-only job wrote a request")
	}
	// A run that is gone is not followed.
	s = &fakeSettler{rows: []jobs.RunningPayload{row(9, "upgrade", 3)}}
	r.d.RunnerAlive = func() bool { return false }
	r.setStatus(func(h *checks.HostUpdates) { h.Run.State = checks.RunRunning; h.Run.FinishedAt = time.Time{} })
	n := len(r.q.payloads)
	r.d.SettleInterrupted(context.Background(), s, "sched")
	if len(r.q.payloads) != n {
		t.Error("a dead run was followed")
	}
}

// L6: the scheduler's time limit is a failure of the job (with the alert for an upgrade); a shutdown is not.
func TestTimeoutIsAFailureAndShutdownIsNot(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancelCause(context.Background())
	r.onSleep = func(n int) {
		if n == 1 {
			r.rootStarts("upgrade", 1, checks.RunRunning, "")
		}
		if n == 3 {
			cancel(context.DeadlineExceeded)
		}
	}
	err := r.d.RunJob(ctx, r.job("upgrade", 0))
	if err == nil || err.Error() != TextJobTimeout || len(r.alerts) != 1 {
		t.Errorf("timeout: %v %v", err, r.alerts)
	}
	r = newRig(t)
	ctx, cancel = context.WithCancelCause(context.Background())
	r.onSleep = func(n int) {
		if n == 1 {
			r.rootStarts("upgrade", 1, checks.RunRunning, "")
		}
		if n == 3 {
			cancel(jobs.ErrShutdown)
		}
	}
	err = r.d.RunJob(ctx, r.job("upgrade", 0))
	if err == nil || len(r.alerts) != 0 || len(r.act.calls) != 0 {
		t.Errorf("shutdown: %v %v %v", err, r.alerts, r.act.calls)
	}
}

// A runner that was alive at settle and then refused its request: the follow-only job ends with
// that refusal, never "succeeded"; an old refusal is not taken for it.
func TestFollowOnlyJobReportsARefusal(t *testing.T) {
	r := newRig(t)
	r.setStatus(func(h *checks.HostUpdates) {
		h.Seq = 3
		h.LastRefusal = &checks.Refusal{Kind: "upgrade", Reason: checks.ReasonBusy, At: r.clock.Add(-time.Hour), Seq: 3}
	})
	raw, _ := json.Marshal(Payload{Kind: "upgrade", SeqBefore: 3, FollowSeq: 4, RequestedBy: "system"})
	r.onSleep = func(n int) {
		if n == 2 {
			r.setStatus(func(h *checks.HostUpdates) {
				h.LastRefusal = &checks.Refusal{Kind: "upgrade", Reason: checks.ReasonTooSoon, At: r.clock, Seq: 3}
			})
		}
	}
	err := r.d.RunJob(context.Background(), jobs.Job{ID: 12, Kind: jobs.KindHostUpdate, Payload: raw})
	if err == nil || err.Error() != refusalText(checks.ReasonTooSoon) {
		t.Fatalf("got %v", err)
	}
	if len(r.alerts) != 0 {
		t.Errorf("a refusal raised the alert: %v", r.alerts)
	}

	// Nothing refused and nothing ran: it says the update did not start.
	r2 := newRig(t)
	r2.setStatus(func(h *checks.HostUpdates) {
		h.Seq = 3
		h.LastRefusal = &checks.Refusal{Kind: "upgrade", Reason: checks.ReasonBusy, At: r2.clock.Add(-time.Hour), Seq: 3}
	})
	err = r2.d.RunJob(context.Background(), jobs.Job{ID: 13, Kind: jobs.KindHostUpdate, Payload: raw})
	if err == nil || !strings.HasPrefix(err.Error(), "The server did not start the update.") {
		t.Fatalf("got %v", err)
	}
}
