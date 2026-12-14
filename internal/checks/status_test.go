package checks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
)

// svcShow is what `systemctl show serverdock` prints for the properties status asks for.
func svcShow(active, sub, result string, kv ...string) string {
	m := map[string]string{"LoadState": "loaded", "ActiveState": active, "SubState": sub, "Result": result,
		"ExecMainStatus": "0", "MainPID": "0", "NRestarts": "0", "StatusText": "", "InvocationID": "inv-0"}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	var sb strings.Builder
	for k, v := range m {
		sb.WriteString(k + "=" + v + "\n")
	}
	return sb.String()
}

// seqRunner answers `systemctl show` from a script (the last answer repeats), records every call,
// and fails the actions named in actErr.
type seqRunner struct {
	shows  []string
	showAt int
	showEr error // returned (with no output) by every show
	actErr map[string]error
	calls  []string
}

func (s *seqRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	key := strings.Join(append([]string{name}, args...), " ")
	s.calls = append(s.calls, key)
	if name == "systemctl" && len(args) > 0 && args[0] == "show" {
		if s.showEr != nil {
			return nil, s.showEr
		}
		i := min(s.showAt, len(s.shows)-1)
		s.showAt++
		return []byte(s.shows[i]), nil
	}
	return nil, s.actErr[strings.Join(args[:min(len(args), 1)], " ")]
}

func (s *seqRunner) did(prefix string) bool {
	for _, c := range s.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

// fakeClock moves only when something sleeps.
type fakeClock struct {
	t      time.Time
	sleeps int
}

func newClock() *fakeClock          { return &fakeClock{t: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)} }
func (c *fakeClock) Now() time.Time { return c.t }
func (c *fakeClock) Sleep(_ context.Context, d time.Duration) error {
	c.sleeps++
	c.t = c.t.Add(d)
	return nil
}

func statusEnv(shows ...string) (Env, *seqRunner, *memFS) {
	m := newMemFS()
	rn := &seqRunner{shows: shows}
	return Env{Mode: ModeDoctor, FS: m, Run: rn, Getenv: func(string) string { return "" }, GOOS: "linux", GOARCH: "amd64",
		Data: "/var/lib/serverdock", Version: "9.9.9"}, rn, m
}

func TestStatusExitCodes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		show  string
		err   error
		state string
		exit  int
	}{
		{"active", svcShow("active", "running", "success", "MainPID", "7"), nil, SvcRunning, 0},
		{"inactive", svcShow("inactive", "dead", "success"), nil, SvcStopped, 3},
		{"failed", svcShow("failed", "failed", "exit-code", "ExecMainStatus", "1"), nil, SvcFailed, 3},
		{"activating", svcShow("activating", "start", "success"), nil, SvcStarting, 3},
		{"deactivating", svcShow("deactivating", "stop-sigterm", "success"), nil, SvcStopping, 3},
		{"no unit", svcShow("inactive", "dead", "success", "LoadState", "not-found"), nil, SvcNotInstalled, 4},
		{"systemctl fails", "", errors.New("exit status 1"), SvcUnknown, 4},
		{"no answer for the state", svcShow("", "", ""), nil, SvcUnknown, 4},
		{"a state systemd may add one day", svcShow("maintenance", "x", ""), nil, SvcUnknown, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, rn, _ := statusEnv(tc.show)
			rn.showEr = tc.err
			rep := Status(context.Background(), env)
			if rep.Service.State != tc.state || rep.Exit != tc.exit {
				t.Fatalf("state %q exit %d, want %q %d (%s)", rep.Service.State, rep.Exit, tc.state, tc.exit, rep.Service.Meaning)
			}
			if tc.exit != 0 {
				var sb strings.Builder
				rep.WriteText(&sb)
				if !strings.Contains(sb.String(), fmt.Sprintf("Exit status %d", tc.exit)) {
					t.Errorf("the text does not say the exit status:\n%s", sb.String())
				}
			}
		})
	}
	t.Run("no runner at all is unknown, never running", func(t *testing.T) {
		env, _, _ := statusEnv()
		env.Run = nil
		if rep := Status(context.Background(), env); rep.Exit != 4 || rep.Service.State != SvcUnknown {
			t.Fatalf("%d %s", rep.Exit, rep.Service.State)
		}
	})
}

func statusText(rep *StatusReport) string {
	var sb strings.Builder
	rep.WriteText(&sb)
	return sb.String()
}

