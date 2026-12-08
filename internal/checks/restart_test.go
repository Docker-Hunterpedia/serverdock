package checks

import (
	"context"
	"strings"
	"testing"
	"time"
)

// restartRunner answers `systemctl show` from a list (the last answer repeats) and
// records every call. It is separate from the other tests' helpers on purpose.
type restartRunner struct {
	shows []string
	n     int
	calls []string
}

func (r *restartRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, name+" "+strings.Join(args, " "))
	if len(args) > 0 && args[0] == "show" {
		i := r.n
		if i >= len(r.shows) {
			i = len(r.shows) - 1
		}
		r.n++
		return []byte(r.shows[i]), nil
	}
	return nil, nil
}

func rshow(active, sub, result, inv string, kv ...string) string {
	s := "LoadState=loaded\nActiveState=" + active + "\nSubState=" + sub + "\nResult=" + result + "\nInvocationID=" + inv + "\n"
	for i := 0; i+1 < len(kv); i += 2 {
		s += kv[i] + "=" + kv[i+1] + "\n"
	}
	return s
}

type tick struct{ t time.Time }

func (c *tick) now() time.Time { return c.t }
func (c *tick) sleep(ctx context.Context, d time.Duration) error {
	c.t = c.t.Add(d)
	return ctx.Err()
}

func restartEnv(shows ...string) (Env, *restartRunner) {
	rn := &restartRunner{shows: shows}
	c := &tick{t: time.Unix(1_800_000_000, 0)}
	return Env{Run: rn, Now: c.now, Sleep: c.sleep}, rn
}

