package checks

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func svcEnv(clk *fakeClock, shows ...string) (Env, *seqRunner) {
	env, rn, _ := statusEnv(shows...)
	env.Now, env.Sleep = clk.Now, clk.Sleep
	return env, rn
}

func TestStartPrintsSuccessOnlyWhenActive(t *testing.T) {
	activating := svcShow("activating", "start", "success", "StatusText", "migrating 2 of 3")
	starting := svcShow("activating", "start", "success", "StatusText", "starting the proxy")
	active := svcShow("active", "running", "success", "MainPID", "7")
	const ok = "ServerDock is running."

	t.Run("it says running after the unit is active and not before", func(t *testing.T) {
		clk := newClock()
		env, rn := svcEnv(clk, svcShow("inactive", "dead", "success"), activating, activating, starting, active)
		var out strings.Builder
		if code := serviceStart(context.Background(), env, &out, time.Minute); code != 0 {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
		s := out.String()
		if strings.Count(s, ok) != 1 || !strings.HasSuffix(strings.TrimSpace(s), ok) {
			t.Errorf("success must be the last word, once:\n%s", s)
		}
		for _, want := range []string{"Start requested", "migrating 2 of 3", "starting the proxy", "now: activating (start)"} {
			if i := strings.Index(s, want); i < 0 || i > strings.Index(s, ok) {
				t.Errorf("%q must come before the success line:\n%s", want, s)
			}
		}
		if strings.Count(s, "migrating 2 of 3") != 1 {
			t.Errorf("a status line is printed once:\n%s", s)
		}
		if !rn.did("systemctl start --no-block serverdock") {
			t.Errorf("calls: %v", rn.calls)
		}
	})
	t.Run("still activating at the deadline is unknown, not success", func(t *testing.T) {
		clk := newClock()
		env, _ := svcEnv(clk, svcShow("inactive", "dead", "success"), activating)
		var out strings.Builder
		code := serviceStart(context.Background(), env, &out, 5*time.Second)
		if code != 4 || strings.Contains(out.String(), ok) || !strings.Contains(out.String(), "Unknown") || !strings.Contains(out.String(), "sudo serverdock status") {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("a timeout restart loop never reaches success", func(t *testing.T) {
		clk := newClock()
		env, _ := svcEnv(clk, svcShow("inactive", "dead", "success"), svcShow("activating", "auto-restart", "timeout", "NRestarts", "4"))
		var out strings.Builder
		code := serviceStart(context.Background(), env, &out, 5*time.Second)
		if code != 4 || strings.Contains(out.String(), ok) || !strings.Contains(out.String(), "restart number 4") {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("exit 78 is a failure that says it will not retry", func(t *testing.T) {
		clk := newClock()
		env, _ := svcEnv(clk, svcShow("inactive", "dead", "success"), activating, svcShow("failed", "failed", "exit-code", "ExecMainStatus", "78", "InvocationID", "inv-1"))
		var out strings.Builder
		code := serviceStart(context.Background(), env, &out, time.Minute)
		if code != 1 || strings.Contains(out.String(), ok) || !strings.Contains(out.String(), "will not retry") || !strings.Contains(out.String(), "did not start") {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("a failed unit that systemd has not yet restarted is not this start's outcome", func(t *testing.T) {
		clk := newClock()
		failed := svcShow("failed", "failed", "exit-code", "ExecMainStatus", "1")
		env, _ := svcEnv(clk, failed, failed, activating, active)
		var out strings.Builder
		if code := serviceStart(context.Background(), env, &out, time.Minute); code != 0 || !strings.Contains(out.String(), ok) {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("a unit that stays failed after the request fails", func(t *testing.T) {
		clk := newClock()
		failed := svcShow("failed", "failed", "exit-code", "ExecMainStatus", "1")
		env, _ := svcEnv(clk, failed, svcShow("failed", "failed", "exit-code", "ExecMainStatus", "1", "InvocationID", "inv-1"))
		var out strings.Builder
		if code := serviceStart(context.Background(), env, &out, time.Minute); code != 1 || strings.Contains(out.String(), ok) {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("a unit that goes back to inactive did not start", func(t *testing.T) {
		clk := newClock()
		env, _ := svcEnv(clk, svcShow("inactive", "dead", "success"), activating, svcShow("inactive", "dead", "success", "InvocationID", "inv-1"))
		var out strings.Builder
		if code := serviceStart(context.Background(), env, &out, time.Minute); code != 1 || strings.Contains(out.String(), ok) {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("a start queued behind docker.service: inactive for ten polls with the same invocation is not a failure", func(t *testing.T) {
		clk := newClock()
		queued := svcShow("inactive", "dead", "success")
		shows := []string{queued} // the read before the request
		for i := 0; i < 10; i++ {
			shows = append(shows, queued)
		}
		shows = append(shows, svcShow("activating", "start", "success", "InvocationID", "inv-1"), svcShow("active", "running", "success", "MainPID", "7", "InvocationID", "inv-1"))
		env, _ := svcEnv(clk, shows...)
		var out strings.Builder
		if code := serviceStart(context.Background(), env, &out, time.Minute); code != 0 || !strings.Contains(out.String(), ok) || strings.Contains(out.String(), "did not start") || strings.Contains(out.String(), "ended again") {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
		if clk.sleeps < 10 {
			t.Errorf("it gave up after %d polls", clk.sleeps)
		}
	})
	t.Run("a unit that never ran (empty id): inactive with no id is queued, not a failure", func(t *testing.T) {
		clk := newClock()
		never := svcShow("inactive", "dead", "success", "InvocationID", "")
		shows := []string{never, never, never, never, svcShow("activating", "start", "success", "InvocationID", "inv-1"), svcShow("active", "running", "success", "MainPID", "7", "InvocationID", "inv-1")}
		env, _ := svcEnv(clk, shows...)
		var out strings.Builder
		code := serviceStart(context.Background(), env, &out, time.Minute)
		s := out.String()
		if code != 0 || !strings.Contains(s, ok) || strings.Contains(s, "ended again") || strings.Contains(s, "did not start") {
			t.Fatalf("exit %d\n%s", code, s)
		}
	})
	t.Run("a unit that never ran and never begins is unknown at the idle limit", func(t *testing.T) {
		clk := newClock()
		env, _ := svcEnv(clk, svcShow("inactive", "dead", "success", "InvocationID", ""))
		var out strings.Builder
		code := serviceStart(context.Background(), env, &out, 13*time.Minute)
		if code != 4 || strings.Contains(out.String(), "ended again") || !strings.Contains(out.String(), "systemctl list-jobs") {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("a queued start that never begins is unknown at the deadline, not a failure", func(t *testing.T) {
		clk := newClock()
		env, _ := svcEnv(clk, svcShow("inactive", "dead", "success"))
		var out strings.Builder
		if code := serviceStart(context.Background(), env, &out, 5*time.Second); code != 4 || strings.Contains(out.String(), "did not start") || !strings.Contains(out.String(), "Unknown") {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("a new invocation that then fails is this start's failure", func(t *testing.T) {
		clk := newClock()
		env, _ := svcEnv(clk, svcShow("inactive", "dead", "success"), svcShow("inactive", "dead", "success"), svcShow("activating", "start", "success", "InvocationID", "inv-1"),
			svcShow("failed", "failed", "exit-code", "ExecMainStatus", "1", "InvocationID", "inv-1"))
		var out strings.Builder
		if code := serviceStart(context.Background(), env, &out, time.Minute); code != 1 || !strings.Contains(out.String(), "did not start") || strings.Contains(out.String(), ok) {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("start never runs reset-failed", func(t *testing.T) {
		clk := newClock()
		failed := svcShow("failed", "failed", "exit-code", "ExecMainStatus", "1")
		env, rn := svcEnv(clk, failed, svcShow("failed", "failed", "exit-code", "ExecMainStatus", "1", "InvocationID", "inv-1"))
		var out strings.Builder
		serviceStart(context.Background(), env, &out, time.Minute)
		if rn.did("systemctl reset-failed") {
			t.Errorf("calls: %v", rn.calls)
		}
	})
	t.Run("starting again after restarts is shown, never as success", func(t *testing.T) {
		clk := newClock()
		env, _ := svcEnv(clk, svcShow("inactive", "dead", "success"), svcShow("activating", "start", "success", "NRestarts", "3", "InvocationID", "inv-1"))
		var out strings.Builder
		if code := serviceStart(context.Background(), env, &out, 3*time.Second); code != 4 || !strings.Contains(out.String(), "restart number 3") || strings.Contains(out.String(), ok) {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("a masked unit is not started", func(t *testing.T) {
		clk := newClock()
		env, rn := svcEnv(clk, svcShow("inactive", "dead", "success", "LoadState", "masked"))
		var out strings.Builder
		if code := serviceStart(context.Background(), env, &out, time.Minute); code != 1 || rn.did("systemctl start") || !strings.Contains(out.String(), "sudo systemctl unmask serverdock") {
			t.Fatalf("%v\n%s", rn.calls, out.String())
		}
	})
	t.Run("systemctl cannot be asked while waiting is unknown", func(t *testing.T) {
		clk := newClock()
		env, rn := svcEnv(clk, svcShow("inactive", "dead", "success"))
		var out strings.Builder
		rn.shows = append(rn.shows, "") // the second answer is empty: systemctl show printed nothing
		code := serviceStart(context.Background(), env, &out, time.Minute)
		if code != 4 || strings.Contains(out.String(), ok) {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("a refused request is a failure and nothing is polled for success", func(t *testing.T) {
		clk := newClock()
		env, rn := svcEnv(clk, svcShow("inactive", "dead", "success"))
		rn.actErr = map[string]error{"start": errors.New("exit status 1")}
		var out strings.Builder
		code := serviceStart(context.Background(), env, &out, time.Minute)
		if code != 1 || strings.Contains(out.String(), ok) || !strings.Contains(out.String(), "was not started") {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
		if clk.sleeps != 0 {
			t.Errorf("it waited %d times for a start that was never accepted", clk.sleeps)
		}
	})
	t.Run("the start limit is explained with reset-failed", func(t *testing.T) {
		clk := newClock()
		env, rn := svcEnv(clk, svcShow("failed", "failed", "start-limit-hit"))
		rn.actErr = map[string]error{"start": errors.New("exit status 1")}
		var out strings.Builder
		code := serviceStart(context.Background(), env, &out, time.Minute)
		if code != 1 || !strings.Contains(out.String(), "systemctl reset-failed serverdock") || strings.Contains(out.String(), ok) {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("a start the start limit refuses at run time is reported, not waited out", func(t *testing.T) {
		// systemctl accepts the job (exit 0); systemd then refuses it without a new
		// invocation, and only Result changes.
		clk := newClock()
		t0 := clk.Now()
		before := svcShow("failed", "failed", "exit-code", "NRestarts", "5", "InvocationID", "inv-1")
		after := svcShow("failed", "failed", "start-limit-hit", "NRestarts", "5", "InvocationID", "inv-1")
		env, _ := svcEnv(clk, before, before, after)
		var out strings.Builder
		code := serviceStart(context.Background(), env, &out, 13*time.Minute)
		s := out.String()
		if code != 1 || strings.Contains(s, ok) || strings.Contains(s, "has not failed") || !strings.Contains(s, "systemctl reset-failed serverdock") {
			t.Fatalf("exit %d\n%s", code, s)
		}
		if e := clk.Now().Sub(t0); e >= time.Minute {
			t.Errorf("it waited %s for an outcome systemd had already given", e)
		}
	})
	t.Run("a request systemd never runs ends as unknown after the idle limit", func(t *testing.T) {
		clk := newClock()
		t0 := clk.Now()
		env, _ := svcEnv(clk, svcShow("failed", "failed", "exit-code", "InvocationID", "inv-1"))
		var out strings.Builder
		code := serviceStart(context.Background(), env, &out, 13*time.Minute)
		s := out.String()
		if code != 4 || strings.Contains(s, ok) || !strings.Contains(s, "systemctl list-jobs") || strings.Contains(s, "did not start") {
			t.Fatalf("exit %d\n%s", code, s)
		}
		if e := clk.Now().Sub(t0); e < idleLimit || e >= 3*time.Minute {
			t.Errorf("waited %s; want about %s", e, idleLimit)
		}
	})
	t.Run("a start queued behind docker for less than the idle limit still succeeds", func(t *testing.T) {
		clk := newClock()
		inactive := svcShow("inactive", "dead", "success")
		shows := []string{inactive}
		for i := 0; i < 100; i++ { // about 100 s of "inactive" while the job waits
			shows = append(shows, inactive)
		}
		shows = append(shows, svcShow("activating", "start", "success", "InvocationID", "inv-2"), active)
		env, _ := svcEnv(clk, shows...)
		var out strings.Builder
		if code := serviceStart(context.Background(), env, &out, 13*time.Minute); code != 0 || !strings.Contains(out.String(), ok) {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("already active: nothing is requested", func(t *testing.T) {
		clk := newClock()
		env, rn := svcEnv(clk, active)
		var out strings.Builder
		if code := serviceStart(context.Background(), env, &out, time.Minute); code != 0 || !strings.Contains(out.String(), "already running") || rn.did("systemctl start") {
			t.Fatalf("%v\n%s", rn.calls, out.String())
		}
	})
	t.Run("not installed", func(t *testing.T) {
		clk := newClock()
		env, rn := svcEnv(clk, svcShow("inactive", "dead", "", "LoadState", "not-found"))
		var out strings.Builder
		if code := serviceStart(context.Background(), env, &out, time.Minute); code != 1 || rn.did("systemctl start") || strings.Contains(out.String(), ok) {
			t.Fatalf("%v\n%s", rn.calls, out.String())
		}
	})
	t.Run("Ctrl-C while waiting says the start continues", func(t *testing.T) {
		clk := newClock()
		env, _ := svcEnv(clk, svcShow("inactive", "dead", "success"), activating)
		env.Sleep = func(context.Context, time.Duration) error { return context.Canceled }
		var out strings.Builder
		code := serviceStart(context.Background(), env, &out, time.Minute)
		if code != 4 || !strings.Contains(out.String(), "continues in the background") || strings.Contains(out.String(), ok) {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
}

func TestStopPrintsStoppedOnlyWhenInactive(t *testing.T) {
	active := svcShow("active", "running", "success", "MainPID", "7")
	stopping := svcShow("deactivating", "stop-sigterm", "success")
	const ok = "ServerDock is stopped."
	t.Run("stopped after the unit is inactive, with the apps note", func(t *testing.T) {
		clk := newClock()
		env, rn := svcEnv(clk, active, stopping, stopping, svcShow("inactive", "dead", "success"))
		var out strings.Builder
		if code := serviceStop(context.Background(), env, &out, time.Minute); code != 0 {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
		s := out.String()
		if strings.Index(s, ok) < strings.Index(s, "now: deactivating") || !strings.Contains(s, "keep running") || !rn.did("systemctl stop --no-block serverdock") {
			t.Errorf("%v\n%s", rn.calls, s)
		}
	})
	t.Run("still stopping at the deadline is unknown", func(t *testing.T) {
		clk := newClock()
		env, _ := svcEnv(clk, active, stopping)
		var out strings.Builder
		if code := serviceStop(context.Background(), env, &out, 5*time.Second); code != 4 || strings.Contains(out.String(), ok) {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("already stopped changes nothing", func(t *testing.T) {
		clk := newClock()
		env, rn := svcEnv(clk, svcShow("inactive", "dead", "success"))
		var out strings.Builder
		if code := serviceStop(context.Background(), env, &out, time.Minute); code != 0 || rn.did("systemctl stop") || strings.Contains(out.String(), ok) {
			t.Fatalf("%v\n%s", rn.calls, out.String())
		}
	})
	t.Run("a refused request is a failure", func(t *testing.T) {
		clk := newClock()
		env, rn := svcEnv(clk, active)
		rn.actErr = map[string]error{"stop": errors.New("exit status 1")}
		var out strings.Builder
		if code := serviceStop(context.Background(), env, &out, time.Minute); code != 1 || strings.Contains(out.String(), ok) {
			t.Fatalf("%s", out.String())
		}
	})
}

func TestWaitInFlightStart(t *testing.T) {
	activating := svcShow("activating", "start", "success", "InvocationID", "inv-1")
	t.Run("a start that becomes active is running, and nothing is requested", func(t *testing.T) {
		env, rn := svcEnv(newClock(), activating, activating, svcShow("active", "running", "success", "MainPID", "7", "InvocationID", "inv-1"))
		var out strings.Builder
		if code := waitInFlightStart(context.Background(), env, &out, time.Minute); code != 0 || !strings.Contains(out.String(), "ServerDock is running.") {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
		if rn.did("systemctl start") || rn.did("systemctl restart") || rn.did("systemctl stop") {
			t.Errorf("it must only read: %v", rn.calls)
		}
	})
	t.Run("a start that fails is a failure", func(t *testing.T) {
		env, _ := svcEnv(newClock(), activating, svcShow("failed", "failed", "exit-code", "ExecMainStatus", "1", "InvocationID", "inv-1"))
		var out strings.Builder
		if code := waitInFlightStart(context.Background(), env, &out, time.Minute); code != 1 || !strings.Contains(out.String(), "did not start") {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("a start that goes to auto-restart ends the wait as failed", func(t *testing.T) {
		env, _ := svcEnv(newClock(), activating, activating, svcShow("activating", "auto-restart", "timeout", "NRestarts", "1", "InvocationID", "inv-1"))
		var out strings.Builder
		if code := waitInFlightStart(context.Background(), env, &out, 10*time.Minute); code != 1 || !strings.Contains(out.String(), "restart loop") || strings.Contains(out.String(), "is running") {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("a new invocation ends the wait as failed", func(t *testing.T) {
		env, _ := svcEnv(newClock(), activating, activating, svcShow("activating", "start", "success", "NRestarts", "1", "InvocationID", "inv-2"))
		var out strings.Builder
		if code := waitInFlightStart(context.Background(), env, &out, 10*time.Minute); code != 1 || !strings.Contains(out.String(), "restart loop") {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("a deactivating unit's next start is the one watched", func(t *testing.T) {
		env, rn := svcEnv(newClock(), svcShow("deactivating", "stop-sigterm", "success", "InvocationID", "inv-0"), svcShow("deactivating", "stop-sigterm", "success", "InvocationID", "inv-0"),
			activating, svcShow("active", "running", "success", "MainPID", "7", "InvocationID", "inv-1"))
		var out strings.Builder
		if code := waitInFlightStart(context.Background(), env, &out, time.Minute); code != 0 || !strings.Contains(out.String(), "ServerDock is running.") {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
		if rn.did("systemctl start") || rn.did("systemctl restart") || rn.did("systemctl stop") {
			t.Errorf("it must only read: %v", rn.calls)
		}
	})
	t.Run("an inactive unit with a queued job keeps the wait going", func(t *testing.T) {
		q := svcShow("inactive", "dead", "success", "Job", "55", "InvocationID", "inv-0")
		env, rn := svcEnv(newClock(), q, q, q, q, activating, svcShow("active", "running", "success", "MainPID", "7", "InvocationID", "inv-1"))
		var out strings.Builder
		if code := waitInFlightStart(context.Background(), env, &out, time.Minute); code != 0 || !strings.Contains(out.String(), "ServerDock is running.") || strings.Contains(out.String(), "ended again") {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
		if rn.did("systemctl start") || rn.did("systemctl restart") || rn.did("systemctl stop") {
			t.Errorf("it must only read: %v", rn.calls)
		}
	})
	t.Run("the limit is unknown, not success", func(t *testing.T) {
		env, _ := svcEnv(newClock(), activating)
		var out strings.Builder
		if code := waitInFlightStart(context.Background(), env, &out, 5*time.Second); code != 4 || !strings.Contains(out.String(), "Unknown") || strings.Contains(out.String(), "is running") {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
}
