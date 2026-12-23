package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// watchFS is a small host: the three identity files and a pidfile Stat. It fails the
// test when a /proc/<pid>/... path is opened, as ProtectProc=invisible would hide it.
type watchFS struct {
	checks.FS // nil: any other call panics
	t         *testing.T
	boot      string // "" = unreadable
	uptime    string // seconds, as /proc/uptime prints them; "" = unreadable
	pid       string // "" = unreadable
	pidMode   fs.FileMode
	ino       uint64
	mtimeNS   int64
	reads     atomic.Int32
}

var procPid = regexp.MustCompile(`^/proc/[0-9]+(/|$)`)

func (w *watchFS) guard(name string) {
	if procPid.MatchString(name) {
		w.t.Errorf("opened %s: under ProtectProc=invisible this is hidden", name)
	}
}

func (w *watchFS) ReadFile(name string, limit int) ([]byte, error) {
	w.guard(name)
	w.reads.Add(1)
	var s string
	switch name {
	case pathBootID:
		s = w.boot
	case pathUptime:
		if w.uptime != "" {
			s = w.uptime + " 123.45\n"
		}
	case pathDockerPID:
		s = w.pid
	default:
		return nil, fs.ErrNotExist
	}
	if s == "" {
		return nil, fs.ErrNotExist
	}
	if len(s) > limit {
		return nil, checks.ErrTooLarge
	}
	return []byte(s), nil
}

func (w *watchFS) Lstat(name string) (checks.FileInfo, error) {
	w.guard(name)
	if name != pathDockerPID || w.pid == "" {
		return checks.FileInfo{}, fs.ErrNotExist
	}
	mode := w.pidMode
	if mode == 0 {
		mode = 0o644
	}
	return checks.FileInfo{Mode: mode, Ino: w.ino, ModTimeNS: w.mtimeNS}, nil
}

const (
	bootA = "11111111-1111-4111-8111-111111111111"
	bootB = "22222222-2222-4222-8222-222222222222"
)

func newWatchFS(t *testing.T) *watchFS {
	return &watchFS{t: t, boot: bootA, uptime: "100000.50", pid: "812\n", ino: 4242, mtimeNS: time.Now().Add(-time.Hour).UnixNano()}
}

type watchRig struct {
	*recRig
	fs     *watchFS
	rw     *RestartWatch
	queued []RestartEvent
	now    time.Time
}

func newWatchRig(t *testing.T) *watchRig {
	t.Helper()
	g := newRecRig(t, nil)
	w := &watchRig{recRig: g, fs: newWatchFS(t), now: time.Now().UTC()}
	w.rw = NewRestartWatch(RestartWatchDeps{FS: w.fs, DB: g.st, Act: g.runner.cfg.Inv, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now: func() time.Time { return w.now },
		Queue: func(_ context.Context, ev RestartEvent) error {
			w.queued = append(w.queued, ev)
			return nil
		}})
	RegisterRestartActions(g.reg, w.rw)
	return w
}

func (w *watchRig) connect(first, ended bool) { w.rw.OnConnected(context.Background(), first, ended) }

func (w *watchRig) stored() string {
	var v string
	if err := w.st.R.QueryRow(`SELECT value FROM meta WHERE key = ?`, MetaRestartWatch).Scan(&v); err != nil {
		return ""
	}
	return v
}

// recorded lists the targets of the recorded restarts (outcome rows).
func (w *watchRig) recorded() []string {
	rows, err := w.st.R.Query(`SELECT target, result FROM audit_log WHERE action = ? AND phase = 'outcome' ORDER BY id`, ActionRestartRecorded)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var tg, res string
		_ = rows.Scan(&tg, &res)
		out = append(out, tg+" "+res)
	}
	return out
}

