package hostjob

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

type fakeJobs struct {
	job, update, adopting bool
	others                []jobs.RunningJob
	latest                jobs.HostJobRow
}

func (f *fakeJobs) HostJobActive(context.Context) (bool, error)    { return f.job, nil }
func (f *fakeJobs) HostUpdateActive(context.Context) (bool, error) { return f.update, nil }
func (f *fakeJobs) AdoptionUnderWay(context.Context) (bool, error) { return f.adopting, nil }
func (f *fakeJobs) OtherRunning(context.Context, string, int64) ([]jobs.RunningJob, error) {
	return f.others, nil
}
func (f *fakeJobs) LatestHostJob(context.Context) (jobs.HostJobRow, bool, error) {
	return f.latest, f.latest.ID != 0, nil
}

type fakeQueue struct {
	payloads []json.RawMessage
	err      error
}

func (q *fakeQueue) EnqueueHostJob(_ context.Context, p json.RawMessage) (int64, error) {
	if q.err != nil {
		return 0, q.err
	}
	q.payloads = append(q.payloads, p)
	return int64(len(q.payloads)), nil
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

type fakeSettler struct {
	rows     []jobs.RunningPayload
	settled  map[int64]string
	requeued map[int64]Payload
}

func (s *fakeSettler) RunningHostJobs(context.Context, string) ([]jobs.RunningPayload, error) {
	return s.rows, nil
}
func (s *fakeSettler) RequeueHostJob(_ context.Context, id int64, raw json.RawMessage) (bool, error) {
	var p Payload
	_ = json.Unmarshal(raw, &p)
	s.requeued[id] = p
	return true, nil
}
func (s *fakeSettler) SettleRunning(_ context.Context, id int64, state, text string) (bool, error) {
	s.settled[id] = state + ": " + text
	return true, nil
}

type rig struct {
	t     *testing.T
	root  string
	d     *Deps
	w     Writer
	jobs  *fakeJobs
	q     *fakeQueue
	act   *recAct
	alive bool
	clock time.Time
	// onSleep runs at each poll.
	onSleep func(n int)
	sleeps  int
}

func (r *rig) file(rel, content string) {
	r.t.Helper()
	p := filepath.Join(r.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// turnOn lays down the files of a server whose buttons are on.
func (r *rig) turnOn() {
	for _, s := range checks.HostJobsSockets {
		r.file(checks.HostJobsUnitPath(s), checks.UnitHeader+"\n")
		r.file(checks.HostJobsWantsPath(s), checks.UnitHeader+"\n")
	}
}

func (r *rig) boot(id string) { r.file("/proc/sys/kernel/random/boot_id", id+"\n") }

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, root: t.TempDir(), jobs: &fakeJobs{}, q: &fakeQueue{}, act: &recAct{}, clock: time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)}
	r.file("/etc/os-release", "ID=ubuntu\n")
	r.boot(bootA)
	r.turnOn()
	r.w = Writer{Dir: filepath.Join(r.root, checks.HostJobsDir), UID: os.Geteuid(), GID: os.Getegid()}
	r.d = &Deps{FS: checks.OSFS{Root: r.root}, UID: uint32(os.Geteuid()), GID: uint32(os.Getegid()), Queue: r.q, Jobs: r.jobs,
		Paused: func() bool { return false }, SelfUpdating: func(context.Context) bool { return false },
		BootID: func() string { return "sched" }, Alive: func() bool { return r.alive }, Act: r.act,
		Socket: "/nonexistent/sock",
		Now:    func() time.Time { return r.clock },
		Sleep: func(ctx context.Context, d time.Duration) error {
			r.clock = r.clock.Add(d)
			r.sleeps++
			if r.onSleep != nil {
				r.onSleep(r.sleeps)
			}
			return context.Cause(ctx)
		}}
	return r
}