func TestStatusShowsExit78AsNoRetry(t *testing.T) {
	env, _, _ := statusEnv(svcShow("failed", "failed", "exit-code", "ExecMainStatus", "78"))
	rep := Status(context.Background(), env)
	txt := statusText(rep)
	for _, want := range []string{"refused to start", "exit status 78", "will not retry"} {
		if !strings.Contains(txt, want) {
			t.Errorf("missing %q in:\n%s", want, txt)
		}
	}
	if strings.Contains(txt, "reset-failed") {
		t.Errorf("an exit 78 needs the cause fixed, not reset-failed:\n%s", txt)
	}
}

func TestStatusShowsTimeoutRestartLoop(t *testing.T) {
	// Result=timeout is visible only while systemd waits to restart (spike 04b, lines 5-6, 39-40).
	for _, sub := range []string{"auto-restart", "auto-restart-queued"} {
		env, _, _ := statusEnv(svcShow("activating", sub, "timeout", "NRestarts", "3"))
		rep := Status(context.Background(), env)
		txt := statusText(rep)
		for _, want := range []string{"timed out", "keeps retrying", "restart number 3", "sudo serverdock stop"} {
			if !strings.Contains(txt, want) {
				t.Errorf("%s: missing %q in:\n%s", sub, want, txt)
			}
		}
		if rep.Service.State == SvcRunning || rep.Exit != ExitStopped {
			t.Errorf("a start loop was reported as %s, exit %d", rep.Service.State, rep.Exit)
		}
	}
	// The same words without a timeout are a plain restart, not "timed out".
	env, _, _ := statusEnv(svcShow("activating", "auto-restart", "exit-code", "NRestarts", "2"))
	if txt := statusText(Status(context.Background(), env)); strings.Contains(txt, "timed out") {
		t.Errorf("a crash restart was called a timeout:\n%s", txt)
	}
	// Once the next start begins, systemd shows Result=success again: one honest message.
	env, _, _ = statusEnv(svcShow("activating", "start", "success", "NRestarts", "3"))
	rep := Status(context.Background(), env)
	txt := statusText(rep)
	for _, want := range []string{"starting again after 3 restarts; if this keeps going, the start is hanging or crashing", "journalctl -u serverdock", "sudo serverdock stop"} {
		if !strings.Contains(txt, want) {
			t.Errorf("missing %q in:\n%s", want, txt)
		}
	}
	if strings.Contains(txt, "result: success") || strings.Contains(txt, "ended") || rep.Service.State == SvcRunning || rep.Exit != ExitStopped {
		t.Errorf("%s exit %d:\n%s", rep.Service.State, rep.Exit, txt)
	}
	// A first start (no restarts) is a plain start.
	env, _, _ = statusEnv(svcShow("activating", "start", "success"))
	if txt := statusText(Status(context.Background(), env)); strings.Contains(txt, "starting again") {
		t.Errorf("%s", txt)
	}
}

func TestStatusShowsGaveUpAfterAutomaticRestarts(t *testing.T) {
	// Spike 04-v6-v7.txt lines 108 and 139: five fast failures end as failed/exit-code with NRestarts=5.
	env, _, _ := statusEnv(svcShow("failed", "failed", "exit-code", "NRestarts", "5", "ExecMainStatus", "1"))
	txt := statusText(Status(context.Background(), env))
	for _, want := range []string{"gave up restarting it", "after 5 automatic restarts", "sudo systemctl reset-failed serverdock", "sudo serverdock start"} {
		if !strings.Contains(txt, want) {
			t.Errorf("missing %q in:\n%s", want, txt)
		}
	}
	if strings.Index(txt, "reset-failed") > strings.Index(txt, "sudo serverdock start") {
		t.Errorf("reset-failed must come before start:\n%s", txt)
	}
	// Exit 78 after restarts is still a refusal that systemd does not retry.
	env, _, _ = statusEnv(svcShow("failed", "failed", "exit-code", "NRestarts", "2", "ExecMainStatus", "78"))
	if txt := statusText(Status(context.Background(), env)); strings.Contains(txt, "reset-failed") || !strings.Contains(txt, "will not retry") {
		t.Errorf("%s", txt)
	}
	// A failure with no restarts is a plain failure.
	env, _, _ = statusEnv(svcShow("failed", "failed", "exit-code", "ExecMainStatus", "1"))
	if txt := statusText(Status(context.Background(), env)); strings.Contains(txt, "gave up") {
		t.Errorf("%s", txt)
	}
}

