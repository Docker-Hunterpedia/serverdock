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
// failure. A systemd that does not report an id at all is judged by state alone.
//
// It returns the exit code (ExitServiceOK, ExitServiceFailed, ExitServiceUnknown) and
// whether the restart request was accepted. A caller must say "the start continues"
// only when issued is true.

// restartProps is pollProps plus the invocation id.
var restartProps = append(append([]string{}, pollProps...), "InvocationID")

// ServiceRestart restarts the service and waits (at most 13 minutes) for this start's outcome.
func ServiceRestart(ctx context.Context, env Env, out io.Writer) (code int, issued bool) {
	return serviceRestart(ctx, env, out, startLimit)
}

func serviceRestart(ctx context.Context, env Env, out io.Writer, limit time.Duration) (int, bool) {
	show, err := showService(ctx, env, restartProps...)
	if err != nil {
		fmt.Fprintln(out, "Could not ask systemd about the service (systemctl show failed), so it was not restarted. Check: sudo serverdock status")
		return ExitServiceUnknown, false
	}
	if v := interpretService(show); v.State == SvcNotInstalled {
		fmt.Fprintln(out, v.Meaning+" Nothing was started.")
		return ExitServiceFailed, false
	}
	before, idKnown := show["InvocationID"]

	if err := systemctlAction(ctx, env, "restart", "--no-block", "serverdock"); err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			fmt.Fprintln(out, "systemd did not answer the restart request in time. It is not known whether the start was queued. Check: sudo serverdock status")
			return ExitServiceUnknown, false
		}
		if after, serr := showService(ctx, env, restartProps...); serr == nil {
			if av := interpretService(after); av.State == SvcFailed {
				fmt.Fprintln(out, "systemd did not start ServerDock.")
				printFailure(out, av)
				return ExitServiceFailed, false
			}
		}
		fmt.Fprintf(out, "systemd did not accept the restart request (%s). ServerDock was not started.\n", actionErr(err))
		return ExitServiceFailed, false
	}
	fmt.Fprintln(out, "Start requested. Waiting for ServerDock to say that it is ready.")

	deadline := env.now().Add(limit)
	var lastState, lastText string
	errs, inactive, oldFailed := 0, 0, 0
	queuedSaid := false
	for {
		show, err := showService(ctx, env, restartProps...)
		if err != nil {
			if errs++; errs >= maxShowErrors {
				fmt.Fprintln(out, "Unknown: systemd could not be asked about the service, so it is not known whether ServerDock started. Check: sudo serverdock status")
				return ExitServiceUnknown, true
			}
		} else {
			errs = 0
			v := interpretService(show)
			changed := !idKnown || show["InvocationID"] != before
			switch {
			case v.State == SvcNotInstalled:
				fmt.Fprintln(out, v.Meaning)
				return ExitServiceFailed, true
			case !changed:
				// The old invocation's state: this start has not begun. It is not its outcome.
				if v.State == SvcFailed {
					if oldFailed++; oldFailed >= maxInactive {
						fmt.Fprintln(out, "systemd did not begin a new run of ServerDock: the unit is still marked failed from before the restart request.")
						printFailure(out, v)
						return ExitServiceFailed, true
					}
				} else {
					oldFailed = 0
				}
				if !queuedSaid {
					fmt.Fprintln(out, "  waiting: systemd has not begun this start yet (it may be waiting for docker.service or for the old run to stop).")
					queuedSaid = true
				}
			case v.State == SvcRunning:
				fmt.Fprintln(out, "ServerDock is running.")
				return ExitServiceOK, true
			case v.State == SvcFailed:
				fmt.Fprintln(out, "ServerDock did not start.")
				printFailure(out, v)
				if v.StatusText != "" {
					fmt.Fprintln(out, "  last status it reported: "+v.StatusText)
				}
				return ExitServiceFailed, true
			case v.State == SvcStopped:
				if inactive++; inactive >= maxInactive {
					fmt.Fprintln(out, "ServerDock is stopped: it ended again before it was ready. See why: sudo journalctl -u serverdock -n 50 --no-pager")
					return ExitServiceFailed, true
				}
			default:
				inactive = 0
				if desc := stateLine(v); desc != lastState {
					fmt.Fprintln(out, desc)
					lastState = desc
				}
				if v.StatusText != "" && v.StatusText != lastText {
					fmt.Fprintln(out, "  status: "+v.StatusText)
					lastText = v.StatusText
				}
			}
		}
		if !env.now().Before(deadline) {
			fmt.Fprintf(out, "Unknown: ServerDock is not ready after %s and has not failed. It may still be starting. Check: sudo serverdock status\n", limit.Round(time.Second))
			return ExitServiceUnknown, true
		}
		if err := env.sleep(ctx, time.Second); err != nil {
			fmt.Fprintln(out, "Stopped waiting. The start continues in the background; check: sudo serverdock status")
			return ExitServiceUnknown, true
		}
	}
}