// helper is a stand-in for root's side on a real socket: it reads the request and does f.
func (r *rig) helper(f func(req Request, conn net.Conn)) *int {
	r.t.Helper()
	dir, err := os.MkdirTemp("", "hj")
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { l.Close() })
	n := new(int)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			b, _ := io.ReadAll(c)
			req, _ := DecodeRequest(b)
			*n++
			f(req, c)
			c.Close()
		}
	}()
	r.d.Socket = l.Addr().String()
	return n
}

func job(follow bool) jobs.Job {
	b, _ := json.Marshal(Payload{Job: JobUnitRestart, Values: map[string]string{"unit": UnitServerDock}, RequestID: testID, RequestedBy: "1", Follow: follow})
	return jobs.Job{ID: 7, Kind: jobs.KindHostJob, Payload: b}
}

func (r *rig) record(state, boot string) {
	r.t.Helper()
	e := Entry{ID: testID, Job: JobUnitRestart, BootID: boot, StartedAt: r.clock}
	if err := r.w.Begin(e); err != nil {
		r.t.Fatal(err)
	}
	if state != StateRunning {
		if err := r.w.End(testID, state, "", r.clock); err != nil {
			r.t.Fatal(err)
		}
	}
}

func TestRunJobAnswered(t *testing.T) {
	for res, want := range map[string]string{
		`{"result":{"state":"succeeded"}}`:                        "",
		`{"result":{"state":"failed","reason":"command_failed"}}`: reasonText(ReasonCommand),
		`{"result":{"state":"refused","reason":"busy"}}`:          reasonText(ReasonBusy),
		`{"result":{"state":"refused","reason":"record"}}`:        reasonText(ReasonNoRecord),
	} {
		r := newRig(t)
		var got Request
		r.helper(func(req Request, c net.Conn) { got = req; _, _ = c.Write([]byte(res + "\n")) })
		err := r.d.RunJob(context.Background(), job(false))
		if want == "" && err != nil || want != "" && (err == nil || err.Error() != want) {
			t.Errorf("%s: %v", res, err)
		}
		if got.ID != testID || got.Job != JobUnitRestart {
			t.Errorf("sent %+v", got)
		}
		if len(r.act.calls) != 1 || !strings.HasPrefix(r.act.calls[0], ActionRecorded) {
			t.Errorf("recorded %v", r.act.calls)
		}
	}
}