// The first show is the baseline read before the request; the rest are polls.
func TestRestartIgnoresTheOldInvocationUntilItChanges(t *testing.T) {
	const ok = "ServerDock is running."
	old := rshow("inactive", "dead", "success", "AAA")
	t.Run("a start queued behind docker reads inactive; the old active state is not an outcome", func(t *testing.T) {
		env, _ := restartEnv(old, old, rshow("active", "running", "success", "AAA"), rshow("activating", "start", "success", "BBB"), rshow("active", "running", "success", "BBB"))
		var out strings.Builder
		code, issued := serviceRestart(context.Background(), context.Background(), env, &out, time.Minute, nil)
		if code != 0 || !issued || strings.Count(out.String(), ok) != 1 {
			t.Fatalf("exit %d issued %v\n%s", code, issued, out.String())
		}
		if !strings.Contains(out.String(), "has not begun this start yet") {
			t.Errorf("the wait for the queued start is not said:\n%s", out.String())
		}
	})
	t.Run("active with the old id forever is unknown, never success", func(t *testing.T) {
		env, _ := restartEnv(old, rshow("active", "running", "success", "AAA"))
		var out strings.Builder
		code, issued := serviceRestart(context.Background(), context.Background(), env, &out, 30*time.Second, nil)
		if code != ExitServiceUnknown || !issued || strings.Contains(out.String(), ok) {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("a failed state with the old id is not this start's outcome; nothing changing ends as unknown", func(t *testing.T) {
		// The old run's stop can leave it failed (for instance a stop timeout) before the new
		// run begins; a poll count is not evidence, so only the idle limit ends the wait.
		env, _ := restartEnv(old, rshow("failed", "failed", "timeout", "AAA", "ExecMainStatus", "1"))
		var out strings.Builder
		code, _ := serviceRestart(context.Background(), context.Background(), env, &out, 13*time.Minute, nil)
		s := out.String()
		if code != ExitServiceUnknown || strings.Contains(s, "did not start") || !strings.Contains(s, "systemctl list-jobs") {
			t.Fatalf("exit %d\n%s", code, s)
		}
	})
	t.Run("the start limit refusing the restart at run time is reported", func(t *testing.T) {
		before := rshow("failed", "failed", "exit-code", "AAA", "NRestarts", "5")
		env, _ := restartEnv(before, before, rshow("failed", "failed", "start-limit-hit", "AAA", "NRestarts", "5"))
		var out strings.Builder
		code, _ := serviceRestart(context.Background(), context.Background(), env, &out, 13*time.Minute, nil)
		if code != ExitServiceFailed || !strings.Contains(out.String(), "systemctl reset-failed serverdock") {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("a failed state with a new id is this start's failure", func(t *testing.T) {
		env, _ := restartEnv(old, rshow("failed", "failed", "exit-code", "BBB", "ExecMainStatus", "78"))
		var out strings.Builder
		code, _ := serviceRestart(context.Background(), context.Background(), env, &out, time.Minute, nil)
		if code != ExitServiceFailed || !strings.Contains(out.String(), "will not retry") || strings.Contains(out.String(), ok) {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("a unit that never ran: an empty id is no start; the start has begun once an id appears", func(t *testing.T) {
		fresh := rshow("inactive", "dead", "success", "")
		env, _ := restartEnv(fresh, fresh, fresh, fresh, rshow("activating", "start", "success", "BBB"), rshow("active", "running", "success", "BBB"))
		var out strings.Builder
		code, issued := serviceRestart(context.Background(), context.Background(), env, &out, time.Minute, nil)
		s := out.String()
		if code != 0 || !issued || strings.Count(s, ok) != 1 || strings.Contains(s, "ended again") || strings.Contains(s, "did not start") {
			t.Fatalf("exit %d\n%s", code, s)
		}
		if !strings.Contains(s, "has not begun this start yet") {
			t.Errorf("the queued wait is not said:\n%s", s)
		}
	})
	t.Run("a unit that never ran and stays inactive with no id ends as unknown at the idle limit", func(t *testing.T) {
		fresh := rshow("inactive", "dead", "success", "")
		env, _ := restartEnv(fresh)
		var out strings.Builder
		code, _ := serviceRestart(context.Background(), context.Background(), env, &out, 13*time.Minute, nil)
		if code != ExitServiceUnknown || strings.Contains(out.String(), "ended again") || !strings.Contains(out.String(), "systemctl list-jobs") {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	})
	t.Run("a signal while the request runs does not say the request timed out", func(t *testing.T) {
		env, _ := restartEnv(old, rshow("activating", "start", "success", "BBB"))
		waitCtx, cancel := context.WithCancel(context.Background())
		env.Run = &cancelOnRestart{inner: env.Run, cancel: cancel}
		var out strings.Builder
		code, issued := serviceRestart(context.Background(), waitCtx, env, &out, time.Minute, nil)
		s := out.String()
		if !issued || code != ExitServiceUnknown || strings.Contains(s, "did not answer") || !strings.Contains(s, "continues in the background") {
			t.Fatalf("exit %d issued %v\n%s", code, issued, s)
		}
	})
	t.Run("a request that was interrupted says it is not known whether it was queued", func(t *testing.T) {
		env, _ := restartEnv(old)
		env.Run = &failRestart{inner: env.Run, err: context.Canceled}
		var out strings.Builder
		code, issued := serviceRestart(context.Background(), context.Background(), env, &out, time.Minute, nil)
		s := out.String()
		if issued || code != ExitServiceUnknown || strings.Contains(s, "did not answer") || !strings.Contains(s, "interrupted") || !strings.Contains(s, "not known whether the start was queued") {
			t.Fatalf("exit %d issued %v\n%s", code, issued, s)
		}
	})
	t.Run("the request is issued once, after the baseline read", func(t *testing.T) {
		env, rn := restartEnv(old, rshow("active", "running", "success", "BBB"))
		var out strings.Builder
		serviceRestart(context.Background(), context.Background(), env, &out, time.Minute, nil)
		if len(rn.calls) < 3 || !strings.HasPrefix(rn.calls[0], "systemctl show") || rn.calls[1] != "systemctl restart --no-block serverdock" {
			t.Fatalf("calls: %v", rn.calls)
		}
	})
}

// cancelOnRestart ends the wait context while the restart request is being served.
type cancelOnRestart struct {
	inner  Runner
	cancel context.CancelFunc
}

func (c *cancelOnRestart) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if len(args) > 0 && args[0] == "restart" {
		c.cancel()
	}
	return c.inner.Run(ctx, name, args...)
}

// failRestart fails the restart request with err.
type failRestart struct {
	inner Runner
	err   error
}

func (f *failRestart) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if len(args) > 0 && args[0] == "restart" {
		return nil, f.err
	}
	return f.inner.Run(ctx, name, args...)
}

// onIssued runs once, after the restart request was accepted and before the wait begins; an error from it ends the
// call at once (issued, outcome unknown) without polling the unit again.
func TestRestartOnIssuedRunsBetweenTheRequestAndTheWait(t *testing.T) {
	old := rshow("inactive", "dead", "success", "AAA")
	t.Run("called once, after the restart and before any poll", func(t *testing.T) {
		env, rn := restartEnv(old, rshow("active", "running", "success", "BBB"))
		var out strings.Builder
		var atCall []string
		calls := 0
		code, issued := serviceRestart(context.Background(), context.Background(), env, &out, time.Minute, func() error {
			calls++
			atCall = append([]string{}, rn.calls...)
			return nil
		})
		if code != 0 || !issued || calls != 1 {
			t.Fatalf("exit %d issued %v calls %d\n%s", code, issued, calls, out.String())
		}
		if n := len(atCall); n != 2 || !strings.Contains(atCall[0], "show") || !strings.HasPrefix(atCall[1], "systemctl restart --no-block") {
			t.Fatalf("at the call the runner had seen %v, want the baseline show and the restart only", atCall)
		}
	})
	t.Run("an error ends the call before the wait", func(t *testing.T) {
		env, rn := restartEnv(old, rshow("active", "running", "success", "BBB"))
		var out strings.Builder
		code, issued := serviceRestart(context.Background(), context.Background(), env, &out, time.Minute, func() error { return context.Canceled })
		if code != ExitServiceUnknown || !issued {
			t.Fatalf("exit %d issued %v", code, issued)
		}
		if len(rn.calls) != 2 || strings.Contains(out.String(), "ready") {
			t.Fatalf("the wait began: %v\n%s", rn.calls, out.String())
		}
	})
	t.Run("not called when the request is refused", func(t *testing.T) {
		env := Env{Run: failingRestart{}, Now: time.Now, Sleep: func(context.Context, time.Duration) error { return nil }}
		var out strings.Builder
		called := false
		_, issued := serviceRestart(context.Background(), context.Background(), env, &out, time.Minute, func() error { called = true; return nil })
		if issued || called {
			t.Fatalf("issued %v called %v", issued, called)
		}
	})
}

// failingRestart answers the baseline show and refuses the restart.
type failingRestart struct{}

func (failingRestart) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	if len(args) > 0 && args[0] == "show" {
		return []byte(rshow("inactive", "dead", "success", "AAA")), nil
	}
	return nil, context.DeadlineExceeded
}