func TestStatusLoadStatesAndReloading(t *testing.T) {
	for _, tc := range []struct {
		load, state, fix string
	}{
		{"masked", SvcMasked, "sudo systemctl unmask serverdock"},
		{"bad-setting", SvcBadSetting, "systemctl cat serverdock"},
		{"error", SvcLoadError, "systemctl cat serverdock"},
	} {
		env, _, _ := statusEnv(svcShow("inactive", "dead", "success", "LoadState", tc.load))
		rep := Status(context.Background(), env)
		if rep.Service.State != tc.state || !strings.Contains(rep.Service.Fix, tc.fix) || rep.Exit == ExitRunning {
			t.Errorf("%s: %q exit %d fix %q", tc.load, rep.Service.State, rep.Exit, rep.Service.Fix)
		}
	}
	env, _, _ := statusEnv(svcShow("reloading", "reload", "success", "MainPID", "7"))
	if rep := Status(context.Background(), env); rep.Service.State != SvcRunning || rep.Exit != ExitRunning {
		t.Errorf("reloading: %q exit %d", rep.Service.State, rep.Exit)
	}
}

func TestStatusShowsStartLimitHit(t *testing.T) {
	env, _, _ := statusEnv(svcShow("failed", "failed", "start-limit-hit", "ExecMainStatus", "1"))
	txt := statusText(Status(context.Background(), env))
	for _, want := range []string{"gave up", "systemctl reset-failed serverdock", "sudo serverdock start"} {
		if !strings.Contains(txt, want) {
			t.Errorf("missing %q in:\n%s", want, txt)
		}
	}
	if strings.Index(txt, "reset-failed") > strings.Index(txt, "sudo serverdock start") {
		t.Errorf("reset-failed must come before start:\n%s", txt)
	}
}

func TestStatusHashesInstalledBinary(t *testing.T) {
	bin := []byte("the real release binary, version 0.2.0")
	good := releasetest.NewKey(t)
	setup := func(t *testing.T, content []byte) Env {
		ir := installRoot{t: t, root: t.TempDir()}
		ir.key(good)
		m, s := signManifest(t, good, "0.2.0", "0.1.0", bin)
		ir.pair("0.2.0", m, s)
		ir.write("var/lib/serverdock/bin/serverdock", content, 0o755)
		env := ir.env()
		env.Run = &seqRunner{shows: []string{svcShow("active", "running", "success", "MainPID", "5")}}
		return env
	}
	t.Run("a program that matches its manifest", func(t *testing.T) {
		rep := Status(context.Background(), setup(t, bin))
		if rep.Program.Binary != Ok || rep.Program.Version != "0.2.0" {
			t.Fatalf("%s %q: %s", rep.Program.Binary, rep.Program.Version, rep.Program.BinaryDetail)
		}
	})
	t.Run("a changed program is a problem even though the service is running (the wrapper's cache hides it, F3)", func(t *testing.T) {
		rep := Status(context.Background(), setup(t, append(append([]byte{}, bin...), 'X')))
		if rep.Program.Binary != Refuse || rep.Program.Version != "" {
			t.Fatalf("%s %q", rep.Program.Binary, rep.Program.Version)
		}
		txt := statusText(rep)
		if !strings.Contains(txt, "PROBLEM") || !strings.Contains(txt, "does not match any signed manifest") || !strings.Contains(txt, "Do not trust it") {
			t.Errorf("%s", txt)
		}
		if rep.Exit != ExitRunning {
			t.Errorf("the exit code is about the service, got %d", rep.Exit)
		}
	})
	t.Run("not installed as a service: the file is not looked at", func(t *testing.T) {
		env := setup(t, bin)
		env.Run = &seqRunner{shows: []string{svcShow("inactive", "dead", "", "LoadState", "not-found")}}
		if rep := Status(context.Background(), env); rep.Program.Binary != Skipped {
			t.Fatalf("%s", rep.Program.Binary)
		}
	})
}

