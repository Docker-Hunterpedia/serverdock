package checks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

// `serverdock start` and `serverdock stop` (plan 0009 D14, D7a). Both ask systemd to do
// the work without waiting (--no-block), then poll the service's state once a second and
// say what it is. Neither prints success before the unit is in the state that was asked
// for; when the state cannot be told, they say "unknown".

// Exit codes of start and stop.
const (
	ExitServiceOK      = 0
	ExitServiceFailed  = 1
	ExitServiceUnknown = 4
)

const (
	// TimeoutStartSec (120 s) + the migration cap (10 min) + 60 s (D7a).
	startLimit = 13 * time.Minute
	// The unit sets TimeoutStopSec=60s (not systemd's 90 s default); this allows that, the
	// kill that follows, and a margin.
	stopLimit = 150 * time.Second
	// A unit that stays failed or inactive, with no new invocation and no new Result, this
	// long after the request was accepted: systemd has not run the start job (it may have
	// refused it at run time, for instance at the start limit).
	idleLimit = 2 * time.Minute
	// A state that cannot be read this many polls in a row is "unknown".
	maxShowErrors = 3
)

var pollProps = []string{"LoadState", "ActiveState", "SubState", "Result", "ExecMainStatus", "MainPID", "NRestarts", "StatusText", "InvocationID", "Job"}

// ServiceStart asks systemd to start the service and waits until it is active, failed,
// or the time is up.
func ServiceStart(ctx context.Context, env Env, out io.Writer) int {
	return serviceStart(ctx, env, out, startLimit)
}

func serviceStart(ctx context.Context, env Env, out io.Writer, limit time.Duration) int {
	show, err := showService(ctx, env, pollProps...)
	if err != nil {
		fmt.Fprintln(out, "Could not ask systemd about the service (systemctl show failed), so nothing was started. Check: sudo serverdock status")
		return ExitServiceUnknown
	}
	v := interpretService(show)
	switch v.State {
	case SvcNotInstalled, SvcMasked, SvcBadSetting, SvcLoadError:
		fmt.Fprintln(out, v.Meaning+" Nothing was started.")
		if v.Fix != "" {
			fmt.Fprintln(out, "What to do: "+v.Fix)
		}
		return ExitServiceFailed
	case SvcRunning:
		fmt.Fprintln(out, "ServerDock is already running. Nothing was changed.")
		return ExitServiceOK
	}
	if err := systemctlAction(ctx, env, "start", "--no-block", "serverdock"); err != nil {
		// systemctl refuses a start that the start limit blocks; say why.
		if after, serr := showService(ctx, env, pollProps...); serr == nil {
			if av := interpretService(after); av.State == SvcFailed {
				fmt.Fprintln(out, "systemd did not start ServerDock.")
				printFailure(out, av)
				return ExitServiceFailed
			}
		}
		fmt.Fprintf(out, "systemd did not accept the start request (%s). ServerDock was not started. Check: sudo serverdock status\n", actionErr(err))
		return ExitServiceFailed
	}
	fmt.Fprintln(out, "Start requested. Waiting for ServerDock to say that it is ready.")
	return waitStarted(ctx, env, out, limit, v, false, false)
}

// WaitInFlightStart waits for a start that an earlier run queued (the unit is activating, or
// deactivating or has a queued job on its way to a start) to end, with the same limit and
// the same wording as `serverdock start`. It asks for nothing: it only reads the unit and
// polls. The first start that is seen is the one watched, so any end of it (running, failed,
// stopped) is its outcome. It is for a first attempt only: the wait ends as failed (exit 1)
// as soon as the unit goes to auto-restart, or the activating invocation's id changes (the
// start timed out or died and systemd began another), so a release that never gets ready
// does not hold the caller for the whole limit. Exit codes are those of start: 0 running,
// 1 failed, 4 unknown (limit, or systemd could not be asked).
func WaitInFlightStart(ctx context.Context, env Env, out io.Writer) int {
	return waitInFlightStart(ctx, env, out, startLimit)
}

func waitInFlightStart(ctx context.Context, env Env, out io.Writer, limit time.Duration) int {
	show, err := showService(ctx, env, pollProps...)
	if err != nil {
		fmt.Fprintln(out, "Unknown: systemd could not be asked about the service, so it is not known whether ServerDock started. Check: sudo serverdock status")
		return ExitServiceUnknown
	}
	prev := interpretService(show)
	// A Result that has no value yet counts as "moved" once the start ends, so a start that
	// ends failed or stopped is its outcome and is not mistaken for the old state.
	prev.Result = ""
	return waitStarted(ctx, env, out, limit, prev, false, true)
}