// The helper is killed at each step: the connection ends without a result and the record
// decides. Only an end state says done or failed.
func TestRunJobNoResult(t *testing.T) {
	cases := map[string]struct {
		record func(r *rig)
		want   string
	}{
		"killed before the record": {func(*rig) {}, TextUnknown},
		"killed while running":     {func(r *rig) { r.record(StateRunning, bootA) }, TextUnknown},
		"the server restarted":     {func(r *rig) { r.record(StateRunning, bootB) }, TextInterrupted},
		"recorded done":            {func(r *rig) { r.record(StateSucceeded, bootA) }, ""},
		"recorded failed":          {func(r *rig) { r.record(StateFailed, bootA) }, reasonText("")},
		"a cut record": {func(r *rig) {
			r.record(StateSucceeded, bootA)
			p := filepath.Join(r.w.Dir, RecordFile)
			b, _ := os.ReadFile(p)
			_ = os.WriteFile(p, b[:len(b)-20], 0o640)
		}, TextUnknown},
		"a foreign record": {func(r *rig) { r.record(StateSucceeded, bootA); r.d.UID++ }, TextUnknown},
	}
	for name, c := range cases {
		r := newRig(t)
		r.helper(func(Request, net.Conn) { c.record(r) })
		err := r.d.RunJob(context.Background(), job(false))
		if c.want == "" && err != nil || c.want != "" && (err == nil || err.Error() != c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Running and the lock held: the job keeps following until the record says more.
func TestFollowWhileTheHelperLives(t *testing.T) {
	r := newRig(t)
	r.record(StateRunning, bootA)
	r.alive = true
	r.onSleep = func(n int) {
		if n == 3 {
			_ = r.w.End(testID, StateSucceeded, "", r.clock)
			r.alive = false
		}
	}
	n := r.helper(func(Request, net.Conn) {})
	if err := r.d.RunJob(context.Background(), job(true)); err != nil {
		t.Fatal(err)
	}
	if *n != 0 {
		t.Error("a follow-only job asked the helper again")
	}
	if r.sleeps != 3 {
		t.Errorf("%d polls", r.sleeps)
	}
	// It never follows for ever.
	r = newRig(t)
	r.record(StateRunning, bootA)
	r.alive = true
	if err := r.d.RunJob(context.Background(), job(true)); err == nil || err.Error() != TextUnknown {
		t.Errorf("%v", err)
	}
}

// ServerDock stops during the job: the row is left running and nothing is recorded.
func TestRunJobShutdown(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancelCause(context.Background())
	r.helper(func(Request, net.Conn) {
		cancel(jobs.ErrShutdown)
		time.Sleep(200 * time.Millisecond)
	})
	if err := r.d.RunJob(ctx, job(false)); err == nil {
		t.Fatal("a stopped job said done")
	}
	if len(r.act.calls) != 0 {
		t.Errorf("recorded %v", r.act.calls)
	}
}

func TestRunJobNotReached(t *testing.T) {
	r := newRig(t)
	if err := r.d.RunJob(context.Background(), job(false)); err == nil || err.Error() != TextNotReached {
		t.Errorf("%v", err)
	}
}

func TestSettleInterrupted(t *testing.T) {
	payload := job(false).Payload
	for name, c := range map[string]struct {
		record  func(r *rig)
		alive   bool
		settled string
	}{
		"still working": {func(r *rig) { r.record(StateRunning, bootA) }, true, ""},
		"done":          {func(r *rig) { r.record(StateSucceeded, bootA) }, false, "succeeded: "},
		"failed":        {func(r *rig) { r.record(StateFailed, bootA) }, false, "failed: " + reasonText("")},
		"rebooted":      {func(r *rig) { r.record(StateRunning, bootB) }, true, "failed: " + TextInterrupted},
		"helper killed": {func(r *rig) { r.record(StateRunning, bootA) }, false, "failed: " + TextUnknown},
		"no record":     {func(*rig) {}, true, "failed: " + TextUnknown},
	} {
		r := newRig(t)
		c.record(r)
		r.alive = c.alive
		s := &fakeSettler{rows: []jobs.RunningPayload{{ID: 7, Payload: payload}}, settled: map[int64]string{}, requeued: map[int64]Payload{}}
		if n := r.d.SettleInterrupted(context.Background(), s, "sched"); n != 1 {
			t.Errorf("%s: %d", name, n)
		}
		if got := s.settled[7]; got != c.settled {
			t.Errorf("%s: %q", name, got)
		}
		if c.settled == "" {
			if p := s.requeued[7]; !p.Follow || p.RequestID != testID {
				t.Errorf("%s: requeued %+v", name, p)
			}
		} else if len(s.requeued) != 0 {
			t.Errorf("%s: requeued too", name)
		}
	}
}

func refusal(t *testing.T, r *rig) string { return r.d.Refuse(context.Background(), JobUnitRestart, 0) }

// D3: restarting ServerDock is refused as restarting the server is.
func TestRefuse(t *testing.T) {
	if got := refusal(t, newRig(t)); got != "" {
		t.Fatalf("refused: %s", got)
	}
	for name, c := range map[string]struct {
		set  func(r *rig)
		want string
	}{
		"not set up":   {func(r *rig) { _ = os.RemoveAll(filepath.Join(r.root, "/etc/systemd")) }, TextNotOn},
		"not enabled":  {func(r *rig) { _ = os.Remove(filepath.Join(r.root, checks.HostJobsWantsPath(checks.HostJobSocketName))) }, TextNotOn},
		"console off":  {func(r *rig) { r.file(checks.HostJobsOffMarker, "x") }, TextConsoleOff},
		"self-update":  {func(r *rig) { r.d.SelfUpdating = func(context.Context) bool { return true } }, TextSelfUpdate},
		"paused":       {func(r *rig) { r.d.Paused = func() bool { return true } }, TextPaused},
		"another job":  {func(r *rig) { r.jobs.job = true }, TextActive},
		"an update":    {func(r *rig) { r.jobs.update = true }, TextUpdate},
		"an adoption":  {func(r *rig) { r.jobs.adopting = true }, TextAdopting},
		"other jobs":   {func(r *rig) { r.jobs.others = []jobs.RunningJob{{ID: 3}} }, TextOtherJobs},
		"other distro": {func(r *rig) { r.file("/etc/os-release", "ID=fedora\n") }, TextNotOn},
	} {
		r := newRig(t)
		c.set(r)
		if got := refusal(t, r); got != c.want {
			t.Errorf("%s: %q", name, got)
		}
		// The job refuses at its own start as well, and asks nothing of the helper.
		if name == "another job" || name == "an update" {
			continue
		}
		n := r.helper(func(Request, net.Conn) {})
		if err := r.d.RunJob(context.Background(), job(false)); err == nil || err.Error() != c.want || *n != 0 {
			t.Errorf("%s at the job: %v (%d requests)", name, err, *n)
		}
	}
}

func registry(t *testing.T, d *Deps) *actions.Registry {
	t.Helper()
	quiet := slog.New(slog.DiscardHandler)
	log, err := audit.New(storetest.Open(t), quiet)
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(log, quiet)
	Register(reg, d)
	return reg
}

// Every button is for a signed-in administrator, with a recent code for what changes.
func TestActionsPolicy(t *testing.T) {
	r := newRig(t)
	reg := registry(t, r.d)
	end := time.Now().Add(time.Hour)
	fresh := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, end).WithCode(time.Now().Add(time.Minute))
	for _, name := range []string{ActionRestart, ActionEnable, ActionStatus, ActionRecorded} {
		in := json.RawMessage(`{}`)
		if name == ActionRestart {
			in = json.RawMessage(`{"unit":"serverdock.service"}`)
		}
		if name == ActionRecorded {
			in = json.RawMessage(`{"job":"unit.restart","unit":"serverdock.service","state":"succeeded","request_id":"` + testID + `"}`)
		}
		for who, a := range map[string]actions.Actor{
			"an admin token":   actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin),
			"an AI client":     actions.MCPActor("t", actions.RoleAdmin),
			"a webhook":        actions.WebhookActor("h", UnitServerDock),
			"a member":         actions.UserActor("m", actions.RoleMember, actions.ScopeWrite, end).WithCode(end),
			"a member's token": actions.TokenActor("t", actions.RoleMember, actions.ScopeWrite),
		} {
			if _, err := reg.Invoke(context.Background(), a, name, in, actions.Options{}); !errors.Is(err, actions.ErrDenied) {
				t.Errorf("%s ran %s: %v", who, name, err)
			}
		}
	}
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, end)
	restart := json.RawMessage(`{"unit":"serverdock.service"}`)
	for _, name := range []string{ActionRestart, ActionEnable} {
		in := restart
		if name == ActionEnable {
			in = json.RawMessage(`{}`)
		}
		var de *actions.DeniedError
		if _, err := reg.Invoke(context.Background(), stale, name, in, actions.Options{}); !errors.As(err, &de) || de.Code != "mfa_required" {
			t.Errorf("%s without a recent code: %v", name, err)
		}
	}
	if _, err := reg.Invoke(context.Background(), fresh, ActionRestart, restart, actions.Options{}); err != nil || len(r.q.payloads) != 1 {
		t.Fatalf("%v %d", err, len(r.q.payloads))
	}
	p, err := decodePayload(r.q.payloads[0])
	if err != nil || p.Follow || p.Job != JobUnitRestart || p.RequestedBy != "1" {
		t.Errorf("%+v %v", p, err)
	}
	for _, unit := range []string{"docker.service", "-H", "serverdock", ""} {
		raw, _ := json.Marshal(RestartIn{Unit: unit})
		if _, err := reg.Invoke(context.Background(), fresh, ActionRestart, raw, actions.Options{}); err == nil {
			t.Errorf("%q was accepted", unit)
		}
	}
	// Another of the three, seen only in the transaction.
	r.q.err = &jobs.HostBusyError{Kind: jobs.KindUpdate}
	if _, err := reg.Invoke(context.Background(), fresh, ActionRestart, restart, actions.Options{}); err == nil || !strings.Contains(err.Error(), TextSelfUpdate) {
		t.Errorf("%v", err)
	}
}

