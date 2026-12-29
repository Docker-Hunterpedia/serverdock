package uptime

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/probe"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

type fakeAlerts struct {
	mu       sync.Mutex
	raised   []alerts.Alert
	resolved []string
}

func (f *fakeAlerts) Raise(a alerts.Alert) {
	f.mu.Lock()
	f.raised = append(f.raised, a)
	f.mu.Unlock()
}
func (f *fakeAlerts) Resolve(k string) {
	f.mu.Lock()
	f.resolved = append(f.resolved, k)
	f.mu.Unlock()
}
func (f *fakeAlerts) kinds() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, a := range f.raised {
		out = append(out, a.Kind)
	}
	return out
}

// env is a checker over a real database with a clock and answers the test chooses.
type env struct {
	t      *testing.T
	st     *store.Store
	box    *secretbox.Box
	al     *fakeAlerts
	k      *Checker
	mu     sync.Mutex
	now    time.Time
	answer func(server string, r probe.Request) probe.Result
	hang   map[string]chan struct{}
	asked  map[int64]int
	calls  int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _, err := secretbox.LoadOrCreate(ctx, dir, secretbox.SQLMeta{R: st.R, W: st.W}, func() (bool, error) { return false, nil })
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, st: st, box: box, al: &fakeAlerts{}, now: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC),
		answer: func(string, probe.Request) probe.Result { return probe.Result{OK: true, MS: 20} }, hang: map[string]chan struct{}{}, asked: map[int64]int{}}
	e.start()
	return e
}