func (w *watchRig) writes() int {
	var n int
	_ = w.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = ?`, ActionRestartRecorded).Scan(&n)
	return n
}

func TestIdentityReading(t *testing.T) {
	for _, c := range []struct {
		name string
		mod  func(*watchFS)
		pid  int64
	}{
		{"good", func(*watchFS) {}, 812},
		{"negative", func(w *watchFS) { w.pid = "-1" }, 0},
		{"letters", func(w *watchFS) { w.pid = "abc" }, 0},
		{"forty bytes", func(w *watchFS) { w.pid = strings.Repeat("1", 40) }, 0},
		{"a directory", func(w *watchFS) { w.pidMode = fs.ModeDir | 0o755 }, 0},
		{"a fifo", func(w *watchFS) { w.pidMode = fs.ModeNamedPipe | 0o644 }, 0},
		{"no inode", func(w *watchFS) { w.ino = 0 }, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWatchFS(t)
			c.mod(w)
			r := NewRestartWatch(RestartWatchDeps{FS: w}).readIdentity()
			if r.DockerPID != c.pid || (c.pid == 0) == r.daemonKnown() {
				t.Fatalf("%+v", r)
			}
			if c.pid != 0 && (r.DockerIno != 4242 || r.DockerMtimeNS != w.mtimeNS || r.BootID != bootA || r.boot.IsZero() || r.boot.Before(time.Now().Add(-100005*time.Second)) || r.boot.After(time.Now().Add(-99995*time.Second))) {
				t.Fatalf("%+v", r)
			}
		})
	}
	t.Run("boot id must be a uuid", func(t *testing.T) {
		w := newWatchFS(t)
		w.boot = "not-a-uuid\n"
		if r := NewRestartWatch(RestartWatchDeps{FS: w}).readIdentity(); r.BootID != "" {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("a new mtime or inode is another identity", func(t *testing.T) {
		w := newWatchFS(t)
		a := NewRestartWatch(RestartWatchDeps{FS: w}).readIdentity()
		w.mtimeNS += 1
		b := NewRestartWatch(RestartWatchDeps{FS: w}).readIdentity()
		w.ino++
		c := NewRestartWatch(RestartWatchDeps{FS: w}).readIdentity()
		if a.daemon() == b.daemon() || b.daemon() == c.daemon() {
			t.Fatal("the identity did not change")
		}
	})
}

// TestIdentityWithProcPidHidden: the identity is fully known with no /proc/<pid> path
// available, and the fake fails the test if one is opened (R1).
func TestIdentityWithProcPidHidden(t *testing.T) {
	w := newWatchFS(t)
	r := NewRestartWatch(RestartWatchDeps{FS: w}).readIdentity()
	if !r.daemonKnown() || r.BootID == "" || r.reason != "" {
		t.Fatalf("%+v", r)
	}
}

func TestRestartWatchDecisions(t *testing.T) {
	g := newWatchRig(t)
	// Row 1: the baseline is silent.
	g.connect(true, false)
	if len(g.recorded()) != 0 || g.stored() == "" || len(g.queued) != 0 {
		t.Fatalf("baseline: %v %q", g.recorded(), g.stored())
	}
	base := g.stored()
	// Row 6: ServerDock restarted alone: nothing, and no write.
	g.connect(true, false)
	g.connect(false, true)
	if len(g.recorded()) != 0 || g.stored() != base {
		t.Fatal("the same daemon recorded something")
	}
	// Row 3: a new daemon (a new mtime, the same PID) is a docker event at the new mtime, also when first.
	g.fs.mtimeNS = time.Now().Add(-30 * time.Second).UnixNano()
	g.connect(true, false)
	rec := g.recorded()
	want := time.Unix(0, g.fs.mtimeNS).UTC().Truncate(time.Second).Format(time.RFC3339)
	if len(rec) != 1 || rec[0] != "docker "+want+" ok" || len(g.queued) != 1 || g.queued[0].What != RestartDocker {
		t.Fatalf("%v %v", rec, g.queued)
	}
	if !strings.Contains(g.stored(), fmt.Sprint(g.fs.mtimeNS)) {
		t.Fatalf("not stored: %s", g.stored())
	}
	// Row 2: a new boot gives only a server event, at the boot time, also with the pidfile unreadable.
	g.fs.boot, g.fs.uptime, g.fs.pid = bootB, "120.00", ""
	g.connect(true, false)
	rec = g.recorded()
	if len(rec) != 2 || !strings.HasPrefix(rec[1], "server ") || len(g.queued) != 2 || g.queued[1].What != RestartServer {
		t.Fatalf("%v", rec)
	}
	var st watchState
	_ = json.Unmarshal([]byte(g.stored()), &st)
	if st.BootID != bootB || st.daemonKnown() {
		t.Fatalf("a new boot replaces the whole identity: %+v", st)
	}
	// Row 4: stored unknown, now known, same boot.
	g.fs.pid, g.fs.mtimeNS, g.fs.ino = "900\n", time.Now().Add(-10*time.Second).UnixNano(), 7
	g.connect(true, true) // first: silent
	if len(g.recorded()) != 2 || !strings.Contains(g.stored(), `"docker_pid":900`) {
		t.Fatalf("row 4 first: %v %s", g.recorded(), g.stored())
	}
}

func TestRestartWatchRows4And5(t *testing.T) {
	for _, c := range []struct {
		name         string
		first, ended bool
		want         int
	}{{"first", true, true, 0}, {"no docker end", false, false, 0}, {"connection", false, true, 1}} {
		t.Run("row 4 "+c.name, func(t *testing.T) {
			g := newWatchRig(t)
			g.fs.pid = "" // baseline with an unknown daemon
			g.connect(true, false)
			g.fs.pid = "812\n"
			g.connect(c.first, c.ended)
			rec := g.recorded()
			if len(rec) != c.want || (c.want == 1 && !strings.HasPrefix(rec[0], "docker_connection ")) {
				t.Fatalf("%v", rec)
			}
			if !strings.Contains(g.stored(), `"docker_pid":812`) {
				t.Fatalf("not stored: %s", g.stored())
			}
		})
	}
	t.Run("row 5 never overwrites", func(t *testing.T) {
		g := newWatchRig(t)
		g.connect(true, false)
		before := g.stored()
		g.fs.pid = ""
		g.connect(false, false)
		g.connect(true, true) // first: none
		if g.stored() != before || len(g.recorded()) != 0 {
			t.Fatalf("%s %v", g.stored(), g.recorded())
		}
		g.connect(false, true) // unknown identity, docker ended: a connection event
		if rec := g.recorded(); len(rec) != 1 || !strings.HasPrefix(rec[0], "docker_connection ") || g.stored() != before {
			t.Fatalf("%v %s", rec, g.stored())
		}
		// A later known reading equal to the stored one gives no event; a different one does.
		g.fs.pid = "812\n"
		g.connect(false, false)
		if len(g.recorded()) != 1 {
			t.Fatal("the same daemon gave an event")
		}
		g.fs.mtimeNS++
		g.connect(false, false)
		if rec := g.recorded(); len(rec) != 2 || !strings.HasPrefix(rec[1], "docker ") {
			t.Fatalf("%v", rec)
		}
	})
	t.Run("boot id unknown keeps the stored one", func(t *testing.T) {
		g := newWatchRig(t)
		g.connect(true, false)
		g.fs.boot = ""
		g.fs.mtimeNS++
		g.connect(false, false)
		if rec := g.recorded(); len(rec) != 1 || !strings.HasPrefix(rec[0], "docker ") {
			t.Fatalf("%v", rec)
		}
		if !strings.Contains(g.stored(), bootA) {
			t.Fatalf("boot id lost: %s", g.stored())
		}
	})
}

func TestRestartWatchWritesOnlyOnChange(t *testing.T) {
	g := newWatchRig(t)
	g.connect(true, false)
	count := func(q string) int {
		var n int
		_ = g.st.R.QueryRow(q).Scan(&n)
		return n
	}
	auditBefore := count(`SELECT count(*) FROM audit_log`)
	var maxID int64
	_ = g.st.R.QueryRow(`SELECT COALESCE(MAX(id),0) FROM audit_log`).Scan(&maxID)
	stored := g.stored()
	for range 50 {
		g.connect(false, false)
	}
	if count(`SELECT count(*) FROM audit_log`) != auditBefore || g.stored() != stored {
		t.Fatal("an ordinary reconnect wrote")
	}
	// One restart: one meta write and one audit pair.
	g.fs.mtimeNS += 1e9
	g.connect(false, true)
	if got := count(`SELECT count(*) FROM audit_log`) - auditBefore; got != 2 {
		t.Fatalf("%d audit rows", got)
	}
	if g.stored() == stored || len(g.queued) != 1 {
		t.Fatal("the restart was not stored and queued once")
	}
}

func TestRestartRecordedValidate(t *testing.T) {
	now := time.Now().UTC()
	for _, c := range []struct {
		what string
		at   time.Time
		ok   bool
	}{
		{"docker", now, true}, {"server", now.Add(-29 * 24 * time.Hour), true}, {"docker_connection", now.Add(time.Minute), true},
		{"reboot", now, false}, {"", now, false}, {"docker", now.Add(-31 * 24 * time.Hour), false}, {"docker", now.Add(10 * time.Minute), false},
	} {
		err := RestartRecordedIn{What: c.what, At: c.at.Format(time.RFC3339)}.Validate()
		if (err == nil) != c.ok {
			t.Errorf("%+v: %v", c, err)
		}
	}
	if (RestartRecordedIn{What: "docker", At: "yesterday"}).Validate() == nil {
		t.Error("a bad time was accepted")
	}
}

// The restart actions are system-only: every actor but the system is denied, and they are
// not in REST or OpenAPI (ConsoleOnly with a System reason).
func TestRestartActionsAreSystemOnly(t *testing.T) {
	g := newWatchRig(t)
	found := 0
	for _, a := range g.reg.List() {
		if a.Name == ActionRestartRecorded {
			found++
			if !a.ConsoleOnly || a.System == "" || a.JobOnly || a.Risk == actions.RiskDestructive {
				t.Errorf("%+v", a)
			}
		}
	}
	if found != 1 {
		t.Fatalf("registered %d", found)
	}
	raw, _ := json.Marshal(RestartRecordedIn{What: "docker", At: time.Now().UTC().Format(time.RFC3339)})
	for name, a := range map[string]actions.Actor{
		"admin user": actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour)),
		"token":      actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin),
		"mcp":        actions.MCPActor("1", actions.RoleAdmin),
	} {
		if _, err := g.reg.Invoke(context.Background(), a, ActionRestartRecorded, raw, actions.Options{}); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := g.runner.cfg.Inv.Invoke(context.Background(), ActionRestartRecorded, raw, actions.Options{}); err != nil {
		t.Fatalf("the system: %v", err)
	}
	if g.stored() != "" {
		t.Error("a system call with no pending state wrote the row")
	}
	bad, _ := json.Marshal(RestartRecordedIn{What: "reboot", At: time.Now().UTC().Format(time.RFC3339)})
	if _, err := g.runner.cfg.Inv.Invoke(context.Background(), ActionRestartRecorded, bad, actions.Options{}); err == nil {
		t.Error("a bad what was accepted")
	}
}

// ---- activity ----

func TestActivityRestartKinds(t *testing.T) {
	g := newActRig(t)
	t0 := g.clk.Now()
	ev := t0.Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	g.row("system.restart_recorded", "system", "system", "docker "+ev, "ok", `{"what":"docker"}`, "")
	g.row("system.restart_recorded", "system", "system", "server "+t0.Add(-3*time.Hour).UTC().Format(time.RFC3339), "ok", `{}`, "")
	g.row("system.restart_recorded", "system", "system", "docker_connection "+t0.Add(-4*time.Hour).UTC().Format(time.RFC3339), "ok", `{}`, "")
	g.row("system.restart_recorded", "system", "system", "server noticed "+t0.Add(-5*time.Hour).UTC().Format(time.RFC3339), "ok", `{}`, "")
	g.row("system.restart_check", "system", "system", "docker docker_down", audit.ResultError, `{}`, "")
	g.row("system.restart_check", "system", "system", "docker 2", audit.ResultError, `{}`, "SECRET-ERROR")
	g.row("system.restart_check", "system", "system", "server 0", "ok", `{}`, "")
	// Malformed targets drop the item.
	g.row("system.restart_recorded", "system", "system", "docker not-a-time", "ok", `{}`, "")
	g.row("system.restart_recorded", "system", "system", "reboot "+ev, "ok", `{}`, "")
	g.row("system.restart_recorded", "system", "system", "docker "+ev+" extra", "ok", `{}`, "")
	g.row("system.restart_check", "system", "system", "docker two", "ok", `{}`, "")
	g.row("system.restart_check", "system", "system", "docker 99999", "ok", `{}`, "")
	out, raw := g.items()
	got := map[string]ActivityItem{}
	for _, it := range out.Items {
		if !it.TimeUnknown {
			got[it.Kind+fmt.Sprint(it.Count)] = it
		}
	}
	if len(out.Items) != 7 {
		t.Fatalf("%v", kinds(out))
	}
	if it := got["docker_restarted0"]; it.At != ev || it.By != "serverdock" || it.Subject != "" || it.Result != "ok" {
		t.Errorf("docker: %+v", it)
	}
	if it := got["server_restarted0"]; it.At != t0.Add(-3*time.Hour).UTC().Format(time.RFC3339) {
		t.Errorf("server: %+v", it)
	}
	var unknown, down int
	for _, it := range out.Items {
		if it.Kind == "server_restarted" && it.TimeUnknown && it.At == t0.Add(-5*time.Hour).UTC().Format(time.RFC3339) {
			unknown++
		}
		if it.Kind == "restart_docker_down" && it.Result == "failed" && it.Count == 0 {
			down++
		}
	}
	if unknown != 1 || down != 1 {
		t.Errorf("unknown time %d, docker down %d: %v", unknown, down, kinds(out))
	}
	if !has(out, "docker_reconnected") {
		t.Error("no docker_reconnected")
	}
	if it := got["restart_checked2"]; it.Result != "failed" || it.Count != 2 {
		t.Errorf("check: %+v", it)
	}
	if strings.Contains(raw, "SECRET-ERROR") || strings.Contains(raw, `"what"`) {
		t.Errorf("error text or arguments leaked: %s", raw)
	}
	// Sorted by the event time, newest first: the check rows (now) come before the events.
	times := []string{}
	for _, it := range out.Items {
		times = append(times, it.At)
	}
	for i := 1; i < len(times); i++ {
		if times[i] > times[i-1] {
			t.Errorf("not newest first: %v", times)
		}
	}
}

// A time that cannot be read or believed is not invented: the event says so and carries the
// time it was noticed (plan 0023, review).
func TestRestartWatchUnknownTimes(t *testing.T) {
	g := newWatchRig(t)
	g.connect(true, false) // baseline
	// A new boot with no uptime: the server event has no known time.
	g.fs.boot, g.fs.uptime = bootB, ""
	g.connect(true, false)
	rec := g.recorded()
	want := "server noticed " + g.now.UTC().Format(time.RFC3339) + " ok"
	if len(rec) != 1 || rec[0] != want || len(g.queued) != 1 || !g.queued[0].Unknown || !g.queued[0].At.Equal(g.now.UTC()) {
		t.Fatalf("%v %+v", rec, g.queued)
	}
	// A pidfile time from the future (a wrong clock) is not used either.
	g.fs.mtimeNS = g.now.Add(time.Hour).UnixNano()
	g.connect(true, false)
	rec = g.recorded()
	if len(rec) != 2 || rec[1] != "docker noticed "+g.now.UTC().Format(time.RFC3339)+" ok" || !g.queued[1].Unknown {
		t.Fatalf("%v %+v", rec, g.queued)
	}
	// A known time is not marked.
	g.fs.mtimeNS = g.now.Add(-time.Minute).UnixNano()
	g.fs.ino++
	g.connect(true, false)
	if n := len(g.queued); n != 3 || g.queued[2].Unknown {
		t.Fatalf("%+v", g.queued)
	}
}

// stubRunner lets a test choose what the action runner answers.
type stubRunner struct {
	res actions.Result
	err error
}

func (s stubRunner) Invoke(context.Context, string, json.RawMessage, actions.Options) (actions.Result, error) {
	return s.res, s.err
}

// The check is queued when the restart is recorded even if the audit outcome could not be
// written; it is not queued when nothing was recorded.
func TestRestartWatchQueuesAfterRecordedRestart(t *testing.T) {
	for _, c := range []struct {
		name string
		res  actions.Result
		err  error
		want int
	}{
		{"ok", actions.Result{Out: RestartRecordedOut{Recorded: true}}, nil, 1},
		{"audit outcome failed", actions.Result{Out: RestartRecordedOut{Recorded: true}}, audit.ErrAuditOutcome, 1},
		{"recorded but another error", actions.Result{Out: RestartRecordedOut{Recorded: true}}, errors.New("x"), 1},
		{"not recorded", actions.Result{}, errors.New("denied"), 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newWatchRig(t)
			g.connect(true, false) // baseline, so the next boot is an event
			g.fs.boot = bootB
			var queued int
			g.rw.d.Act = stubRunner{c.res, c.err}
			g.rw.d.Queue = func(context.Context, RestartEvent) error { queued++; return nil }
			g.connect(true, false)
			if queued != c.want {
				t.Fatalf("queued %d, want %d", queued, c.want)
			}
		})
	}
}