func TestEnableAction(t *testing.T) {
	end := time.Now().Add(time.Hour)
	admin := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, end).WithCode(end)
	for name, c := range map[string]struct {
		set       func(r *rig)
		can       bool
		command   bool
		state     string
		wantCalls int
	}{
		"not set up, updates on": {func(r *rig) {}, true, false, checks.HostJobsNotSetUp, 1},
		"updates not set up":     {func(r *rig) { _ = os.RemoveAll(filepath.Join(r.root, checks.UnitPath("check", "path"))) }, false, true, checks.HostJobsNotSetUp, 0},
		"console off":            {func(r *rig) { r.file(checks.HostJobsOffMarker, "x") }, false, true, checks.HostJobsOff, 0},
		"already on":             {func(r *rig) { r.turnOn() }, false, false, checks.HostJobsOn, 0},
		"unavailable":            {func(r *rig) { r.file("/etc/os-release", "ID=fedora\n") }, false, false, checks.HostJobsUnavailable, 0},
	} {
		r := newRig(t)
		_ = os.RemoveAll(filepath.Join(r.root, "/etc/systemd"))
		for _, k := range checks.UpdateKinds {
			r.file(checks.UnitPath(k, "path"), checks.UnitHeader+"\n")
			r.file(checks.UnitWantsPath(k), checks.UnitHeader+"\n")
		}
		c.set(r)
		calls := 0
		r.d.EnableUpdates = func(context.Context, string) (int64, error) { calls++; return 3, nil }
		reg := registry(t, r.d)
		res, err := reg.Invoke(context.Background(), admin, ActionStatus, json.RawMessage(`{}`), actions.Options{})
		if err != nil {
			t.Fatal(err)
		}
		st := res.Out.(StatusOut)
		if st.State != c.state || st.CanEnable != c.can || (st.Command != "") != c.command {
			t.Errorf("%s: %+v", name, st)
		}
		_, err = reg.Invoke(context.Background(), admin, ActionEnable, json.RawMessage(`{}`), actions.Options{})
		if calls != c.wantCalls || (err == nil) != (c.wantCalls == 1) {
			t.Errorf("%s: %d calls, %v", name, calls, err)
		}
	}
}