// ServiceStop asks systemd to stop the service and waits until it is stopped.
func ServiceStop(ctx context.Context, env Env, out io.Writer) int {
	return serviceStop(ctx, env, out, stopLimit)
}

const appsNote = "Your apps' containers are not stopped; they keep running, but nothing serves them until ServerDock starts again (the proxy is part of ServerDock)."

func serviceStop(ctx context.Context, env Env, out io.Writer, limit time.Duration) int {
	show, err := showService(ctx, env, pollProps...)
	if err != nil {
		fmt.Fprintln(out, "Could not ask systemd about the service (systemctl show failed), so nothing was stopped. Check: sudo serverdock status")
		return ExitServiceUnknown
	}
	v := interpretService(show)
	switch v.State {
	case SvcNotInstalled:
		fmt.Fprintln(out, v.Meaning+" Nothing was stopped.")
		return ExitServiceFailed
	case SvcStopped, SvcFailed:
		fmt.Fprintf(out, "ServerDock is not running (%s). Nothing was changed.\n", v.State)
		return ExitServiceOK
	}
	if err := systemctlAction(ctx, env, "stop", "--no-block", "serverdock"); err != nil {
		fmt.Fprintf(out, "systemd did not accept the stop request (%s). ServerDock may still be running. Check: sudo serverdock status\n", actionErr(err))
		return ExitServiceFailed
	}
	fmt.Fprintln(out, "Stop requested. Waiting for ServerDock to finish.")

	deadline := env.now().Add(limit)
	var lastState string
	errs := 0
	for {
		show, err := showService(ctx, env, pollProps...)
		if err != nil {
			if errs++; errs >= maxShowErrors {
				fmt.Fprintln(out, "Unknown: systemd could not be asked about the service, so it is not known whether ServerDock stopped. Check: sudo serverdock status")
				return ExitServiceUnknown
			}
		} else {
			errs = 0
			v := interpretService(show)
			switch v.State {
			case SvcStopped:
				fmt.Fprintln(out, "ServerDock is stopped.")
				fmt.Fprintln(out, appsNote)
				return ExitServiceOK
			case SvcFailed:
				fmt.Fprintf(out, "ServerDock is stopped, and systemd marked the unit failed (result: %s). %s\n", orWord(v.Result), appsNote)
				return ExitServiceOK
			default:
				if desc := stateLine(v); desc != lastState {
					fmt.Fprintln(out, desc)
					lastState = desc
				}
			}
		}
		if !env.now().Before(deadline) {
			fmt.Fprintf(out, "Unknown: ServerDock has not stopped after %s. It may still be shutting down. Check: sudo serverdock status\n", limit.Round(time.Second))
			return ExitServiceUnknown
		}
		if err := env.sleep(ctx, time.Second); err != nil {
			fmt.Fprintln(out, "Stopped waiting. The stop continues in the background; check: sudo serverdock status")
			return ExitServiceUnknown
		}
	}
}

func stateLine(v ServiceView) string {
	s := "  now: " + v.ActiveState
	if v.SubState != "" {
		s += " (" + v.SubState + ")"
	}
	if v.NRestarts > 0 {
		s += fmt.Sprintf(", restart number %d", v.NRestarts)
	}
	return s
}

func printFailure(out io.Writer, v ServiceView) {
	fmt.Fprintln(out, v.Meaning)
	if v.Fix != "" {
		fmt.Fprintln(out, "What to do: "+v.Fix)
	}
}

// systemctlAction runs one systemctl action within 30 s.
func systemctlAction(ctx context.Context, env Env, args ...string) error {
	if env.Run == nil {
		return errors.New("no program runner")
	}
	ctx, cancel := context.WithTimeout(ctx, actionTimeout)
	defer cancel()
	_, err := env.Run.Run(ctx, "systemctl", args...)
	return err
}

func actionErr(err error) string {
	if errors.Is(err, ErrNotFound) {
		return "systemctl was not found; this needs a host with systemd"
	}
	return clean(err.Error(), 100)
}

