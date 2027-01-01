package hostupdate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

const listSHA = "0000000000000000000000000000000000000000000000000000000000000000"

const (
	bootA = "11111111-2222-3333-4444-555555555555"
	bootB = "99999999-2222-3333-4444-555555555555"
)

type fakeQueue struct {
	mu       sync.Mutex
	payloads []json.RawMessage
	insert   bool
}

func (q *fakeQueue) EnqueueHostUpdate(_ context.Context, p json.RawMessage) (int64, bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.insert {
		return 0, false, nil
	}
	q.payloads = append(q.payloads, p)
	return int64(len(q.payloads)), true, nil
}

type fakeJobs struct {
	adopting bool
	active   bool
	others   []jobs.RunningJob
}

func (f *fakeJobs) LatestHostUpdate(context.Context) (jobs.HostJob, bool, error) {
	return jobs.HostJob{}, false, nil
}
func (f *fakeJobs) HostUpdateActive(context.Context) (bool, error) { return f.active, nil }
func (f *fakeJobs) AdoptionUnderWay(context.Context) (bool, error) { return f.adopting, nil }
func (f *fakeJobs) OtherRunning(context.Context, string, int64) ([]jobs.RunningJob, error) {
	return f.others, nil
}

type recAct struct {
	mu    sync.Mutex
	calls []string
}

func (r *recAct) Invoke(_ context.Context, name string, raw json.RawMessage, _ actions.Options) (actions.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, name+" "+string(raw))
	return actions.Result{}, nil
}

type rig struct {
	t     *testing.T
	root  string
	d     *Deps
	q     *fakeQueue
	jobs  *fakeJobs
	act   *recAct
	clock time.Time
	// onSleep runs after the fake clock moved, once per poll.
	onSleep func(n int)
	sleeps  int
	alerts  []int64
}