func TestStatusShowsTheRecord(t *testing.T) {
	r := newRig(t)
	r.record(StateRunning, bootA)
	r.jobs.latest = jobs.HostJobRow{ID: 7, State: "failed", Error: TextUnknown, Payload: job(false).Payload}
	st := r.d.status(context.Background())
	if st.Job == nil || st.Job.Outcome != StateUnknown || st.Job.StartedAt == "" || st.Job.Unit != UnitServerDock {
		t.Fatalf("%+v", st.Job)
	}
	r.alive = true
	if st = r.d.status(context.Background()); st.Job.Outcome != StateRunning {
		t.Errorf("%+v", st.Job)
	}
}

func TestEnableOutcome(t *testing.T) {
	r := newRig(t)
	if _, _, found := r.d.EnableOutcome(r.clock); found {
		t.Error("found one without a file")
	}
	if err := r.w.WriteSetup(Setup{At: r.clock.Add(-time.Hour), State: SetupOn}); err != nil {
		t.Fatal(err)
	}
	if _, _, found := r.d.EnableOutcome(r.clock); found {
		t.Error("an earlier outcome counted")
	}
	_ = r.w.WriteSetup(Setup{At: r.clock.Add(time.Second), State: SetupFailed, Reason: SetupForeign})
	if on, text, found := r.d.EnableOutcome(r.clock); !found || on || text != textForeign {
		t.Errorf("%v %q %v", on, text, found)
	}
}