func TestStatusListsJobs(t *testing.T) {
	env, _, _ := statusEnv(svcShow("active", "running", "success", "MainPID", "7"))
	env.Status = func(dir string, since time.Time) (StatusDB, error) {
		if dir != "/var/lib/serverdock" || !since.IsZero() {
			t.Errorf("asked for %q since %v", dir, since)
		}
		return StatusDB{Schema: "v6", AdminSetUp: true, Running: 1, Queued: 2, Services: 3, Domains: 2, PanelDomain: "panel.example.com",
			RunningJobs: []JobInfo{{ID: 41, Kind: "deploy", StartedAt: "2026-12-07T11:59:00.000Z"}}}, nil
	}
	m := env.FS.(*memFS)
	m.file("/var/lib/serverdock/serverdock.db", "x", 0o600, 1, 1)
	rep := Status(context.Background(), env)
	if !rep.Jobs.Known || rep.Jobs.Running != 1 || rep.Jobs.Queued != 2 || len(rep.Jobs.List) != 1 || rep.Jobs.Stale {
		t.Fatalf("%+v", rep.Jobs)
	}
	txt := statusText(rep)
	for _, want := range []string{"1 running, 2 queued", "job 41 (deploy)", "panel.example.com", "3 services, 2 domains", "an administrator is set up", "schema v6"} {
		if !strings.Contains(txt, want) {
			t.Errorf("missing %q in:\n%s", want, txt)
		}
	}
}

func TestStatusStaleRunningJobsAfterACrash(t *testing.T) {
	db := func(dir string, _ time.Time) (StatusDB, error) {
		return StatusDB{Schema: "v6", Running: 2, RunningJobs: []JobInfo{{ID: 8, Kind: "deploy"}, {ID: 9, Kind: "restart"}}}, nil
	}
	for _, tc := range []struct {
		name  string
		show  string
		stale bool
		known string // words the meaning must hold when the state is not known
	}{
		{"failed", svcShow("failed", "failed", "exit-code", "ExecMainStatus", "1"), true, ""},
		{"stopped", svcShow("inactive", "dead", "success"), true, ""},
		{"starting: a normal start has not settled them yet", svcShow("activating", "start", "success"), false, "ServerDock is starting, so it is not known whether they are still running"},
		{"starting again after restarts (sub-state start)", svcShow("activating", "start", "success", "NRestarts", "2"), false, "not known whether they are still running"},
		{"waiting to restart (auto-restart)", svcShow("activating", "auto-restart", "exit-code", "NRestarts", "1"), true, ""},
		{"waiting to restart after a start timeout", svcShow("activating", "auto-restart", "timeout", "NRestarts", "4"), true, ""},
		{"not installed", svcShow("inactive", "dead", "success", "LoadState", "not-found"), true, ""},
		{"running: they are live", svcShow("active", "running", "success", "MainPID", "7"), false, ""},
		{"stopping: they may still run", svcShow("deactivating", "stop-sigterm", "success"), false, "not known whether they are still running"},
		{"unknown state: they may still run", svcShow("maintenance", "x", ""), false, "not known whether they are still running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, _, m := statusEnv(tc.show)
			m.file("/var/lib/serverdock/serverdock.db", "x", 0o600, 1, 1)
			env.Status = db
			rep := Status(context.Background(), env)
			if rep.Jobs.Stale != tc.stale {
				t.Fatalf("stale = %v: %s", rep.Jobs.Stale, rep.Jobs.Meaning)
			}
			txt := statusText(rep)
			if tc.stale && (!strings.Contains(txt, "still marked running") || !strings.Contains(txt, "interrupted") || !strings.Contains(txt, "Nothing is running them")) {
				t.Errorf("%s", txt)
			}
			if !tc.stale && strings.Contains(txt, "still marked running") {
				t.Errorf("live jobs were called stale:\n%s", txt)
			}
			if tc.known != "" && (!strings.Contains(txt, tc.known) || strings.Contains(txt, "Nothing is running them")) {
				t.Errorf("an unknown state must not be called stale:\n%s", txt)
			}
		})
	}
}

func TestStatusUncleanDatabaseAfterACrash(t *testing.T) {
	env, _, m := statusEnv(svcShow("failed", "failed", "exit-code", "ExecMainStatus", "1"))
	m.file("/var/lib/serverdock/serverdock.db", "x", 0o600, 1, 1)
	env.Status = func(string, time.Time) (StatusDB, error) { return StatusDB{Unclean: true}, nil }
	rep := Status(context.Background(), env)
	txt := statusText(rep)
	if !strings.Contains(txt, "the last run did not close the database (crash or kill); jobs it was running will be marked interrupted at the next start") {
		t.Errorf("%s", txt)
	}
	if strings.Contains(txt, "could not be read") || rep.Jobs.Known || rep.DB.State != Unknown {
		t.Errorf("a crash was reported as a read failure:\n%s", txt)
	}
}