func newRig(t *testing.T) *rig {
	t.Helper()
	root := t.TempDir()
	r := &rig{t: t, root: root, q: &fakeQueue{insert: true}, jobs: &fakeJobs{}, act: &recAct{}, clock: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
	for _, d := range []string{"/etc", "/proc/sys/kernel/random", "/var/lib/dpkg", "/etc/systemd/system/paths.target.wants"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	req := filepath.Join(root, "requests")
	os.Mkdir(req, 0o700)
	r.file("/etc/os-release", "ID=ubuntu\n")
	r.file("/proc/sys/kernel/random/boot_id", bootA+"\n")
	r.file("/proc/uptime", "100000.0 1.0\n")
	for _, k := range checks.UpdateKinds {
		r.file(checks.UnitPath(k, "path"), checks.UnitHeader+"\n")
		r.file(checks.UnitWantsPath(k), checks.UnitHeader+"\n")
	}
	r.d = &Deps{FS: checks.OSFS{Root: root}, Requests: req, UID: uint32(os.Geteuid()), GID: uint32(os.Getegid()), Hostname: "myhost",
		Queue: r.q, Jobs: r.jobs, Paused: func() bool { return false }, SelfUpdating: func(context.Context) bool { return false },
		BootID: func() string { return "sched" }, Act: r.act, Alert: func(j int64) { r.alerts = append(r.alerts, j) },
		Now: func() time.Time { return r.clock },
		Sleep: func(ctx context.Context, d time.Duration) error {
			if err := context.Cause(ctx); err != nil {
				return err
			}
			r.clock = r.clock.Add(d)
			r.sleeps++
			if r.onSleep != nil {
				r.onSleep(r.sleeps)
			}
			return context.Cause(ctx)
		}}
	return r
}

func (r *rig) file(rel, content string) {
	r.t.Helper()
	p := filepath.Join(r.root, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) w() checks.HostUpdatesWriter {
	return checks.HostUpdatesWriter{Dir: filepath.Join(r.root, checks.HostUpdatesDir), UID: os.Geteuid(), GID: os.Getegid()}
}

func (r *rig) setStatus(f func(h *checks.HostUpdates)) {
	r.t.Helper()
	h, err := r.d.Status()
	if err != nil {
		r.t.Fatal(err)
	}
	f(h)
	if err := r.w().WriteStatus(h); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) job(kind string, seqBefore int64) jobs.Job {
	b, _ := json.Marshal(Payload{Kind: kind, SeqBefore: seqBefore, BootID: bootA, RequestedBy: "1"})
	return jobs.Job{ID: 7, Kind: jobs.KindHostUpdate, Payload: b}
}

func (r *rig) requestExists(kind string) bool {
	_, err := os.Lstat(filepath.Join(r.d.Requests, kind))
	return err == nil
}

// rootStarts is what root writes when it takes the request and starts a run.
func (r *rig) rootStarts(kind string, seq int64, state, reason string) {
	os.Remove(filepath.Join(r.d.Requests, kind))
	r.setStatus(func(h *checks.HostUpdates) {
		h.Seq = seq
		run := &checks.UpdateRun{Seq: seq, Kind: kind, State: state, Reason: reason, BootID: bootA, StartedAt: r.clock}
		if state == checks.RunSucceeded || state == checks.RunFailed {
			run.FinishedAt = r.clock
		}
		h.Run = run
	})
}

// G20
func TestHostUpdateJobFollowsRootRun(t *testing.T) {
	for _, c := range []struct {
		name, state, reason, want string
		alert                     bool
	}{
		{"succeeded", checks.RunSucceeded, "", "", false},
		{"apt failed", checks.RunFailed, checks.ReasonAptFailed, TextAptFailed, true},
		{"timeout", checks.RunFailed, checks.ReasonTimeout, TextTimeout, true},
		{"stopped", checks.RunFailed, checks.ReasonStopped, TextInterrupted, true},
		{"dpkg interrupted", checks.RunFailed, checks.ReasonDpkgInterrupted, TextDpkgInterr + TextDpkgHint, true},
		{"changed", checks.RunFailed, checks.ReasonChanged, TextChanged, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.onSleep = func(n int) {
				switch n {
				case 1:
					r.rootStarts("upgrade", 1, checks.RunRunning, "")
				case 3:
					r.rootStarts("upgrade", 1, c.state, c.reason)
				}
			}
			err := r.d.RunJob(context.Background(), r.job("upgrade", 0))
			if c.want == "" && err != nil || c.want != "" && (err == nil || err.Error() != c.want) {
				t.Fatalf("err %v, want %q", err, c.want)
			}
			// The failure is a fixed text: nothing from a log reached it.
			if err != nil && strings.ContainsAny(err.Error(), "\x1b") {
				t.Error("an escape in the error")
			}
			if len(r.act.calls) != 1 || !strings.HasPrefix(r.act.calls[0], ActionRecorded+" ") {
				t.Errorf("recorded: %v", r.act.calls)
			}
			// B2: only a run that started and ended badly raises the alert; "changed" and a success do not.
			if c.alert && len(r.alerts) != 1 {
				t.Errorf("an upgrade that failed raises one alert: %v", r.alerts)
			}
			if !c.alert && len(r.alerts) != 0 {
				t.Errorf("no alert was expected: %v", r.alerts)
			}
		})
	}
	// A check that fails raises no alert.
	r := newRig(t)
	r.onSleep = func(n int) { r.rootStarts("check", 1, checks.RunFailed, checks.ReasonAptFailed) }
	if err := r.d.RunJob(context.Background(), r.job("check", 0)); err == nil || len(r.alerts) != 0 {
		t.Errorf("check: %v alerts %v", err, r.alerts)
	}
	// An interrupted run (another boot id, not terminal).
	r = newRig(t)
	r.file("/var/lib/dpkg/updates/0001", "x")
	r.onSleep = func(n int) {
		if n == 1 {
			r.rootStarts("upgrade", 1, checks.RunRunning, "")
			r.setStatus(func(h *checks.HostUpdates) { h.Run.BootID = bootB })
		}
	}
	err := r.d.RunJob(context.Background(), r.job("upgrade", 0))
	if err == nil || err.Error() != TextInterrupted+TextDpkgHint {
		t.Errorf("interrupted: %v", err)
	}
}

// G21
func TestPickUp(t *testing.T) {
	t.Run("not picked up: the job withdraws the request and fails", func(t *testing.T) {
		r := newRig(t)
		err := r.d.RunJob(context.Background(), r.job("check", 0))
		if err == nil || !strings.Contains(err.Error(), "did not pick up the request") || !strings.Contains(err.Error(), "reset-failed serverdock-host-update-check.path") {
			t.Fatalf("%v", err)
		}
		if r.requestExists("check") {
			t.Error("the request was left")
		}
		if r.clock.Sub(time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)) < 30*time.Second {
			t.Error("gave up before 30 s")
		}
	})
	t.Run("consumed, then a run appears by 60 s", func(t *testing.T) {
		r := newRig(t)
		r.onSleep = func(n int) {
			if n == 5 { // 10 s: root takes the request
				os.Remove(filepath.Join(r.d.Requests, "check"))
			}
			if n == 25 { // 50 s
				r.rootStarts("check", 1, checks.RunRunning, "")
			}
			if n == 27 {
				r.rootStarts("check", 1, checks.RunSucceeded, "")
			}
		}
		if err := r.d.RunJob(context.Background(), r.job("check", 0)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("consumed and nothing by 60 s", func(t *testing.T) {
		r := newRig(t)
		r.onSleep = func(n int) {
			if n == 5 {
				os.Remove(filepath.Join(r.d.Requests, "check"))
			}
		}
		err := r.d.RunJob(context.Background(), r.job("check", 0))
		if err == nil || err.Error() != "The server took the request but did not start within 60 s; see `journalctl -u serverdock-host-update-check`" {
			t.Fatalf("%v", err)
		}
	})
	t.Run("a matching refusal fails the job with its text", func(t *testing.T) {
		r := newRig(t)
		r.setStatus(func(h *checks.HostUpdates) { h.Seq = 3 })
		r.onSleep = func(n int) {
			if n == 1 {
				f, _ := os.Open(filepath.Join(r.d.Requests, "check"))
				ctime := fileCTime(f)
				f.Close()
				os.Remove(filepath.Join(r.d.Requests, "check"))
				r.setStatus(func(h *checks.HostUpdates) {
					h.LastRefusal = &checks.Refusal{Kind: "check", Reason: checks.ReasonTooSoon, At: r.clock, Seq: 3, CTime: ctime}
				})
			}
		}
		err := r.d.RunJob(context.Background(), r.job("check", 3))
		if err == nil || err.Error() != refusalText(checks.ReasonTooSoon) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("an old refusal of the same kind is not taken for the answer", func(t *testing.T) {
		r := newRig(t)
		r.setStatus(func(h *checks.HostUpdates) {
			h.Seq = 3
			h.LastRefusal = &checks.Refusal{Kind: "check", Reason: checks.ReasonBusy, At: r.clock.Add(-time.Hour), Seq: 3}
		})
		r.onSleep = func(n int) {
			if n == 1 {
				r.rootStarts("check", 4, checks.RunSucceeded, "")
			}
		}
		if err := r.d.RunJob(context.Background(), r.job("check", 3)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a request already waiting", func(t *testing.T) {
		r := newRig(t)
		os.WriteFile(filepath.Join(r.d.Requests, "check"), nil, 0o600)
		if err := r.d.RunJob(context.Background(), r.job("check", 0)); err == nil || err.Error() != TextAlreadyAwait {
			t.Fatalf("%v", err)
		}
	})
}

// G22
func TestRebootJob(t *testing.T) {
	t.Run("a shutdown leaves the row running and records nothing", func(t *testing.T) {
		r := newRig(t)
		ctx, cancel := context.WithCancelCause(context.Background())
		r.onSleep = func(n int) {
			if n == 1 {
				r.rootStarts("reboot", 1, checks.RunRebooting, "")
			}
			if n == 4 {
				cancel(jobs.ErrShutdown)
			}
		}
		err := r.d.RunJob(ctx, r.job("reboot", 0))
		if !errors.Is(err, jobs.ErrShutdown) {
			t.Fatalf("%v", err)
		}
		if len(r.act.calls) != 0 || len(r.alerts) != 0 {
			t.Errorf("a shutdown recorded %v / alerted %v", r.act.calls, r.alerts)
		}
	})
	t.Run("reboot_failed fails the job", func(t *testing.T) {
		r := newRig(t)
		r.onSleep = func(n int) {
			if n == 1 {
				r.rootStarts("reboot", 1, checks.RunRebooting, "")
			}
			if n == 3 {
				r.rootStarts("reboot", 1, checks.RunFailed, checks.ReasonRebootFailed)
			}
		}
		err := r.d.RunJob(context.Background(), r.job("reboot", 0))
		if err == nil || err.Error() != TextRebootFailed {
			t.Fatalf("%v", err)
		}
	})
	t.Run("10 minutes with no shutdown", func(t *testing.T) {
		r := newRig(t)
		r.onSleep = func(n int) {
			if n == 1 {
				r.rootStarts("reboot", 1, checks.RunRebooting, "")
			}
		}
		err := r.d.RunJob(context.Background(), r.job("reboot", 0))
		if err == nil || err.Error() != TextNoRestart10 {
			t.Fatalf("%v", err)
		}
		if r.clock.Sub(time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)) < 10*time.Minute {
			t.Error("gave up early")
		}
	})
}

type fakeSettler struct {
	rows    []jobs.RunningPayload
	settled map[int64][2]string
}

func (f *fakeSettler) RunningHostUpdates(context.Context, string) ([]jobs.RunningPayload, error) {
	return f.rows, nil
}
func (f *fakeSettler) SettleRunning(_ context.Context, id int64, state, text string) (bool, error) {
	if f.settled == nil {
		f.settled = map[int64][2]string{}
	}
	f.settled[id] = [2]string{state, text}
	return true, nil
}

func row(id int64, kind string, seqBefore int64) jobs.RunningPayload {
	b, _ := json.Marshal(Payload{Kind: kind, SeqBefore: seqBefore, BootID: bootA})
	return jobs.RunningPayload{ID: id, Payload: b}
}

// G23
func TestSettleRebootByBootID(t *testing.T) {
	r := newRig(t)
	r.file("/proc/sys/kernel/random/boot_id", bootB+"\n") // the server booted again
	s := &fakeSettler{rows: []jobs.RunningPayload{row(5, "reboot", 0)}}
	if n := r.d.SettleInterrupted(context.Background(), s, "sched"); n != 1 || s.settled[5] != [2]string{"succeeded", TextRestarted} || len(r.alerts) != 0 {
		t.Errorf("changed boot id: %d %v alerts %v", n, s.settled, r.alerts)
	}
	r = newRig(t) // the same boot id: it did not restart
	s = &fakeSettler{rows: []jobs.RunningPayload{row(6, "reboot", 0)}}
	if n := r.d.SettleInterrupted(context.Background(), s, "sched"); n != 1 || s.settled[6] != [2]string{"failed", TextNoRestart} || len(r.alerts) != 1 || r.alerts[0] != 6 {
		t.Errorf("same boot id: %d %v alerts %v", n, s.settled, r.alerts)
	}
}

// G24
func TestSettleCheckAfterRestart(t *testing.T) {
	r := newRig(t)
	run := func(kind, state, reason, boot string) {
		r.setStatus(func(h *checks.HostUpdates) {
			h.Seq = 1
			h.Run = &checks.UpdateRun{Seq: 1, Kind: kind, State: state, Reason: reason, BootID: boot, StartedAt: r.clock}
			if state == checks.RunSucceeded || state == checks.RunFailed {
				h.Run.FinishedAt = r.clock
			}
		})
	}
	settle := func(kind string) ([2]string, int) {
		s := &fakeSettler{rows: []jobs.RunningPayload{row(9, kind, 0)}}
		r.alerts = nil
		r.act.calls = nil
		r.d.SettleInterrupted(context.Background(), s, "sched")
		return s.settled[9], len(r.alerts)
	}
	run("upgrade", checks.RunSucceeded, "", bootA)
	if got, al := settle("upgrade"); got != [2]string{"succeeded", ""} || al != 0 {
		t.Errorf("terminal ok: %v %d", got, al)
	}
	run("upgrade", checks.RunFailed, checks.ReasonAptFailed, bootA)
	if got, al := settle("upgrade"); got != [2]string{"failed", TextAptFailed} || al != 1 {
		t.Errorf("terminal failed: %v %d", got, al)
	}
	run("upgrade", checks.RunRunning, "", bootB)
	r.file("/var/lib/dpkg/updates/0001", "x")
	if got, al := settle("upgrade"); got != [2]string{"failed", TextInterrupted + TextDpkgHint} || al != 1 || !strings.Contains(strings.Join(r.act.calls, "|"), `"state":"interrupted"`) {
		t.Errorf("interrupted: %v %d %v", got, al, r.act.calls)
	}
	os.Remove(filepath.Join(r.root, "/var/lib/dpkg/updates/0001"))
	run("check", checks.RunRunning, "", bootB)
	if got, _ := settle("check"); got != [2]string{"failed", TextInterrupted} {
		t.Errorf("interrupted without dpkg: %v", got)
	}
	run("check", checks.RunRunning, "", bootA) // still running in this boot
	if got, al := settle("check"); got != [2]string{"failed", TextRestartedMid} || al != 0 {
		t.Errorf("still running: %v %d", got, al)
	}
}

// G25
func TestInterruptedRunIsShownAsInterrupted(t *testing.T) {
	r := newRig(t)
	r.setStatus(func(h *checks.HostUpdates) {
		h.Seq = 1
		h.Run = &checks.UpdateRun{Seq: 1, Kind: "upgrade", State: checks.RunRunning, BootID: bootB, StartedAt: r.clock}
	})
	st, err := r.d.status(context.Background())
	if err != nil || st.Run == nil || !st.Run.Interrupted || st.BootID != bootA {
		t.Fatalf("%+v %v", st, err)
	}
	r.setStatus(func(h *checks.HostUpdates) { h.Run.BootID = bootA })
	if st, _ = r.d.status(context.Background()); st.Run.Interrupted {
		t.Error("a run of this boot is not interrupted")
	}
}

// G26
func TestLeftoverRequestsRemovedAtStart(t *testing.T) {
	r := newRig(t)
	for _, k := range checks.UpdateKinds {
		os.WriteFile(filepath.Join(r.d.Requests, k), nil, 0o600)
	}
	r.d.CleanLeftovers()
	for _, k := range checks.UpdateKinds {
		if r.requestExists(k) {
			t.Errorf("%s was left", k)
		}
	}
}

// G28
func TestHostActionsRefusals(t *testing.T) {
	ctx := context.Background()
	check := func(name, want string, mk func(r *rig), kind string) {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			mk(r)
			if got := r.d.Refuse(ctx, kind, 0); got != want {
				t.Errorf("refusal %q, want %q", got, want)
			}
			_, err := r.d.enqueue(ctx, actions.Call{}, kind, listSHA)
			if want == "" && err != nil || want != "" && (err == nil || !errors.Is(err, actions.ErrConflict)) {
				t.Errorf("enqueue: %v", err)
			}
			if want != "" && len(r.q.payloads) != 0 {
				t.Error("a refused request was queued")
			}
		})
	}
	check("fine", "", func(r *rig) {}, "check")
	check("not on", TextNotOn, func(r *rig) { os.Remove(filepath.Join(r.root, checks.UnitPath("check", "path"))) }, "check")
	check("self update", TextSelfUpdate, func(r *rig) { r.d.SelfUpdating = func(context.Context) bool { return true } }, "upgrade")
	check("paused", TextPaused, func(r *rig) { r.d.Paused = func() bool { return true } }, "check")
	check("another update", TextAlreadyActive, func(r *rig) { r.jobs.active = true }, "check")
	check("reboot while a job runs", TextOtherJobs, func(r *rig) { r.jobs.others = []jobs.RunningJob{{ID: 1, Kind: "deploy"}} }, "reboot")
	for _, kind := range []string{"upgrade", "reboot"} {
		check(kind+" during an adoption", TextAdopting, func(r *rig) { r.jobs.adopting = true }, kind)
	}
	check("an adoption does not stop a check", "", func(r *rig) { r.jobs.adopting = true }, "check")
	check("a job running does not stop a check", "", func(r *rig) { r.jobs.others = []jobs.RunningJob{{ID: 1, Kind: "deploy"}} }, "check")
	check("reboot too soon after boot", refusalText(checks.ReasonTooSoon), func(r *rig) { r.file("/proc/uptime", "100.0 1.0\n") }, "reboot")
	check("3 reboots in 24 h", refusalText(checks.ReasonTooMany), func(r *rig) {
		r.setStatus(func(h *checks.HostUpdates) {
			h.Reboots = []time.Time{r.clock.Add(-3 * time.Hour), r.clock.Add(-2 * time.Hour), r.clock.Add(-time.Hour)}
		})
	}, "reboot")
	// The queue's own refusal (a row queued or running) is a conflict too.
	r := newRig(t)
	r.q.insert = false
	if _, err := r.d.enqueue(ctx, actions.Call{}, "check", ""); !errors.Is(err, actions.ErrConflict) {
		t.Errorf("a refused insert: %v", err)
	}
	// Again at the job's start: the job checks the same things.
	for name, mk := range map[string]func(r *rig){
		"paused":      func(r *rig) { r.d.Paused = func() bool { return true } },
		"self update": func(r *rig) { r.d.SelfUpdating = func(context.Context) bool { return true } },
		"not on":      func(r *rig) { os.Remove(filepath.Join(r.root, checks.UnitPath("reboot", "path"))) },
		"others":      func(r *rig) { r.jobs.others = []jobs.RunningJob{{ID: 2, Kind: "deploy"}} },
	} {
		r := newRig(t)
		mk(r)
		err := r.d.RunJob(ctx, r.job("reboot", 0))
		if err == nil || r.requestExists("reboot") {
			t.Errorf("%s: the job started anyway (%v)", name, err)
		}
	}
	// The job itself is not "another update", and a payload that is not ours is refused.
	r = newRig(t)
	r.jobs.active = true
	if got := r.d.Refuse(ctx, "check", 7); got != "" {
		t.Errorf("the job's own row: %q", got)
	}
	if err := r.d.RunJob(ctx, jobs.Job{ID: 1, Payload: []byte(`{"kind":"rm -rf"}`)}); err == nil {
		t.Error("a bad payload ran")
	}
}

// The payload carries ids and words only, and the request is an empty file.
func TestRequestIsAnEmptyFile(t *testing.T) {
	r := newRig(t)
	var size int64 = -1
	r.onSleep = func(n int) {
		if fi, err := os.Lstat(filepath.Join(r.d.Requests, "check")); err == nil {
			size = fi.Size()
			if fi.Mode().Perm() != 0o600 {
				t.Errorf("mode %v", fi.Mode())
			}
		}
		r.rootStarts("check", 1, checks.RunSucceeded, "")
	}
	_ = r.d.RunJob(context.Background(), r.job("check", 0))
	if size != 0 {
		t.Errorf("request size %d", size)
	}
	if _, err := r.d.enqueue(context.Background(), actions.Call{}, "check", ""); err != nil {
		t.Fatal(err)
	}
	var p Payload
	if err := json.Unmarshal(r.q.payloads[0], &p); err != nil || p.Kind != "check" || p.BootID != bootA {
		t.Errorf("payload %s %v", r.q.payloads[0], err)
	}
}

// G29: planted text does not leave through the status, the job error, the alert or the audit row.
func TestAptOutputNeverLeaves(t *testing.T) {
	const secretURL = "https://user:SECRETPASS@repo.example.com/AbCdEfGhIjKlMnOpQrStUv/x"
	r := newRig(t)
	// What root wrote: the log holds a cleaned line; the status has a package named like a planted word.
	r.setStatus(func(h *checks.HostUpdates) {
		h.Seq = 1
		h.Run = &checks.UpdateRun{Seq: 1, Kind: "upgrade", State: checks.RunFailed, Reason: checks.ReasonAptFailed, BootID: bootA, StartedAt: r.clock, FinishedAt: r.clock}
		h.LastCheck = &checks.CheckResult{At: r.clock, Pending: 1, ListSHA256: strings.Repeat("a", 64), Packages: []checks.PendingPackage{{Name: "plantedpkg", To: "1"}}}
	})
	f, err := r.w().OpenLog(true)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(checks.SanitizeAptLine("Err:1 "+secretURL+" \x1b[31mboom") + "\n")
	f.Close()
	st, _ := r.d.status(context.Background())
	b, _ := json.Marshal(st)
	for _, bad := range []string{"SECRETPASS", "AbCdEfGhIjKlMnOpQrStUv", "plantedpkg", "\x1b", "boom"} {
		if strings.Contains(string(b), bad) {
			t.Errorf("the status holds %q: %s", bad, b)
		}
	}
	r.onSleep = func(n int) { r.rootStarts("upgrade", 2, checks.RunFailed, checks.ReasonAptFailed) }
	err = r.d.RunJob(context.Background(), r.job("upgrade", 1))
	all := err.Error() + strings.Join(r.act.calls, "|")
	for _, bad := range []string{"SECRETPASS", "plantedpkg", "boom"} {
		if strings.Contains(all, bad) {
			t.Errorf("the job error or the audit input holds %q", bad)
		}
	}
	// The log action does show it, cleaned.
	l, err := checks.ReadHostUpdatesLogAs(r.d.FS, checks.HostUpdatesDir, r.d.UID, r.d.GID)
	if err != nil || strings.Contains(l.Text, "SECRETPASS") || strings.Contains(l.Text, "\x1b") || !strings.Contains(l.Text, "***@repo.example.com") {
		t.Errorf("the log: %q %v", l.Text, err)
	}
}

// G30 (part): the hook is consulted by the action's refusal, the job and the root runner (the
// runner's test is in cmd/serverdock).
func TestHostChangeArmedIsConsulted(t *testing.T) {
	src, err := os.ReadFile("job.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "checks.HostChangeArmed(d.FS)") {
		t.Error("Refuse does not ask HostChangeArmed")
	}
	// Refuse is what both the action (enqueue) and the job (RunJob) call.
	a, _ := os.ReadFile("actions.go")
	if !strings.Contains(string(a), "d.Refuse(ctx, kind, 0)") || !strings.Contains(string(src), "d.Refuse(ctx, p.Kind, j.ID)") {
		t.Error("the action or the job does not call Refuse")
	}
	rs, _ := os.ReadFile("../../cmd/serverdock/hostupdate.go")
	if !strings.Contains(string(rs), "checks.HostChangeArmed(e.FS)") {
		t.Error("the root runner does not ask HostChangeArmed")
	}
}

func (f *fakeJobs) HostJobActive(context.Context) (bool, error) { return false, nil }