// waitStarted polls the unit once a second after a start or restart request was accepted,
// and says what it sees, until this start has an outcome or limit has passed. prev is the
// unit as it was just before the request.
//
// "inactive" and "failed" tell this start's outcome only once systemd has begun a new
// invocation: a unit that was failed before the request reads "failed" until systemd runs
// the job, and a start queued behind docker.service reads "inactive" meanwhile.
// InvocationID changes at every start. Result changes too when systemd refuses the job at
// run time (exit-code becomes start-limit-hit) without beginning an invocation; that is
// this start's outcome as well (for a restart only start-limit-hit, see below). For a
// restart, "active" with the old invocation is the old run, not success. A unit that has
// never run has an empty InvocationID: its start has begun only once a non-empty id
// appears (it is never judged by state alone); the idle limit ends a start that never begins.
func waitStarted(ctx context.Context, env Env, out io.Writer, limit time.Duration, prev ServiceView, restart, firstAttempt bool) int {
	deadline := env.now().Add(limit)
	var lastState, lastText string
	errs := 0
	before, beforeResult := prev.InvocationID, prev.Result
	var idleSince time.Time
	queuedSaid := false
	watched := "" // firstAttempt: the id of the activating invocation being watched
	for {
		show, err := showService(ctx, env, pollProps...)
		if err != nil {
			if errs++; errs >= maxShowErrors {
				fmt.Fprintln(out, "Unknown: systemd could not be asked about the service, so it is not known whether ServerDock started. Check: sudo serverdock status")
				return ExitServiceUnknown
			}
		} else {
			errs = 0
			v := interpretService(show)
			// A unit that has never run has an empty InvocationID; with an empty baseline the
			// start has begun only once a non-empty id appears (the idle limit is the backstop).
			began := v.InvocationID != "" && v.InvocationID != before
			oldState := v.State == SvcFailed || v.State == SvcStopped || (restart && v.State == SvcRunning)
			// For a restart, the old run's own stop can change Result (a stop that times out
			// reads failed/timeout with the old id) before systemd starts the new run, so only
			// a start-limit refusal counts there.
			resultMoved := v.Result != beforeResult && (!restart || v.Result == "start-limit-hit")
			outcome := began || (resultMoved && (v.State == SvcFailed || v.State == SvcStopped))
			// First attempt: a stopped or failed unit that still has a queued job is waiting for
			// that job (the start behind an earlier run's stop), not at an outcome. The idle
			// limit is the backstop.
			if firstAttempt && v.Job != "" && (v.State == SvcFailed || v.State == SvcStopped) {
				outcome = false
			}
			if oldState && !outcome {
				if idleSince.IsZero() {
					idleSince = env.now()
				}
			} else {
				idleSince = time.Time{}
			}
			if firstAttempt && v.State != SvcRunning && v.State != SvcFailed {
				if v.SubState == "auto-restart" || (watched != "" && v.InvocationID != "" && v.InvocationID != watched) {
					fmt.Fprintln(out, "ServerDock did not finish starting: systemd gave up on the start and is starting it again (a restart loop). This is treated as a failed start. See why: sudo journalctl -u serverdock -n 50 --no-pager")
					return ExitServiceFailed
				}
				if watched == "" && v.ActiveState == "activating" {
					watched = v.InvocationID
				}
			}
			switch {
			case v.State == SvcNotInstalled, v.State == SvcMasked, v.State == SvcBadSetting, v.State == SvcLoadError:
				fmt.Fprintln(out, v.Meaning)
				if v.Fix != "" {
					fmt.Fprintln(out, "What to do: "+v.Fix)
				}
				return ExitServiceFailed
			case oldState && !outcome:
				// Not this start's outcome yet: the request is still queued. If nothing
				// changes for idleLimit, systemd is not going to run it.
				if !queuedSaid {
					fmt.Fprintln(out, "  waiting: systemd has not begun this start yet (it may be waiting for docker.service or for the old run to stop).")
					queuedSaid = true
				}
				if env.now().Sub(idleSince) >= idleLimit {
					fmt.Fprintf(out, "Unknown: systemd has not run the start request (the service is still %s, and nothing changed for %s). It is not known whether ServerDock will start. Check: systemctl list-jobs, then sudo serverdock status\n", v.ActiveState, idleLimit.Round(time.Second))
					return ExitServiceUnknown
				}
			case v.State == SvcRunning:
				fmt.Fprintln(out, "ServerDock is running.")
				return ExitServiceOK
			case v.State == SvcFailed:
				fmt.Fprintln(out, "ServerDock did not start.")
				printFailure(out, v)
				if v.StatusText != "" {
					fmt.Fprintln(out, "  last status it reported: "+v.StatusText)
				}
				return ExitServiceFailed
			case v.State == SvcStopped:
				fmt.Fprintln(out, "ServerDock is stopped: it ended again before it was ready. See why: sudo journalctl -u serverdock -n 50 --no-pager")
				return ExitServiceFailed
			default:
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
			return ExitServiceUnknown
		}
		if err := env.sleep(ctx, time.Second); err != nil {
			fmt.Fprintln(out, "Stopped waiting. The start continues in the background; check: sudo serverdock status")
			return ExitServiceUnknown
		}
	}
}