func TestStatusRunningBinaryNotInstalled(t *testing.T) {
	const want = "/var/lib/serverdock/bin/serverdock"
	for _, tc := range []struct {
		name   string
		target string
		noLink bool
		is     string
	}{
		{"the installed file", want, false, "yes"},
		{"the file was replaced after the start", want + " (deleted)", false, "no"},
		{"another path", "/tmp/serverdock", false, "no"},
		{"no permission to look", "", true, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, _, m := statusEnv(svcShow("active", "running", "success", "MainPID", "42"))
			if !tc.noLink {
				m.link("/proc/42/exe", tc.target)
			}
			rep := Status(context.Background(), env)
			if rep.Program.RunningIs != tc.is {
				t.Fatalf("%q: %s", rep.Program.RunningIs, rep.Program.RunningDetail)
			}
			if tc.is == "no" && !strings.Contains(statusText(rep), "is not the installed one") {
				t.Errorf("%s", statusText(rep))
			}
		})
	}
	t.Run("a service that is not running has nothing to compare", func(t *testing.T) {
		env, _, m := statusEnv(svcShow("inactive", "dead", "success"))
		m.link("/proc/42/exe", "/elsewhere")
		if rep := Status(context.Background(), env); rep.Program.RunningIs != "not-running" {
			t.Fatalf("%q", rep.Program.RunningIs)
		}
	})
}

func TestStatusShowsPendingLifecycleEvents(t *testing.T) {
	env, _, _ := statusEnv(svcShow("active", "running", "success", "MainPID", "7"))
	env.Lifecycle = func(dir string) (LifecycleState, error) {
		return LifecycleState{Events: []PendingEvent{{Kind: "upgrade", From: "0.1.0", To: "0.2.0", Time: "2026-12-07T10:00:00Z"}}, Skipped: 1, Newer: true}, nil
	}
	rep := Status(context.Background(), env)
	if len(rep.Events) != 1 || rep.Events[0].To != "0.2.0" {
		t.Fatalf("%+v", rep.Events)
	}
	txt := statusText(rep)
	for _, want := range []string{"upgrade from 0.1.0 to 0.2.0", "waiting to be recorded", "not understood", "newer format"} {
		if !strings.Contains(txt, want) {
			t.Errorf("missing %q in:\n%s", want, txt)
		}
	}
	env.Lifecycle = func(string) (LifecycleState, error) { return LifecycleState{}, errors.New("it is not a plain file") }
	rep = Status(context.Background(), env)
	if len(rep.Events) != 0 || !strings.Contains(statusText(rep), "was not changed") {
		t.Errorf("%s", statusText(rep))
	}
}

func TestStatusJSONFormat1(t *testing.T) {
	env, _, _ := statusEnv(svcShow("failed", "failed", "start-limit-hit"))
	rep := Status(context.Background(), env)
	var sb strings.Builder
	if err := rep.WriteJSON(&sb); err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(sb.String()), &doc); err != nil {
		t.Fatalf("%v\n%s", err, sb.String())
	}
	if doc["format"] != float64(1) || doc["exit"] != float64(3) {
		t.Errorf("format %v exit %v", doc["format"], doc["exit"])
	}
	for _, k := range []string{"service", "program", "database", "jobs", "pending_events", "notes", "host"} {
		if _, ok := doc[k]; !ok {
			t.Errorf("no %q", k)
		}
	}
	if ev, ok := doc["pending_events"].([]any); !ok || len(ev) != 0 {
		t.Errorf("pending_events must be an empty array, got %#v", doc["pending_events"])
	}
	if svc := doc["service"].(map[string]any); svc["state"] != "failed" || svc["result"] != "start-limit-hit" {
		t.Errorf("%v", svc)
	}
	if strings.Contains(sb.String(), "\x1b") {
		t.Error("control characters in the JSON")
	}
}

func TestStatusOutputIsPlainText(t *testing.T) {
	env, _, _ := statusEnv(svcShow("active", "running", "success", "MainPID", "7", "StatusText", "\x1b[31mready\x1b[0m SECRETLOOKING"))
	txt := statusText(Status(context.Background(), env))
	if strings.ContainsRune(txt, 0x1b) {
		t.Errorf("escape codes got through:\n%q", txt)
	}
}

