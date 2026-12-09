package checks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

// ServiceRestart is the installer's start (plan 0009 D5a step 7, D7a): it asks systemd for
// `restart --no-block`, then polls the unit once a second and says what it sees. It lives
// beside serviceStart and reuses its helpers; the difference is how a result is judged.
//
// Success is judged by the unit's InvocationID. A restart that is queued (behind
// docker.service, or behind the old run's stop) reads "inactive", "failed" or even
// "active" for a while with the OLD invocation id: that is the old state, never this
// start's outcome. Only after the id has changed is "active" success and "failed" a
// failure. A unit that has never run has an empty id, so its start has begun only once a
// non-empty id appears.
//
// It returns the exit code (ExitServiceOK, ExitServiceFailed, ExitServiceUnknown) and
// whether the restart request was accepted. A caller must say "the start continues"
// only when issued is true.

// ServiceRestart restarts the service and waits (at most 13 minutes) for this start's outcome.
func ServiceRestart(ctx context.Context, env Env, out io.Writer) (code int, issued bool) {
	return serviceRestart(ctx, ctx, env, out, startLimit, nil)
}

// ServiceRestartWaiting is ServiceRestart with two contexts: reqCtx carries the read
// before the request and the request itself (so whether it was issued is always known;
// the request has its own time cap), and waitCtx ends the wait (a signal). When waitCtx
// ends, the wait says that the start continues in the background.
//
// onIssued (may be nil) is called once, after systemctl has accepted the request and before the wait. When it
// returns an error the wait is not started: the result is (ExitServiceUnknown, true), because the request was
// issued and nobody is waiting for it; the caller reports the error.
func ServiceRestartWaiting(reqCtx, waitCtx context.Context, env Env, out io.Writer, onIssued func() error) (code int, issued bool) {
	return serviceRestart(reqCtx, waitCtx, env, out, startLimit, onIssued)
}

func serviceRestart(ctx, waitCtx context.Context, env Env, out io.Writer, limit time.Duration, onIssued func() error) (int, bool) {
	show, err := showService(ctx, env, pollProps...)
	if err != nil {
		fmt.Fprintln(out, "Could not ask systemd about the service (systemctl show failed), so it was not restarted. Check: sudo serverdock status")
		return ExitServiceUnknown, false
	}
	prev := interpretService(show)
	if v := prev; v.State == SvcNotInstalled {
		fmt.Fprintln(out, v.Meaning+" Nothing was started.")
		return ExitServiceFailed, false
	}

	if err := systemctlAction(ctx, env, "restart", "--no-block", "serverdock"); err != nil {
		if errors.Is(err, context.Canceled) {
			fmt.Fprintln(out, "The restart request was interrupted. It is not known whether the start was queued. Check: sudo serverdock status")
			return ExitServiceUnknown, false
		}
		if errors.Is(err, context.DeadlineExceeded) {
			fmt.Fprintln(out, "systemd did not answer the restart request in time. It is not known whether the start was queued. Check: sudo serverdock status")
			return ExitServiceUnknown, false
		}
		if after, serr := showService(ctx, env, pollProps...); serr == nil {
			if av := interpretService(after); av.State == SvcFailed {
				fmt.Fprintln(out, "systemd did not start ServerDock.")
				printFailure(out, av)
				return ExitServiceFailed, false
			}
		}
		fmt.Fprintf(out, "systemd did not accept the restart request (%s). ServerDock was not started.\n", actionErr(err))
		return ExitServiceFailed, false
	}
	if onIssued != nil {
		if err := onIssued(); err != nil {
			return ExitServiceUnknown, true
		}
	}
	fmt.Fprintln(out, "Start requested. Waiting for ServerDock to say that it is ready.")
	return waitStarted(waitCtx, env, out, limit, prev, true, false), true
}
