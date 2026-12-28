package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// The jobs on services, the time zone and the disk (plan 0049 D4, D5). Every value was
// checked for its shape by the table; here root checks it against what the server has,
// before anything changes, and reads the result back. A fixed argument list, never a shell.

const (
	dpkgLock = "/var/lib/dpkg/lock-frontend"
	// cleanupLimit is the time to take back what a failed or stopped job made.
	cleanupLimit = 2 * time.Minute
	// maxProgLines bounds what is kept of one program's output.
	maxProgLines = 20000
)

var errExit = errors.New("the program failed")

// lines runs one program and returns its output. An error says it could not run, was
// stopped, or ended with another status than 0; the lines are returned all the same.
func (h *hostJobEnv) lines(ctx context.Context, env []string, argv ...string) ([]string, error) {
	var out []string
	exit, err := h.Prog.RunProg(ctx, argv, env, func(raw, _ string) {
		if len(out) < maxProgLines {
			out = append(out, raw)
		}
	})
	switch {
	case ctx.Err() != nil:
		return out, ctx.Err()
	case err != nil:
		return out, err
	case exit != 0:
		return out, errExit
	}
	return out, nil
}

// do runs one program of a job and keeps its output, cleaned.
func (h *hostJobEnv) do(ctx context.Context, out *hostjob.Output, argv ...string) error {
	lines, err := h.lines(ctx, hostProgEnv, argv...)
	for _, l := range lines {
		out.Add(l)
	}
	return err
}

// runner is do for the steps that uninstall shares.
func (h *hostJobEnv) runner(out *hostjob.Output) func(context.Context, ...string) error {
	return func(ctx context.Context, argv ...string) error { return h.do(ctx, out, argv...) }
}

// failedReason is the reason of a job whose program did not succeed.
func failedReason(ctx context.Context) string {
	if ctx.Err() != nil {
		return hostjob.ReasonStopped
	}
	return hostjob.ReasonCommand
}

// showUnit asks systemd about one unit. A unit it does not know is not an error.
func (h *hostJobEnv) showUnit(ctx context.Context, name string) (hostjob.Unit, error) {
	lines, err := h.lines(ctx, hostProgEnv, "systemctl", "show", "--no-pager", "--property="+hostjob.ShowProperties, "--", name)
	if err != nil {
		return hostjob.Unit{}, err
	}
	if u := hostjob.ParseShow(lines); len(u) == 1 {
		return u[0], nil
	}
	return hostjob.Unit{}, nil
}

// unitJob is unit.start, unit.stop and unit.restart. The rules of D5 are asked of what
// systemd says now, under every name of the unit.
func unitJob(op string) jobFunc {
	return func(ctx context.Context, h *hostJobEnv, v map[string]string, step func(string), out *hostjob.Output) string {
		e, name := h.Install, v["unit"]
		u, err := h.showUnit(ctx, name)
		if err != nil {
			return failedReason(ctx)
		}
		if r := hostjob.Judge(u, name, op); r != "" {
			return r
		}
		if v["allow"] != hostjob.AllowImportant && hostjob.Important(append([]string{u.ID, name}, u.Names...)...) {
			return hostjob.ReasonNeedsCode
		}
		if op != hostjob.OpStop && hostjob.SSHUnit(u) {
			// sshd started by its socket may not have made this yet, and then refuses its test.
			_ = os.MkdirAll(e.p("/run/sshd"), 0o755)
			if err := h.do(ctx, out, "sshd", "-t"); err != nil {
				return hostjob.ReasonSSHConfig
			}
		}
		if op != hostjob.OpStart && hostjob.AptUnit(u) {
			release, err := lockDpkg(e.p(dpkgLock))
			if err != nil {
				return hostjob.ReasonPackages
			}
			if op == hostjob.OpStop {
				// Held until it is stopped: nothing starts installing in between. A restart
				// starts it again, so the lock is not kept from it.
				defer release()
			} else {
				release()
			}
		}
		if op == hostjob.OpStop {
			step(hostjob.StepWorking)
		} else {
			// Five starts in ten minutes would leave the unit failed and stopped, with nobody
			// to start it: the counter is cleared first. That it fails changes nothing.
			_, _ = h.lines(ctx, hostProgEnv, "systemctl", "reset-failed", "--", name)
			step(hostjob.StepRestarting)
		}
		if err := h.do(ctx, out, "systemctl", op, "--", name); err != nil {
			return failedReason(ctx)
		}
		// What systemd says afterwards: is-active and is-failed exit non-zero for most
		// states, so only the word counts.
		question, bad := "is-failed", "failed"
		if op == hostjob.OpStop {
			question, bad = "is-active", "active"
		}
		state, _ := h.lines(ctx, hostProgEnv, "systemctl", question, "--", name)
		if len(state) > 0 && strings.TrimSpace(state[0]) == bad {
			return hostjob.ReasonCommand
		}
		return ""
	}
}

func (h *hostJobEnv) zones(ctx context.Context) ([]string, error) {
	lines, err := h.lines(ctx, hostProgEnv, "timedatectl", "list-timezones")
	zones := hostjob.ParseZones(lines)
	// Newer systemd lists UTC, older ones Etc/UTC too: UTC is always one.
	if !slices.Contains(zones, "UTC") {
		zones = append(zones, "UTC")
	}
	return zones, err
}

func (h *hostJobEnv) zone(ctx context.Context) string {
	lines, err := h.lines(ctx, hostProgEnv, "timedatectl", "show", "--property=Timezone", "--value")
	if err != nil || len(lines) == 0 {
		return ""
	}
	if z := strings.TrimSpace(lines[0]); hostjob.ValidZone(z) {
		return z
	}
	return ""
}

func runTimeZone(ctx context.Context, h *hostJobEnv, v map[string]string, step func(string), out *hostjob.Output) string {
	zones, err := h.zones(ctx)
	if err != nil {
		return failedReason(ctx)
	}
	if !slices.Contains(zones, v["zone"]) {
		return hostjob.ReasonZone
	}
	step(hostjob.StepWorking)
	if err := h.do(ctx, out, "timedatectl", "set-timezone", "--", v["zone"]); err != nil || h.zone(ctx) != v["zone"] {
		return failedReason(ctx)
	}
	return ""
}

func runDiskClean(ctx context.Context, h *hostJobEnv, v map[string]string, step func(string), out *hostjob.Output) string {
	argv := []string{"apt-get", "-o", "DPkg::Lock::Timeout=300", "clean"}
	if v["what"] == hostjob.CleanLogs {
		argv = []string{"journalctl", "--vacuum-time=14d"}
	}
	step(hostjob.StepWorking)
	if err := h.do(ctx, out, argv...); err != nil {
		return failedReason(ctx)
	}
	return ""
}