func TestStatusHostLine(t *testing.T) {
	ubuntu := "ID=ubuntu\nID_LIKE=debian\n"
	run := func(files map[string]string) (*StatusReport, string) {
		env, _, m := statusEnv(svcShow("active", "running", "success", "MainPID", "7"))
		m.file(osReleasePath, ubuntu, 0o644, 0, 0)
		for k, v := range files {
			m.file(k, v, 0o644, 0, 0)
		}
		rep := Status(context.Background(), env) // no database: the read needs none
		return rep, statusText(rep)
	}
	rep, txt := run(nil)
	if rep.Host.Restart != "not_needed" || !strings.Contains(txt, "Host:      no restart needed") {
		t.Errorf("%+v\n%s", rep.Host, txt)
	}
	rep, txt = run(map[string]string{RebootFlagPath: "x", RebootPkgsPath: "linux-image-6.8.0-51-generic\nlibc6\n\x1b[31mevil\nb\nc\nd\ne\nf\n"})
	if rep.Host.Restart != "needed" || len(rep.Host.Packages) != 5 || rep.Host.More != 2 {
		t.Errorf("%+v", rep.Host)
	}
	if !strings.Contains(txt, "Host:      restart needed (requested by linux-image-6.8.0-51-generic, libc6, b, c, d and 2 more). See docs/guides/safe-server-updates.md") || strings.ContainsRune(txt, 0x1b) {
		t.Errorf("%s", txt)
	}
	var sb strings.Builder
	_ = rep.WriteJSON(&sb)
	if !strings.Contains(sb.String(), `"restart": "needed"`) && !strings.Contains(sb.String(), `"restart":"needed"`) {
		t.Errorf("%s", sb.String())
	}
	env, _, m := statusEnv(svcShow("active", "running", "success"))
	m.file(osReleasePath, "ID=debian\n", 0o644, 0, 0)
	m.file(KernelOSRelease, "6.1.0-28-amd64\n", 0o444, 0, 0)
	m.dir(BootDir, 0o755, 0, 0)
	m.file("/boot/vmlinuz-6.1.0-28-amd64", "x", 0o644, 0, 0)
	rep = Status(context.Background(), env)
	if rep.Host.Restart != "kernel_current" || !strings.Contains(statusText(rep), "Host:      no kernel restart needed (Debian does not flag other updates)") {
		t.Errorf("%+v\n%s", rep.Host, statusText(rep))
	}
	env, _, m = statusEnv(svcShow("active", "running", "success"))
	m.file(osReleasePath, "ID=fedora\n", 0o644, 0, 0)
	rep = Status(context.Background(), env)
	if rep.Host.Restart != "not_checked" || !strings.Contains(statusText(rep), "Host:      restart not checked on this system (ServerDock reads the restart signals of Ubuntu and Debian.)") {
		t.Errorf("%+v\n%s", rep.Host, statusText(rep))
	}
}

func TestHostUpdatesStatusText(t *testing.T) {
	at := "2026-12-07T10:30:00Z"
	cases := []struct {
		name string
		in   HostUpdatesView
		want []string
		not  []string
	}{
		{"off", HostUpdatesView{Panel: HostUpdatesOff}, []string{"off", "host-updates enable"}, nil},
		{"not set up", HostUpdatesView{Panel: HostUpdatesNotSetUp}, []string{"not set up", "serverdock upgrade"}, nil},
		{"unavailable", HostUpdatesView{Panel: HostUpdatesUnavailable}, []string{"not available"}, nil},
		{"unreadable", HostUpdatesView{Panel: HostUpdatesOn}, []string{"not readable", "sudo"}, nil},
		{"counts", HostUpdatesView{Panel: HostUpdatesOn, Readable: true, LastCheckAt: at, Pending: 7, Security: 2}, []string{"2026-12-07 10:30 UTC", "7 pending", "2 security"}, []string{"interrupted", "failed"}},
		{"interrupted", HostUpdatesView{Panel: HostUpdatesOn, Readable: true, Dpkg: true, Run: &HostUpdatesRunView{Kind: "upgrade", State: "running", Interrupted: true}}, []string{"upgrade was interrupted", "dpkg --configure -a"}, nil},
		{"failed", HostUpdatesView{Panel: HostUpdatesOn, Readable: true, Run: &HostUpdatesRunView{Kind: "upgrade", State: RunFailed}}, []string{"upgrade failed"}, []string{"dpkg"}},
	}
	for _, c := range cases {
		got := hostUpdatesText(c.in)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q lacks %q", c.name, got, w)
			}
		}
		for _, n := range c.not {
			if strings.Contains(got, n) {
				t.Errorf("%s: %q has %q", c.name, got, n)
			}
		}
	}
}
