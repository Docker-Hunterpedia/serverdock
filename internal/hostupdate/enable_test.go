package hostupdate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

func enableJob(enable bool) jobs.Job {
	b, _ := json.Marshal(Payload{Kind: checks.UpdateCheck, BootID: bootA, RequestedBy: "1", EnableJobs: enable})
	return jobs.Job{ID: 7, Kind: jobs.KindHostUpdate, Payload: b}
}

// Plan 0049 D13: only the button's check writes enable-jobs, and a plain check removes a
// leftover before root can see it.
func TestOnlyTheButtonAsksForTheServerButtons(t *testing.T) {
	for _, enable := range []bool{false, true} {
		r := newRig(t)
		if err := os.WriteFile(filepath.Join(r.d.Requests, "enable-jobs"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		seen := false
		r.onSleep = func(n int) {
			if n == 1 {
				seen = r.requestExists("enable-jobs")
				if st, err := os.Lstat(filepath.Join(r.d.Requests, "enable-jobs")); seen && (err != nil || st.Size() != 0 || st.ModTime().Before(time.Now().Add(-time.Minute))) {
					t.Error("not a fresh, empty file")
				}
				r.rootStarts(checks.UpdateCheck, 1, checks.RunSucceeded, "")
			}
		}
		r.d.EnableOutcome = func(time.Time) (bool, string, bool) { return true, "", true }
		if err := r.d.RunJob(context.Background(), enableJob(enable)); err != nil {
			t.Fatalf("enable %v: %v", enable, err)
		}
		if seen != enable {
			t.Errorf("enable %v: root would see the request: %v", enable, seen)
		}
		if r.requestExists("enable-jobs") {
			t.Errorf("enable %v: the file was left", enable)
		}
	}
}

// The job's result is what root recorded about the buttons, not the check's.
func TestEnableOutcomeDecidesTheJob(t *testing.T) {
	for name, c := range map[string]struct {
		check      string
		on, found  bool
		text, want string
	}{
		"on, the check too soon": {"refused", true, true, "", ""},
		"failed":                 {checks.RunSucceeded, false, true, "a foreign file", "a foreign file"},
		"nothing recorded":       {checks.RunSucceeded, false, false, "", TextNotEnabled},
		"the check refused":      {"refused", false, false, "", refusalText(checks.ReasonBusy)},
	} {
		if c.check == "refused" && runtime.GOOS != "linux" {
			continue // the refusal is matched by the request's change time, which only Linux reads
		}
		r := newRig(t)
		r.onSleep = func(n int) {
			if n != 1 {
				return
			}
			if c.check == "refused" {
				f, err := os.Open(filepath.Join(r.d.Requests, "check"))
				if err != nil {
					t.Fatal(err)
				}
				ctime := fileCTime(f)
				f.Close()
				_ = os.Remove(filepath.Join(r.d.Requests, "check"))
				r.setStatus(func(h *checks.HostUpdates) {
					h.LastRefusal = &checks.Refusal{Kind: checks.UpdateCheck, Reason: checks.ReasonBusy, At: r.clock, CTime: ctime}
				})
				return
			}
			r.rootStarts(checks.UpdateCheck, 1, c.check, "")
		}
		r.d.EnableOutcome = func(time.Time) (bool, string, bool) { return c.on, c.text, c.found }
		err := r.d.RunJob(context.Background(), enableJob(true))
		if c.want == "" && err != nil || c.want != "" && (err == nil || err.Error() != c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestEnableServerButtonsQueuesACheck(t *testing.T) {
	r := newRig(t)
	id, err := r.d.EnableServerButtons(context.Background(), "1")
	if err != nil || id == 0 || len(r.q.payloads) != 1 {
		t.Fatalf("%d %v", id, err)
	}
	p, err := decodePayload(r.q.payloads[0])
	if err != nil || !p.EnableJobs || p.Kind != checks.UpdateCheck {
		t.Errorf("%+v %v", p, err)
	}
	r.d.SelfUpdating = func(context.Context) bool { return true }
	if _, err := r.d.EnableServerButtons(context.Background(), "1"); err == nil {
		t.Error("queued during a self-update")
	}
}

func TestLeftoverEnableRequestIsRemovedAtStart(t *testing.T) {
	r := newRig(t)
	if err := os.WriteFile(filepath.Join(r.d.Requests, "enable-jobs"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.d.CleanLeftovers()
	if r.requestExists("enable-jobs") {
		t.Error("left")
	}
}