// start is a fresh checker over the same database: a restart.
func (e *env) start() {
	e.k = New(Config{DB: e.st, Box: e.box, Alerts: e.al, Now: e.clock, Probe: e.probe})
	if err := e.k.Load(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) stop() { e.k.Close(context.Background()) }

func (e *env) clock() time.Time { e.mu.Lock(); defer e.mu.Unlock(); return e.now }

func (e *env) probe(ctx context.Context, server string, reqs []probe.Request) ([]probe.Result, string) {
	e.mu.Lock()
	wait := e.hang[server]
	e.calls++
	for _, r := range reqs {
		e.asked[r.ID]++
	}
	answer := e.answer
	e.mu.Unlock()
	if wait != nil {
		select {
		case <-wait:
		case <-ctx.Done():
		}
		return nil, ReasonNoAnswer
	}
	out := make([]probe.Result, len(reqs))
	for i, r := range reqs {
		out[i] = answer(server, r)
		out[i].ID = r.ID
	}
	return out, ""
}

func (e *env) add(name, server string, interval int) int64 {
	e.t.Helper()
	id, err := e.k.save(context.Background(), 0, Settings{Name: name, Kind: probe.KindHTTP, Address: "https://" + name + ".example/health?token=t0ken", StatusMin: 200, StatusMax: 399,
		IntervalS: interval, FailAfter: 3, Server: server}, "")
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

// run advances the clock tick by tick for d, waiting for every call that can end.
func (e *env) run(d time.Duration) {
	for end := e.clock().Add(d); e.clock().Before(end); {
		e.mu.Lock()
		e.now = e.now.Add(Tick)
		hanging := len(e.hang) > 0
		e.mu.Unlock()
		e.k.Tick(e.clock())
		if !hanging {
			e.k.Wait()
		} else {
			time.Sleep(2 * time.Millisecond)
		}
	}
}

func (e *env) get(name string) check {
	e.t.Helper()
	c, ok := e.k.find(name)
	if !ok {
		e.t.Fatal("no check ", name)
	}
	return c
}

func (e *env) outages(name string) []OutageOut {
	o, err := e.k.outageList(context.Background(), e.get(name).ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return o
}

var fail = func(string, probe.Request) probe.Result { return probe.Result{Reason: probe.ReasonTimeout} }
var fine = func(string, probe.Request) probe.Result { return probe.Result{OK: true, MS: 20} }

func (e *env) answers(f func(string, probe.Request) probe.Result) {
	e.mu.Lock()
	e.answer = f
	e.mu.Unlock()
}

func TestDownAfterThreeUpAfterTwo(t *testing.T) {
	e := newEnv(t)
	defer e.stop()
	e.add("shop", "", 60)
	e.run(time.Minute)
	if c := e.get("shop"); c.State != StateUp {
		t.Fatalf("after the first answer: %+v", c.Live)
	}
	e.answers(fail)
	e.run(2 * time.Minute)
	if c := e.get("shop"); c.State != StateUp || len(e.al.kinds()) != 0 {
		t.Fatalf("after two failures: %s %v", c.State, e.al.kinds())
	}
	e.run(time.Minute)
	c := e.get("shop")
	if c.State != StateDown || !slices.Equal(e.al.kinds(), []string{alerts.KindUptimeDown}) {
		t.Fatalf("after three: %+v %v", c.Live, e.al.kinds())
	}
	if d := e.al.raised[0].Detail; strings.Contains(d, "t0ken") || strings.Contains(d, "health") || !strings.Contains(d, "https://shop.example,") {
		t.Errorf("the alert says %q", d)
	}
	e.answers(fine)
	e.run(time.Minute)
	if c := e.get("shop"); c.State != StateDown {
		t.Fatalf("one good answer: %s", c.State)
	}
	e.run(time.Minute)
	if c := e.get("shop"); c.State != StateUp {
		t.Fatalf("two good answers: %s", c.State)
	}
	if k := e.al.kinds(); !slices.Equal(k, []string{alerts.KindUptimeDown, alerts.KindUptimeBack}) || !e.al.raised[1].Quiet {
		t.Errorf("alerts %v", k)
	}
	o := e.outages("shop")
	if len(o) != 1 || o[0].Ended == "" || o[0].Seconds != 240 {
		t.Errorf("outage %+v", o)
	}
	h, _ := e.k.history(context.Background(), e.get("shop").ID)
	d := h[e.get("shop").ID][keepDays-1]
	if d.Good != 3 || d.Failed != 3 || d.Unknown != 0 || d.DownS != 120 {
		t.Errorf("day %+v", d)
	}
}

// An address that is not asked is unknown, never down.
func TestRefusedIsUnknown(t *testing.T) {
	e := newEnv(t)
	defer e.stop()
	e.add("inside", "", 30)
	e.answers(func(string, probe.Request) probe.Result { return probe.Result{Reason: probe.ReasonAddressRefused} })
	e.run(5 * time.Minute)
	c := e.get("inside")
	if c.State != StateUnknown || c.Reason != probe.ReasonAddressRefused || len(e.al.kinds()) != 0 {
		t.Errorf("%+v %v", c.Live, e.al.kinds())
	}
	h, _ := e.k.history(context.Background(), c.ID)
	if _, share := bars(h[c.ID]); share != nil {
		t.Error("a share without answers")
	}
}

// Every check is asked, or is unknown: none keeps "up" without being asked (plan 0063 D1).
func checkNoneStarves(t *testing.T, e *env, ids []int64, within time.Duration) {
	t.Helper()
	e.mu.Lock()
	before := map[int64]int{}
	for k, v := range e.asked {
		before[k] = v
	}
	e.mu.Unlock()
	e.run(within)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.k.mu.Lock()
	defer e.k.mu.Unlock()
	for _, id := range ids {
		c := e.k.checks[id]
		if e.asked[id] == before[id] && c.State == StateUp {
			t.Errorf("check %d was not asked in %s and still says up", id, within)
		}
	}
}

func many(e *env, prefix, server string, n, interval int) []int64 {
	var ids []int64
	for i := range n {
		ids = append(ids, e.add(prefix+string(rune('a'+i/26))+string(rune('a'+i%26)), server, interval))
	}
	return ids
}

func TestAllChecksTimeOut(t *testing.T) {
	e := newEnv(t)
	defer e.stop()
	ids := many(e, "c", "", 50, 60)
	e.answers(fail)
	for range 6 {
		checkNoneStarves(t, e, ids, 10*time.Minute)
	}
	for _, id := range ids {
		if e.asked[id] < 50 {
			t.Errorf("check %d was asked %d times in an hour", id, e.asked[id])
		}
	}
}

func TestOneSlotTimesOut(t *testing.T) {
	e := newEnv(t)
	defer e.stop()
	ids := many(e, "c", "", 50, 60)
	e.answers(func(_ string, r probe.Request) probe.Result {
		if r.ID%4 == 0 {
			return fail("", r)
		}
		return fine("", r)
	})
	checkNoneStarves(t, e, ids, 10*time.Minute)
	for _, id := range ids {
		if e.asked[id] < 8 {
			t.Errorf("check %d asked %d times", id, e.asked[id])
		}
	}
}

func TestOneServerHangs(t *testing.T) {
	e := newEnv(t)
	other := many(e, "w", "web1", 4, 60)
	mine := many(e, "l", "", 4, 60)
	e.run(2 * time.Minute)
	e.mu.Lock()
	release := make(chan struct{})
	e.hang["web1"] = release
	e.mu.Unlock()
	e.run(5 * time.Minute)
	for _, id := range mine {
		if e.asked[id] < 6 {
			t.Errorf("the panel's check %d stopped with web1: %d", id, e.asked[id])
		}
	}
	e.k.mu.Lock()
	for _, id := range other {
		if c := e.k.checks[id]; c.State == StateUp {
			t.Errorf("check %d of the hanging server still says up", id)
		}
	}
	e.k.mu.Unlock()
	close(release)
	e.mu.Lock()
	delete(e.hang, "web1")
	e.mu.Unlock()
	e.stop()
}

func TestLoadIsCapped(t *testing.T) {
	e := newEnv(t)
	defer e.stop()
	many(e, "c", "", 50, 30)
	_, err := e.k.save(context.Background(), 0, Settings{Name: "one more", Kind: probe.KindTCP, Address: "a.example:1", StatusMin: 200, StatusMax: 399, IntervalS: 30, FailAfter: 3}, "")
	if !errors.Is(err, errTooBusy) {
		t.Errorf("the 51st check of 30 s: %v", err)
	}
	e.add("elsewhere", "web1", 30)
}

// A server without network is one alert, also with mixed intervals (plan 0063 D4).
func TestAllOfAServerFail(t *testing.T) {
	e := newEnv(t)
	defer e.stop()
	e.add("a", "", 30)
	e.add("b", "", 60)
	e.add("c", "", 300)
	e.add("d", "", 1800)
	e.run(31 * time.Minute)
	e.answers(fail)
	e.run(40 * time.Minute)
	if k := e.al.kinds(); !slices.Equal(k, []string{alerts.KindUptimeChecker}) {
		t.Fatalf("alerts %v", k)
	}
	// The network is back but for one address: that one then sends its own alert.
	e.answers(func(_ string, r probe.Request) probe.Result {
		if strings.Contains(r.Address, "//a.") {
			return fail("", r)
		}
		return fine("", r)
	})
	e.run(31 * time.Minute)
	k := e.al.kinds()
	if !slices.Equal(k, []string{alerts.KindUptimeChecker, alerts.KindUptimeDown}) || !slices.Contains(e.al.resolved, checkerKey("")) {
		t.Errorf("after the network: %v, resolved %v", k, e.al.resolved)
	}
}

func TestOneOfManyIsItsOwnAlert(t *testing.T) {
	e := newEnv(t)
	defer e.stop()
	for _, n := range []string{"a", "b", "c", "d"} {
		e.add(n, "", 60)
	}
	e.run(2 * time.Minute)
	e.answers(func(_ string, r probe.Request) probe.Result {
		if strings.Contains(r.Address, "//b.") {
			return fail("", r)
		}
		return fine("", r)
	})
	e.run(10 * time.Minute)
	if k := e.al.kinds(); !slices.Equal(k, []string{alerts.KindUptimeDown}) {
		t.Errorf("alerts %v", k)
	}
}

func TestHeldAlert(t *testing.T) {
	e := newEnv(t)
	defer e.stop()
	e.add("a", "", 60)
	e.run(time.Minute)
	var held = true
	e.k.SetHeld(func(int64, time.Time) bool { return held })
	e.answers(fail)
	e.run(5 * time.Minute)
	if len(e.al.kinds()) != 0 || e.get("a").State != StateDown {
		t.Fatalf("during maintenance: %v", e.al.kinds())
	}
	h, _ := e.k.history(context.Background(), e.get("a").ID)
	if !h[e.get("a").ID][keepDays-1].Planned {
		t.Error("the day is not marked planned")
	}
	held = false
	e.run(time.Minute)
	if k := e.al.kinds(); !slices.Equal(k, []string{alerts.KindUptimeDown}) {
		t.Errorf("after it: %v", k)
	}
}

func TestCertificateAlerts(t *testing.T) {
	e := newEnv(t)
	defer e.stop()
	e.add("a", "", 60)
	days := 30
	e.answers(func(string, probe.Request) probe.Result { d := days; return probe.Result{OK: true, CertDays: &d} })
	e.run(time.Minute)
	for _, d := range []int{14, 13, 3, 2} {
		days = d
		e.run(time.Minute)
	}
	if k := e.al.kinds(); !slices.Equal(k, []string{alerts.KindUptimeCertificate, alerts.KindUptimeCertificate}) {
		t.Errorf("alerts %v", k)
	}
	days = 80
	e.run(time.Minute)
	if len(e.al.resolved) != 2 {
		t.Errorf("resolved %v", e.al.resolved)
	}
}

// A restart in an outage keeps it, sends nothing again, and the stopped time is unknown.
func TestRestartInAnOutage(t *testing.T) {
	e := newEnv(t)
	e.add("a", "", 60)
	e.run(time.Minute)
	e.answers(fail)
	e.run(4 * time.Minute)
	e.stop()
	e.mu.Lock()
	e.now = e.now.Add(26 * time.Hour) // over two midnights
	e.mu.Unlock()
	e.start()
	defer e.stop()
	c := e.get("a")
	if c.State != StateUnknown || c.Reason != ReasonStopped || c.OutageStart == 0 || !c.Alerted {
		t.Fatalf("after the restart: %+v", c.Live)
	}
	h, _ := e.k.history(context.Background(), c.ID)
	days := h[c.ID]
	un, down := 0, 0
	for _, d := range days {
		un, down = un+d.Unknown, down+d.DownS
	}
	if un < 26*60-5 || un > 26*60+5 || down > 600 {
		t.Errorf("unknown %d, down %d s", un, down)
	}
	e.run(2 * time.Minute)
	if c := e.get("a"); c.State != StateDown || len(e.al.kinds()) != 1 {
		t.Errorf("still failing: %s %v", c.State, e.al.kinds())
	}
	if o := e.outages("a"); len(o) != 1 || o[0].Ended != "" {
		t.Errorf("outages %+v", o)
	}
}

// A short stop (an upgrade) keeps the state.
func TestShortRestartKeepsState(t *testing.T) {
	e := newEnv(t)
	e.add("a", "", 60)
	e.run(2 * time.Minute)
	e.stop()
	e.mu.Lock()
	e.now = e.now.Add(time.Minute)
	e.mu.Unlock()
	e.start()
	defer e.stop()
	if c := e.get("a"); c.State != StateUp {
		t.Errorf("%+v", c.Live)
	}
}

// A clock that stands still or goes back does not stop or flood the checks.
func TestClock(t *testing.T) {
	e := newEnv(t)
	defer e.stop()
	id := e.add("a", "", 60)
	for range 50 {
		e.k.Tick(e.clock())
		e.k.Wait()
	}
	if e.asked[id] > 1 {
		t.Errorf("a stopped clock: asked %d times", e.asked[id])
	}
	e.mu.Lock()
	e.now = e.now.Add(-24 * time.Hour)
	e.mu.Unlock()
	before := e.asked[id]
	e.run(3 * time.Minute)
	if e.asked[id] <= before {
		t.Error("the clock went back and the check stopped")
	}
}

func TestAddressIsSealedAndShownByWho(t *testing.T) {
	e := newEnv(t)
	defer e.stop()
	e.add("a", "", 60)
	var raw []byte
	if err := e.st.R.QueryRow(`SELECT address FROM uptime_checks`).Scan(&raw); err != nil || strings.Contains(string(raw), "t0ken") || len(raw) == 0 {
		t.Errorf("stored %q %v", raw, err)
	}
	const a = "https://h.example:8443/hooks/s3cret?token=t0ken"
	for show, want := range map[Show]string{ShowAll: a, ShowPath: "https://h.example:8443/hooks/s3cret", ShowHost: "https://h.example:8443"} {
		if got := Display(probe.KindHTTP, a, show); got != want {
			t.Errorf("%d: %q", show, got)
		}
	}
}

func TestByDayAndShare(t *testing.T) {
	got := map[string]int64{}
	from := time.Date(2026, 3, 28, 23, 0, 0, 0, time.UTC).Unix()
	byDay(from, from+26*3600, func(d string, s int64) { got[d] += s })
	if got["2026-03-28"] != 3600 || got["2026-03-29"] != 86400 || got["2026-03-30"] != 3600 {
		t.Errorf("%v", got)
	}
	if v, ok := Share(3, 1); !ok || v != 75 {
		t.Error(v, ok)
	}
	if _, ok := Share(0, 0); ok {
		t.Error("a share of nothing")
	}
}

func TestRemoveAndPrune(t *testing.T) {
	e := newEnv(t)
	defer e.stop()
	id := e.add("a", "", 30)
	e.answers(fail)
	e.run(3 * time.Minute)
	e.k.Rollup(context.Background())
	count := func() int {
		var n int
		if err := e.st.R.QueryRow(`SELECT (SELECT count(*) FROM uptime_slots) + (SELECT count(*) FROM uptime_days) + (SELECT count(*) FROM uptime_outages)`).Scan(&n); err != nil && !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		return n
	}
	if count() == 0 {
		t.Fatal("nothing written")
	}
	if err := e.k.remove(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	e.k.Rollup(context.Background())
	if n := count(); n != 0 {
		t.Errorf("%d rows left", n)
	}
}

// Plan 0063: an administrator's read token and AI client see every check, a member and a member's
// token only those of a project.
func TestWhoSeesWhichCheck(t *testing.T) {
	own, ofProject := check{}, check{projectID: 1}
	for who, c := range map[string]struct {
		a   actions.Actor
		all bool
	}{
		"an admin":              {actions.UserActor("u", actions.RoleAdmin, actions.ScopeAdmin, time.Time{}), true},
		"an admin's read token": {actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead), true},
		"an AI client":          {actions.MCPActor("t", actions.RoleAdmin), true},
		"a member":              {actions.UserActor("m", actions.RoleMember, actions.ScopeWrite, time.Time{}), false},
		"a member's token":      {actions.TokenActor("t", actions.RoleMember, actions.ScopeRead), false},
	} {
		if visible(own, c.a) != c.all || !visible(ofProject, c.a) {
			t.Errorf("%s: %v %v", who, visible(own, c.a), visible(ofProject, c.a))
		}
	}
}
